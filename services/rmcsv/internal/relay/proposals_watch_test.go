//go:build linux || darwin

package relay

import (
	"crypto/ed25519"
	"encoding/hex"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"rmcsv/internal/wire"
)

func TestProposalWatchDetails(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	store, err := Open(t.TempDir(), randomID())
	check(err)
	defer store.Close()
	pub, key, err := ed25519.GenerateKey(nil)
	check(err)
	id, writer := hex.EncodeToString(pub), randomID()
	check(store.register(id, credentials{ReadHash: randomID(), WriteHash: tokenHash(writer)}))
	head := wire.Head{Vault: id, Sequence: 1, Manifest: tokenHash("opaque")}
	check(store.putObject(id, head.Manifest, strings.NewReader("opaque")))
	signed, err := head.SigningBytes()
	check(err)
	head.Signature = ed25519.Sign(key, signed)
	check(store.commit(id, head))
	m := &mcpService{store: store, origin: "https://notes.example"}
	handler := m.handler(store)
	poll := func(details bool) string {
		t.Helper()
		req := httptest.NewRequest("GET", "/v2/vaults/"+id+"/proposals/watch/"+randomID(), nil)
		req.Header.Set("Authorization", "Bearer "+writer)
		if details {
			req.Header.Set("X-Rmcsv-Watch-Details", "1")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("watch returned HTTP %d", rec.Code)
		}
		return rec.Body.String()
	}
	if !wire.ValidID(poll(true)) {
		t.Fatal("offered a hint without an All share")
	}
	g := mcpGrant{Mode: "catalog", Resource: m.resource(), Recipient: randomID(), Connection: randomID(),
		SnapshotID: randomID(), AutoProof: randomID(), AutoSelection: randomID(), All: true}
	check(m.saveGrant(id, &g, nil))
	details := func() []string {
		t.Helper()
		fields := strings.Split(poll(true), ":")
		if len(fields) != 3 || fields[0] != poll(false) || !wire.ValidID(fields[1]) || fields[2] != head.ID() {
			t.Fatal("invalid watch details or changed legacy cursor")
		}
		return fields
	}
	first := details()
	mu := store.stripe(id)
	mu.Lock()
	store.changedInkLocked(id, store.inkFor(id))
	mu.Unlock()
	second := details()
	if second[0] == first[0] || second[1] != first[1] {
		t.Fatal("ink changed the selection or missed a wake")
	}
	g.AutoSelection = randomID()
	check(m.saveGrant(id, &g, nil))
	if details()[1] == first[1] {
		t.Fatal("selection change reported as handwriting only")
	}
	check(store.deposit(id, filepath.Join(store.vaultDir(id), "proposals"), randomID(),
		strings.NewReader(strings.Repeat("p", wire.MinProposalSize)), nil, nil))
	if !wire.ValidID(poll(true)) {
		t.Fatal("pending proposal was eligible for an ink-only wake")
	}
}
