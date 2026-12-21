//go:build linux || darwin

package main

import (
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
			t.Fatalf("failed to enqueue sealed PDF, HTTP %d", res.StatusCode)
		}
	}
	base := base64.StdEncoding.EncodeToString(baseline.Signature)
	// Possession of the upload recipient must never allow a general
	// library edit. Missing folders must conflict rather than fall back.
	submit(strings.Repeat("a", 64), map[string]any{"version": 1, "base": base, "action": "trash", "document": seed}, "")
	change := map[string]any{"version": 1, "base": base, "action": "upload", "format": "pdf", "name": "Notes", "parent": "", "folder": "Inbox"}
	submit(strings.Repeat("b", 64), change, pdf)
	change["folder"] = "Work/Inbox"
	id := strings.Repeat("c", 64)
	submit(id, change, pdf)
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
	if len(files) != len(original)+3 {
		t.Fatalf("expected three new files, found %d", len(files)-len(original))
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
	if meta.text("visibleName") != "Notes" || meta.text("parent") != inbox {
		t.Error("unexpected PDF title or destination")
	}
}
