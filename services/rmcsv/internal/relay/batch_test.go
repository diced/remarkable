//go:build linux || darwin

package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"rmcsv/internal/wire"
)

func newTransferStore(t testing.TB) (*Store, string) {
	t.Helper()
	s, err := Open(t.TempDir(), randomID())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	id := randomID()
	if err := s.register(id, credentials{ReadHash: randomID(), WriteHash: randomID()}); err != nil {
		t.Fatal(err)
	}
	return s, id
}

func batchObject(t testing.TB, s *Store, vault string, data []byte) string {
	t.Helper()
	sum := sha256.Sum256(data)
	id := hex.EncodeToString(sum[:])
	if err := s.putObject(vault, id, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	return id
}

func mixedBatch(t testing.TB) (*Store, string, string, []byte) {
	t.Helper()
	s, vault := newTransferStore(t)
	ids := make([]string, wire.MaxBatchObjects)
	var want []byte
	for i := range ids {
		// Padded chunks with a 60-byte envelope. An uncapped doubling
		// strategy outgrows a full batch buffer before reading the last file.
		n := 60<<10 + 60
		if i == 0 {
			n = 36<<10 + 60
		}
		data := bytes.Repeat([]byte{byte(i + 1)}, n)
		ids[i] = batchObject(t, s, vault, data)
		want = append(want, data...)
	}
	return s, vault, strings.Join(ids, ","), want
}

func TestReadBatchMixedSizes(t *testing.T) {
	s, vault, path, want := mixedBatch(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	s.readBatch(w, req, vault, path)
	if w.Code != http.StatusOK || w.Header().Get("Content-Length") != strconv.Itoa(len(want)) || !bytes.Equal(w.Body.Bytes(), want) {
		t.Fatal("batch lost bytes or changed the object order")
	}
	select {
	case buf := <-s.batchBuffers:
		if len(buf) != 0 || cap(buf) < len(want) || cap(buf) > wire.MaxBatchObjects*wire.MaxBatchObjectBytes {
			t.Fatalf("retained buffer len=%d cap=%d", len(buf), cap(buf))
		}
		s.batchBuffers <- buf
	default:
		t.Fatal("mixed-size batch discarded its buffer")
	}

	// Overlap more readers than there are retained buffers. Smaller,
	// repeated reads must never include another response's bytes.
	ids := strings.Split(path, ",")
	for i := 1; i <= 6; i++ {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()
			s.readBatch(w, req, vault, ids[i]+","+ids[i])
			if !bytes.Equal(w.Body.Bytes(), bytes.Repeat([]byte{byte(i + 1)}, 2*(60<<10+60))) {
				t.Fatal("incorrect response to concurrent read")
			}
		})
	}
}

func TestReadBatchAllOrError(t *testing.T) {
	s, vault := newTransferStore(t)
	first := batchObject(t, s, vault, []byte("first ciphertext"))
	large := batchObject(t, s, vault, make([]byte, wire.MaxBatchObjectBytes+1))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for id, status := range map[string]int{large: http.StatusServiceUnavailable, randomID(): http.StatusNotFound} {
		w := httptest.NewRecorder()
		s.readBatch(w, req, vault, first+","+id)
		if w.Code != status || w.Body.String() != http.StatusText(status)+"\n" {
			t.Fatalf("partial response on error: %d %q", w.Code, w.Body.String())
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := httptest.NewRecorder()
	s.readBatch(w, req.WithContext(ctx), vault, first+","+first)
	if w.Body.Len() != 0 || w.Header().Get("Content-Length") != "" {
		t.Fatal("wrote a canceled response")
	}
}

func BenchmarkReadBatchMixedSizes(b *testing.B) {
	s, vault, path, want := mixedBatch(b)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	w.Body = nil // Discard response bytes.
	s.readBatch(w, req, vault, path)
	if w.Code != http.StatusOK || w.Header().Get("Content-Length") != strconv.Itoa(len(want)) {
		b.Fatal("incorrect batch response")
	}
	b.SetBytes(int64(len(want)))
	b.ReportAllocs()
	for b.Loop() {
		s.readBatch(w, req, vault, path)
	}
}
