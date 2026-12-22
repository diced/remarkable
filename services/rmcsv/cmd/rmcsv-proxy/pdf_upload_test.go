//go:build linux || darwin

package main

import (
	"archive/zip"
	"bytes"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/library"
	"rmcsv/internal/relay"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

func TestPDFUploadThroughNativeSync(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	token := strings.Repeat("x", 32)
	store, err := relay.Open(t.TempDir(), token)
	check(err)
	defer store.Close()
	server := httptest.NewServer(store)
	defer server.Close()

	owner, err := vault.NewOwner(server.URL)
	check(err)
	check(library.Register(ctx, owner, token))
	state, unlockOwner, err := endpoint.StateLock(filepath.Join(t.TempDir(), "tablet"), "proxy")
	check(err)
	check(vault.Create(state, owner))
	const (
		seed  = "10000000-0000-4000-8000-000000000001"
		work  = "20000000-0000-4000-8000-000000000002"
		inbox = "30000000-0000-4000-8000-000000000003"
	)
	original := map[string]string{
		seed + ".metadata":  `{"type":"DocumentType","visibleName":"Seed"}`,
		seed + ".content":   `{"fileType":"notebook"}`,
		work + ".metadata":  `{"type":"CollectionType","visibleName":"Work"}`,
		work + ".content":   "{}",
		inbox + ".metadata": `{"type":"CollectionType","visibleName":"Inbox","parent":"` + work + `"}`,
		inbox + ".content":  "{}",
	}
	source := t.TempDir()
	for name, data := range original {
		check(os.WriteFile(filepath.Join(source, name), []byte(data), 0600))
	}
	check(library.Publish(ctx, owner, state, source))
	unlockOwner()
	baseline := owner.Checkpoint
	reader, err := vault.NewReader()
	check(err)
	pub, err := reader.PublicKey()
	check(err)
	grant, err := owner.Grant(pub)
	check(err)
	check(reader.Accept(grant, owner.Vault))
	// A blank one-page PDF with a complete cross-reference table.
	const pdf = "%PDF-1.4\n" +
		"1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n" +
		"2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n" +
		"3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>\nendobj\n" +
		"xref\n0 4\n0000000000 65535 f\r\n0000000009 00000 n\r\n0000000058 00000 n\r\n0000000115 00000 n\r\n" +
		"trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n186\n%%EOF\n"
	// Use the same recipient derivation as the approving web reader.
	seedKey, err := hkdf.Key(sha256.New, reader.Key, []byte(reader.Vault), "rmcsv/v2/mcp-recipient", 32)
	check(err)
	private, err := ecdh.X25519().NewPrivateKey(seedKey)
	check(err)
	recipient := hex.EncodeToString(private.PublicKey().Bytes())
	submit := func(id string, change map[string]any, payload string) {
		t.Helper()
		header, err := json.Marshal(change)
		check(err)
		box, err := wire.SealMCPUpload(recipient, reader.Vault, id, false, header, []byte(payload))
		check(err)
		req, err := http.NewRequestWithContext(ctx, "PUT", reader.URL+"/v2/vaults/"+reader.Vault+"/proposals/"+id, bytes.NewReader(box))
		check(err)
		req.Header.Set("Authorization", "Bearer "+reader.ReadToken)
		res, err := http.DefaultClient.Do(req)
		check(err)
		res.Body.Close()
		if res.StatusCode != http.StatusNoContent {
			t.Fatalf("failed to enqueue sealed change, HTTP %d", res.StatusCode)
		}
	}
	base := base64.StdEncoding.EncodeToString(baseline.Signature)
	// Possession of the upload recipient must never allow a general
	// library edit. Missing folders must conflict rather than fall back.
	submit(strings.Repeat("a", 64), map[string]any{"version": 1, "base": base, "action": "trash", "document": seed}, "")
	change := map[string]any{"version": 1, "base": base, "created": time.Now().UnixMilli(), "action": "upload", "format": "pdf", "name": "Notes & papers", "parent": "", "folder": "Inbox"}
	submit(strings.Repeat("b", 64), change, pdf)
	change["folder"] = "Work/Inbox"
	id := strings.Repeat("c", 64)
	submit(id, change, pdf)

	// A hosted folder and an EPUB follow the same native staging path.
	var book bytes.Buffer
	archive := zip.NewWriter(&book)
	for name, value := range map[string]string{"mimetype": "application/epub+zip", "META-INF/container.xml": "<container/>"} {
		member, err := archive.Create(name)
		check(err)
		_, err = member.Write([]byte(value))
		check(err)
	}
	check(archive.Close())
	folderID, epubID := strings.Repeat("d", 64), strings.Repeat("e", 64)
	submit(folderID, map[string]any{"version": 1, "base": base, "action": "folder", "name": "Projects", "parent": "", "folder": "Work"}, "")
	submit(epubID, map[string]any{"version": 1, "base": base, "action": "upload", "format": "epub", "name": "Book", "parent": "", "folder": "Work/Inbox"}, book.String())
	// The reader can enqueue work. Only the tablet can advance the signed head.
	check(library.CheckPublishCheckpoint(ctx, owner))
	backend, err := openNativeBackend(state)
	check(err)
	_, err = backend.Head(ctx)
	check(err)
	pending, err := library.ProposalIndex(ctx, owner)
	check(err)
	if len(pending) != 2 || !pending[0].Conflict || !pending[1].Conflict || pending[0].ID == id || pending[1].ID == id {
		t.Fatalf("only the invalid operations should remain as conflicts, pending %v", pending)
	}
	dest := filepath.Join(t.TempDir(), "restored")
	head, err := library.Restore(ctx, reader.Access, dest)
	check(err)
	if head.Sequence != baseline.Sequence+1 || head.Parent != baseline.ID() {
		t.Fatal("expected a single signed successor to the seed snapshot")
	}
	files, err := os.ReadDir(dest)
	check(err)
	if len(files) != len(original)+8 {
		t.Fatalf("expected eight new files, found %d", len(files)-len(original))
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dest, name))
		check(err)
		return data
	}
	for name, data := range original {
		if string(read(name)) != data {
			t.Errorf("native upload changed %s", name)
		}
	}
	doc := newDocumentID(id)
	if string(read(doc+".pdf")) != pdf {
		t.Error("restored PDF differs from the upload")
	}
	content, err := readFields(read(doc + ".content"))
	check(err)
	if content.text("fileType") != "pdf" {
		t.Error("native descriptor did not identify a PDF")
	}
	meta, err := readFields(read(doc + ".metadata"))
	check(err)
	if meta.text("visibleName") != "Notes & papers" || meta.text("parent") != inbox {
		t.Error("unexpected PDF title or destination")
	}

	folder, epub := newDocumentID(folderID), newDocumentID(epubID)
	meta, err = readFields(read(folder + ".metadata"))
	check(err)
	if meta.text("type") != "CollectionType" || meta.text("parent") != work || meta.text("visibleName") != "Projects" {
		t.Error("unexpected folder metadata")
	}
	if !bytes.Equal(read(epub+".epub"), book.Bytes()) {
		t.Error("restored EPUB differs from the upload")
	}

	// Only the separate organize capability may change existing items.
	connection := strings.Repeat("f", 64)
	key, err := hkdf.Key(sha256.New, reader.Key, []byte(reader.Vault), "rmcsv/v2/chatgpt/organize/"+connection+"/0", 32)
	check(err)
	base = base64.StdEncoding.EncodeToString(head.Signature)
	edit := func(id, action, document, field string, value any, macID string) {
		t.Helper()
		fields := map[string]any{"version": 1, "base": base, "created": time.Now().UnixMilli(), "action": action, "document": document, field: value}
		if macID != "" {
			parent, _ := fields["parent"].(string)
			name, _ := fields["name"].(string)
			var favorite *bool
			if f, ok := fields["favorite"].(bool); ok {
				favorite = &f
			}
			fields["authorization"] = wire.MCPAuthorization{Connection: connection, MAC: wire.MCPActionMAC(key, reader.Vault, macID, base, action, document, parent, name, favorite)}
		}
		submit(id, fields, "")
	}
	moveID, renameID, favoriteID := strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64)
	edit(strings.Repeat("4", 64), "rename", epub, "name", "Missing authority", "")
	edit(strings.Repeat("5", 64), "move", seed, "parent", folder, moveID)
	edit(moveID, "move", seed, "parent", folder, moveID)
	edit(renameID, "rename", epub, "name", "Reading & notes", renameID)
	edit(favoriteID, "favorite", doc, "favorite", true, favoriteID)
	// The native metadata precondition must reject a second rename using
	// the old snapshot, even if the authorization is otherwise valid.
	staleID := strings.Repeat("6", 64)
	edit(staleID, "rename", epub, "name", "Stale", staleID)
	_, err = backend.Head(ctx)
	check(err)
	pending, err = library.ProposalIndex(ctx, owner)
	check(err)
	if len(pending) != 5 {
		t.Fatalf("expected only conflicts to remain, got %v", pending)
	}
	for _, change := range pending {
		if !change.Conflict || change.ID == moveID || change.ID == renameID || change.ID == favoriteID {
			t.Fatalf("unexpected pending edit %v", change)
		}
	}
	dest = filepath.Join(t.TempDir(), "organized")
	final, err := library.Restore(ctx, reader.Access, dest)
	check(err)
	if final.Parent != head.ID() || final.Sequence != head.Sequence+1 {
		t.Fatal("unexpected signed revision after edits")
	}
	moved, err := readFields(read(seed + ".metadata"))
	check(err)
	renamed, err := readFields(read(epub + ".metadata"))
	check(err)
	pinned, err := readFields(read(doc + ".metadata"))
	check(err)
	if moved.text("parent") != folder || renamed.text("visibleName") != "Reading & notes" || string(pinned["pinned"]) != "true" {
		t.Fatal("authorized changes did not reach the native library")
	}
	if !bytes.Equal(read(epub+".epub"), book.Bytes()) || string(read(doc+".pdf")) != pdf || string(read(seed+".content")) != original[seed+".content"] {
		t.Fatal("metadata edits changed document bytes")
	}

	// The explicit empty parent is a move to My files.
	base = base64.StdEncoding.EncodeToString(final.Signature)
	rootID := strings.Repeat("7", 64)
	edit(rootID, "move", doc, "parent", "", rootID)
	_, err = backend.Head(ctx)
	check(err)
	dest = filepath.Join(t.TempDir(), "moved-to-root")
	root, err := library.Restore(ctx, reader.Access, dest)
	check(err)
	moved, err = readFields(read(doc + ".metadata"))
	check(err)
	if root.Parent != final.ID() || string(moved["parent"]) != `""` || string(moved["pinned"]) != "true" || string(read(doc+".pdf")) != pdf {
		t.Fatal("move to My files did not preserve the PDF")
	}
}
