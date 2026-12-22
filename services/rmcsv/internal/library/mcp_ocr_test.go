package library

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// Generated independently using Postcard 1.2, Serde's rc feature, hkdf
// 0.12 and aes-gcm 0.10 with the desktop's exact Page/Line/Word schema.
// The final tag checks packet framing, binding, padding and key derivation.
const (
	inkBook          = "10000000-0000-4000-8000-000000000001"
	inkHandle        = "b900b3a635d0b64a4f87c1f0afb00257382ec6683834688160fa484c81229dd5"
	inkVersion       = "cea59af4082f91be339050c305ab7527cd7b9ec5d621d353c08b9e9690251d07"
	correctedVersion = "e73faa23ceda0f11198b54d578aa44192ce56441c1537c111153534beb0fd7ca"
	inkTag           = "718b619eb97fce5d24ea9599a8d93315"
	inkRecord        = "02000303030303030303030303030303030303030303030303030303030303030303020000000000" +
		"00803e0000003f0000003e010005000000000000803e0000003f0000003e05436166c3a901044361" +
		"66650000003f000000000000803e0000003f0000003e010007000000000000803e0000003f000000" +
		"3e07726563656970740207726563697065730872656365697665720000003f800105050505050505" +
		"0505050505050505050505050505050505050505050505050501000000000000803e0000003f0000" +
		"003e010006000000000000803e0000003f0000003e0654726176656c000000003f"
)

func rustInkFixture(t *testing.T) (*vault.Owner, []byte) {
	t.Helper()
	return inkFixture(t, inkVersion)
}

func inkFixture(t *testing.T, tag string) (*vault.Owner, []byte) {
	t.Helper()
	o := &vault.Owner{Access: vault.Access{Key: bytes.Repeat([]byte{42}, 32), Vault: strings.Repeat("f", 64), Epoch: 7, ReadToken: strings.Repeat("e", 64), Checkpoint: &vault.Head{Sequence: 12}}, WriteToken: strings.Repeat("c", 64)}
	version, _ := hex.DecodeString(tag)
	salt := bytes.Repeat([]byte{17}, 32)
	nonce := bytes.Repeat([]byte{18}, 12)
	master, err := hkdf.Key(sha256.New, o.Key, salt, "rmcsv/v2/handwriting/record/v1", 32)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(master)
	if err != nil {
		t.Fatal(err)
	}
	box, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(inkRecord)
	if err != nil {
		t.Fatal(err)
	}
	plain := make([]byte, 4096)
	binary.BigEndian.PutUint32(plain, uint32(len(raw)))
	copy(plain[4:], raw)
	packet := box.Seal(bytes.Join([][]byte{version, salt, nonce}, nil), nonce, plain, []byte(o.Vault+":7:"+inkHandle+":"+tag))
	if tag == inkVersion && hex.EncodeToString(packet[len(packet)-16:]) != inkTag {
		t.Fatal("wire encoding differs from the Rust fixture")
	}
	return o, packet
}

