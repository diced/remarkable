package relay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"rmcsv/internal/wire"
)

func sharedPDFFixture(t testing.TB, body []byte) (*mcpService, *sharedView, wire.MCPFile) {
	t.Helper()
	m := &mcpService{store: &Store{dir: t.TempDir()}}
	s := &sharedView{vault: randomID(), grant: mcpGrant{Connection: randomID(), capability: make([]byte, 32)}}
	dir := m.mcpChunkDir(s.vault, s.grant.Connection)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(body)
	f := wire.MCPFile{Path: "10000000-0000-4000-8000-000000000001.pdf", Size: int64(len(body)), Hash: hex.EncodeToString(hash[:])}
	box, aad, err := wire.MCPFileBox(s.vault, s.grant.Connection, s.grant.capability, f.Hash)
	if err != nil {
		t.Fatal(err)
	}
	for chunk := range slices.Chunk(body, 1<<20) {
		data := box.Seal(nil, nil, chunk, aad)
		sum := sha256.Sum256(data)
		id := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(dir, id), data, 0600); err != nil {
			t.Fatal(err)
		}
		f.Chunks = append(f.Chunks, id)
	}
	return m, s, f
}

func TestMCPSharedFileChunks(t *testing.T) {
	// Full-size chunks with distinct contents and a short final chunk.
	body := bytes.Repeat([]byte{'a'}, 2<<20+19)
	body[1<<20] = 'b'
	body[len(body)-1] = 'c'
	m, s, file := sharedPDFFixture(t, body)
	var got bytes.Buffer
	if err := m.writeSharedFile(t.Context(), s, file, &got); err != nil || !bytes.Equal(got.Bytes(), body) {
		t.Fatalf("restored bytes differ: %v", err)
	}
	reordered := file
	reordered.Chunks = slices.Clone(file.Chunks)
	reordered.Chunks[0], reordered.Chunks[1] = reordered.Chunks[1], reordered.Chunks[0]
	if err := m.writeSharedFile(t.Context(), s, reordered, io.Discard); !errors.Is(err, errDamaged) {
		t.Fatalf("accepted reordered chunks: %v", err)
	}
	short := file
	short.Size--
	if err := m.writeSharedFile(t.Context(), s, short, io.Discard); !errors.Is(err, errDamaged) {
		t.Fatalf("accepted incorrect file length: %v", err)
	}
	other := file
	other.Hash = tokenHash("different file")
	got.Reset()
	if err := m.writeSharedFile(t.Context(), s, other, &got); err == nil || got.Len() != 0 {
		t.Fatal("released bytes under the wrong file identity")
	}
}

func TestMCPSharedFileBounds(t *testing.T) {
	body := []byte("short file")
	m, s, file := sharedPDFFixture(t, body)
	var got bytes.Buffer
	if err := m.writeSharedFile(t.Context(), s, file, &got); err != nil || !bytes.Equal(got.Bytes(), body) {
		t.Fatalf("short file did not round-trip: %v", err)
	}
	name := filepath.Join(m.mcpChunkDir(s.vault, s.grant.Connection), file.Chunks[0])
	sealed, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]byte{sealed[:len(sealed)-1], append(sealed, 0)} {
		if err := os.WriteFile(name, invalid, 0600); err != nil {
			t.Fatal(err)
		}
		got.Reset()
		if err := m.writeSharedFile(t.Context(), s, file, &got); !errors.Is(err, errDamaged) || got.Len() != 0 {
			t.Fatal("accepted a shortened chunk or trailing bytes")
		}
	}
}

// Isolate local chunk reads, decryption and digest checks from PDF rendering.
func BenchmarkMCPReadSharedPDF(b *testing.B) {
	body := bytes.Repeat([]byte{' '}, 64<<20)
	copy(body, "%PDF-1.7\n")
	copy(body[len(body)-6:], "%%EOF\n")
	m, s, f := sharedPDFFixture(b, body)
	b.SetBytes(f.Size)
	b.ReportAllocs()
	for b.Loop() {
		if err := m.writeSharedFile(b.Context(), s, f, io.Discard); err != nil {
			b.Fatal(err)
		}
	}
}
