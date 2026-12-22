//go:build linux || darwin

package relay

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rmcsv/internal/wire"
)

func TestMCPChangeTracking(t *testing.T) {
	m, h, token, _ := benchMCPWithOCR(t, 2)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	vault := tokenVault(token)
	grant, err := m.loadGrant(vault)
	check(err)
	check(grant.unwrapCapability(token, grant.AccessBox))
	view := sharedView{vault: vault, grant: grant}
	create := func() uploadResult {
		return structuredCall[uploadResult](t, h, token, "create_folder", folderInput{Title: "Exercises"})
	}
	first, other := create(), create()
	proposal, expected, err := view.proposalForChange(first.ChangeID)
	check(err)
	if !wire.ValidID(proposal) || expected != wire.ProposalDocumentID(proposal) ||
		expected != first.ExpectedID || expected == other.ExpectedID || first.ChangeID == other.ChangeID {
		t.Fatal("expected two distinct proposals and tablet IDs")
	}
	status := func(id string) syncResult {
		return structuredCall[syncResult](t, h, token, "get_sync_status", syncInput{ChangeID: id})
	}
	if r := status(""); r.Pending != 2 || r.ChangeStatus != "" || r.ExpectedID != "" || r.InSharedCatalog != nil {
		t.Fatalf("unexpected aggregate response %+v", r)
	}
	if r := status(first.ChangeID); r.ChangeStatus != "pending" || r.ExpectedID != expected || r.InSharedCatalog == nil || *r.InSharedCatalog {
		t.Fatalf("unexpected pending response %+v", r)
	}
	// Rotate the OAuth token and ensure this connection can still track its
	// change. A raw proposal or a receipt from a different connection cannot.
	token = vault + "." + randomID()
	grant.AccessHash = tokenHash(token)
	grant.AccessBox, err = grant.wrapCapability(token)
	check(err)
	check(m.saveGrant(vault, &grant, nil))
	foreign := grant
	foreign.Connection = randomID()
	for _, invalid := range []string{proposal, "e" + first.ChangeID[1:], first.ChangeID + "x",
		foreign.changeID(vault, proposal, true), grant.changeID(randomID(), proposal, true)} {
		if _, ok := benchMCPCall(h, token, "get_sync_status", syncInput{ChangeID: invalid}); ok {
			t.Fatal("accepted a foreign or altered receipt")
		}
	}
	root := m.store.vaultDir(vault)
	check(writeAtomic(filepath.Join(root, "proposal-info", proposal+".conflict"), nil))
	data, ok := benchMCPCall(h, token, "get_sync_status", syncInput{ChangeID: first.ChangeID})
	if !ok || !bytes.Contains(data, []byte(`"change_status":"conflict"`)) ||
		bytes.Contains(data, []byte(other.ExpectedID)) || bytes.Contains(data, []byte(other.ChangeID)) || bytes.Contains(data, []byte("Exercises")) {
		t.Fatal("missing conflict or unrelated change details exposed")
	}
	if r := status(other.ChangeID); r.ChangeStatus != "pending" || r.Pending != 1 || r.Conflicts != 1 {
		t.Fatalf("other change status mixed up %+v", r)
	}
	check(os.Remove(filepath.Join(root, "proposals", proposal)))
	if r := status(first.ChangeID); r.ChangeStatus != "not_in_queue" || r.ChangeNote == "" || r.InSharedCatalog == nil || *r.InSharedCatalog {
		t.Fatalf("dismissal reported as successful %+v", r)
	}
	// Observing the expected ID in a new share is independent of the queue.
	box, err := readSmall(m.snapshotPath(vault, grant.SnapshotID), maxShareBox)
	check(err)
	share, err := grant.openSnapshot(vault, box)
	check(err)
	share.Documents = append(share.Documents, chatDocument{ID: expected, Kind: "folder", Title: "Exercises"})
	box, err = share.Seal(vault, grant.Connection, grant.capability)
	check(err)
	check(m.saveGrant(vault, &grant, box))
	if r := status(first.ChangeID); r.ChangeStatus != "not_in_queue" || r.InSharedCatalog == nil || !*r.InSharedCatalog {
		t.Fatalf("expected item missing after publication %+v", r)
	}
}

func TestMCPGuardedEdits(t *testing.T) {
	m, h, token, item := benchMCPWithOCR(t, 2)
	vault := tokenVault(token)
	g, err := m.loadGrant(vault)
	if err != nil || g.unwrapCapability(token, g.AccessBox) != nil {
		t.Fatal("invalid synthetic grant")
	}
	g.Mode = "organize"
	g.AccessBox, err = g.wrapCapability(token)
	if err != nil || m.saveGrant(vault, &g, nil) != nil {
		t.Fatal("invalid synthetic organize grant")
	}
	found := structuredCall[searchResults](t, h, token, "search_library", searchInput{Query: "Notebook 1"})
	if len(found.Items) != 1 || found.Items[0].EditRevision == "" {
		t.Fatal("missing edit revision")
	}
	for tool, args := range map[string]map[string]any{
		"rename_item":  {"title": "Revised"},
		"move_item":    {"folder_id": "root"},
		"set_favorite": {"favorite": true},
	} {
		args["id"], args["edit_revision"] = item, strings.Repeat("a", 32)
		if _, ok := benchMCPCall(h, token, tool, args); ok {
			t.Fatalf("%s accepted stale revision", tool)
		}
		args["edit_revision"] = found.Items[0].EditRevision
		edit := structuredCall[editResult](t, h, token, tool, args)
		status := structuredCall[syncResult](t, h, token, "get_sync_status", syncInput{ChangeID: edit.ChangeID})
		if edit.ID != item || status.ChangeStatus != "pending" || status.ExpectedID != "" || status.InSharedCatalog != nil {
			t.Fatalf("unexpected edit receipt for %s", tool)
		}
	}
	if r := structuredCall[syncResult](t, h, token, "get_sync_status", syncInput{}); r.Pending != 3 {
		t.Fatal("stale edits reached the tablet queue")
	}
}

func TestMCPSyncInventoryStatus(t *testing.T) {
	m, h, token, _ := benchMCPWithOCR(t, 2)
	vault := tokenVault(token)
	g, err := m.loadGrant(vault)
	if err != nil {
		t.Fatal(err)
	}
	status := func(projection int, generation string) syncResult {
		t.Helper()
		g.AutoProjection, g.AutoInk = projection, generation
		if err := m.saveGrant(vault, &g, nil); err != nil {
			t.Fatal(err)
		}
		return structuredCall[syncResult](t, h, token, "get_sync_status", syncInput{})
	}
	ink := m.inkGeneration(vault)
	for _, r := range []syncResult{status(wire.MCPProjectionVersion, ""), status(0, ink)} {
		if !r.Current || !r.Preparing || !r.InventoryPending || r.OCRPending || !strings.Contains(r.Guidance, "inventory") {
			t.Fatalf("expected an inventory check %+v", r)
		}
	}
	if r := status(wire.MCPProjectionVersion, randomID()); r.Preparing || r.InventoryPending || !r.OCRPending {
		t.Fatalf("expected OCR-only refresh %+v", r)
	}
	if r := status(wire.MCPProjectionVersion, ink); r.Preparing || r.InventoryPending || r.OCRPending {
		t.Fatalf("expected ready share %+v", r)
	}
}