func TestMCPInkRustInterop(t *testing.T) {
	o, packet := rustInkFixture(t)
	d := wire.MCPDocument{ID: inkBook, Kind: "notebook", Files: []wire.MCPFile{{Path: inkBook + "/p.rm"}}}
	var m manifest
	for _, member := range []struct{ path, value string }{
		{".cache/a", "cache"}, {".content", "{}"}, {".local", "local"}, {".metadata", "metadata"}, {".thumbnails/p.png", "thumbnail"}, {"/p.rm", "signed ink"}, {"/sidecar.json", "asset"},
	} {
		m.Entries = append(m.Entries, entry{Path: inkBook + member.path, Hash: digest([]byte(member.value)), Size: int64(len(member.value))})
	}
	if hex.EncodeToString(mcpInkAddress(o.Key, d.ID)) != inkHandle || m.mcpInkVersion(o.Key, &d) != inkVersion {
		t.Fatal("source binding differs from the native reader")
	}
	corrected := d
	corrected.CorrectedInkOrder = true
	if m.mcpInkVersion(o.Key, &corrected) != correctedVersion {
		t.Fatal("corrected order tag differs from the native reader")
	}
	m.Entries[3].Hash = digest([]byte("renamed"))
	if m.mcpInkVersion(o.Key, &d) != inkVersion {
		t.Fatal("rename invalidated recognition")
	}
	m.Entries[6].Hash = digest([]byte("changed asset"))
	if m.mcpInkVersion(o.Key, &d) == inkVersion {
		t.Fatal("missed a signed package change outside the renderer allowlist")
	}
	raw, err := openMCPInk(o, inkHandle, inkVersion, bytes.Clone(packet))
	if err != nil || hex.EncodeToString(raw) != inkRecord {
		t.Fatal("failed to open Rust record", err)
	}
	for i := range len(raw) {
		if _, err := projectMCPInk(raw[:i], 129); err == nil {
			t.Fatalf("accepted truncated record at offset %d", i)
		}
	}
	if _, err := projectMCPInk(append(bytes.Clone(raw), 0), 129); err == nil {
		t.Fatal("accepted trailing data")
	}
	if _, err := projectMCPInk(raw, 128); err == nil {
		t.Fatal("accepted non-existent sheet")
	}
	invalid := bytes.Clone(raw)
	invalid[53] = 4 // UTF-8 word ends partway through é.
	if _, err := projectMCPInk(invalid, 129); err == nil {
		t.Fatal("accepted a partial UTF-8 word")
	}
	for _, index := range []int{0, 32, 64, 76, len(packet) - 1} {
		bad := bytes.Clone(packet)
		bad[index] ^= 1
		if _, err := openMCPInk(o, inkHandle, inkVersion, bad); err == nil {
			t.Fatal("accepted changed ciphertext")
		}
	}
	o.Epoch++
	if _, err := openMCPInk(o, inkHandle, inkVersion, packet); err == nil {
		t.Fatal("accepted a prior epoch")
	}
}

func TestMCPOCRRefreshAndClear(t *testing.T) {
	o, packet := rustInkFixture(t)
	_, reordered := inkFixture(t, correctedVersion)
	key := bytes.Repeat([]byte{15}, 32)
	r := &wire.MCPRefresh{All: true, Connection: strings.Repeat("d", 64)}
	var reads, uploads atomic.Int32
	var state atomic.Int32
	sealed := make(chan []byte, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		prefix := "/v2/vaults/" + o.Vault
		switch {
		case req.Method == http.MethodGet && req.URL.Path == prefix+"/handwriting":
			records := map[string]string{}
			switch state.Load() {
			case 0, 3:
				records[inkHandle] = inkVersion
			case 1:
				records[inkHandle] = strings.Repeat("9", 64)
			case 4:
				records[inkHandle] = correctedVersion
			}
			_ = json.NewEncoder(w).Encode(mcpInkInventory{Revision: 12, Cursor: strings.Repeat("b", 64), Records: records})
		case req.Method == http.MethodGet && req.URL.Path == prefix+"/handwriting/"+inkHandle:
			reads.Add(1)
			if state.Load() == 3 {
				bad := bytes.Clone(packet)
				bad[100] ^= 1
				w.Write(bad)
			} else if state.Load() == 4 {
				w.Write(reordered)
			} else {
				w.Write(packet)
			}
		case req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, prefix+"/chatgpt/"+r.Connection+"/"):
			uploads.Add(1)
			data, err := io.ReadAll(req.Body)
			if err != nil || !strings.HasSuffix(req.URL.Path, digest(data)) || bytes.Contains(data, []byte("Café")) {
				t.Error("invalid encrypted derivative")
			}
			sealed <- data
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	o.URL = server.URL
	update := func(prior []wire.MCPDocument) []wire.MCPDocument {
		t.Helper()
		s := wire.MCPSnapshot{All: true, Ready: true, Documents: []wire.MCPDocument{{ID: inkBook, Kind: "notebook", PageCount: 129, OCRVersion: inkVersion}}}
		if err := copyMCPOCR(t.Context(), o, r, key, &s, prior); err != nil {
			t.Fatal(err)
		}
		if s.InkReset != r.InkReset {
			t.Fatal("snapshot did not retain the clear marker")
		}
		return s.Documents
	}
	if old := update(nil); len(old[0].Files) != 0 || old[0].OCRVersion != "" || reads.Load() != 0 || uploads.Load() != 0 {
		t.Fatal("legacy relay received OCR metadata or uploads")
	}
	r.InkGeneration = strings.Repeat("a", 64)
	first := update(nil)
	if len(first[0].Files) != 1 || first[0].OCRVersion != inkVersion || len(sealed) != 1 {
		t.Fatal("missing OCR projection")
	}
	f := first[0].Files[0]
	box, aad, err := wire.MCPFileBox(o.Vault, r.Connection, key, f.Hash)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := box.Open(nil, nil, <-sealed, aad)
	if err != nil || f.Path != inkBook+".ocr" || digest(plain) != f.Hash {
		t.Fatal("unexpected OCR file", err)
	}
	var pages []wire.MCPOCRPage
	if err = json.Unmarshal(plain, &pages); err != nil || len(pages) != 2 || pages[0].Number != 1 || pages[0].Text != "Café\nreceipt" || pages[0].Confidence != 0 || !slices.Equal(pages[0].Alternatives, []string{"Cafe", "recipes", "receiver"}) || pages[1].Number != 129 || pages[1].Text != "Travel" {
		t.Fatalf("unexpected projected pages: %v", pages)
	}
	same := update(first)
	if len(same[0].Files) != 1 || !slices.Equal(same[0].Files[0].Chunks, f.Chunks) || reads.Load() != 1 || uploads.Load() != 1 {
		t.Fatal("unchanged OCR was transferred again")
	}
	for _, mode := range []int32{1, 2, 3} {
		state.Store(mode)
		prior := first
		if mode == 3 {
			prior = nil
		}
		cleared := update(prior)
		if cleared[0].OCRVersion != "" || len(cleared[0].Files) != 0 {
			t.Fatal("stale, cleared or invalid cache exposed OCR")
		}
	}
	if reads.Load() != 2 || uploads.Load() != 1 {
		t.Fatal("unexpected transfer of invalid OCR")
	}
	// A clear and repopulation while offline can produce an identical
	// version, but the old derivative must not be reused.
	state.Store(0)
	r.InkReset = strings.Repeat("1", 64)
	replaced := update(first)
	if len(replaced[0].Files) != 1 || slices.Equal(replaced[0].Files[0].Chunks, f.Chunks) ||
		reads.Load() != 3 || uploads.Load() != 2 {
		t.Fatal("reused an OCR derivative from before the last clear")
	}
	s := wire.MCPSnapshot{All: true, Ready: true, InkReset: r.InkReset, Documents: []wire.MCPDocument{{
		ID: inkBook, Kind: "notebook", PageCount: 129, CorrectedInkOrder: true, OCRVersion: correctedVersion,
	}}}
	if err := copyMCPOCR(t.Context(), o, r, key, &s, first); err != nil || len(s.Documents[0].Files) != 0 ||
		s.Documents[0].OCRVersion != correctedVersion || reads.Load() != 3 || uploads.Load() != 2 {
		t.Fatalf("old rows attached to a different order: %v", err)
	}
	state.Store(4)
	empty := slices.Clone(s.Documents)
	if err := copyMCPOCR(t.Context(), o, r, key, &s, empty); err != nil || len(s.Documents[0].Files) != 1 ||
		s.Documents[0].OCRVersion != correctedVersion || reads.Load() != 4 || uploads.Load() != 3 {
		t.Fatalf("new record could not replace the old one: %v", err)
	}
}
