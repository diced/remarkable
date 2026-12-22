//go:build linux || darwin

package relay

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"rmcsv/internal/wire"
)

type interruptedRange struct{ *httptest.ResponseRecorder }

func (w interruptedRange) Write(b []byte) (int, error) {
	n, _ := w.ResponseRecorder.Write(b[:len(b)/2])
	return n, io.ErrUnexpectedEOF
}

func TestReadRevisionsAfterInterruption(t *testing.T) {
	s, id, next := revisionUsageStore(t)
	first := next(wire.Head{})
	second := next(first)
	if err := s.commit(id, first); err != nil {
		t.Fatal(err)
	}
	if err := s.commit(id, second); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	partial := interruptedRange{httptest.NewRecorder()}
	s.readRevisions(partial, req, id, 1, 2)
	if partial.Body.Len() == 0 || json.Valid(partial.Body.Bytes()) {
		t.Fatal("expected interrupted response")
	}
	for range 8 {
		t.Run("retry", func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()
			s.readRevisions(w, req, id, 1, 2)
			var got []wire.Head
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got) != 2 ||
				got[0].Verify() != nil || got[1].Verify() != nil || got[0].ID() != first.ID() ||
				got[1].ID() != second.ID() || got[1].Parent != got[0].ID() {
				t.Fatal("retry changed the signed history")
			}
		})
	}
}

func TestLatestSignatureOwnership(t *testing.T) {
	s, id, next := revisionUsageStore(t)
	first := next(wire.Head{})
	want := first.ID()
	if err := s.commit(id, first); err != nil {
		t.Fatal(err)
	}
	read := func() wire.Head {
		t.Helper()
		h, err := s.latest(id)
		if err != nil {
			t.Fatal(err)
		}
		if h.Verify() != nil || h.ID() != want {
			t.Fatal("a caller changed the cached signature")
		}
		return h
	}
	first.Signature[0] ^= 1 // The writer retains ownership of its input.
	read().Signature[0] ^= 1
	read()
	s.heads.Delete(id) // Also exercise the initial read from disk.
	read().Signature[0] ^= 1
	read()
}

func TestVerifiedRevisionRequiresCurrentRecord(t *testing.T) {
	s, id, next := revisionUsageStore(t)
	first := next(wire.Head{})
	if err := s.commit(id, first); err != nil {
		t.Fatal(err)
	}
	read := func() wire.Head {
		t.Helper()
		h, err := s.revision(id, 1)
		if err != nil || h.Verify() != nil || h.ID() != first.ID() {
			t.Fatalf("invalid revision: %v", err)
		}
		return h
	}
	for range 2 {
		// A caller must not own the signature stored in either cache path.
		read().Signature[0] ^= 1
	}
	damaged := read()
	damaged.Signature[0] ^= 1
	path := filepath.Join(s.revisions(id), "1")
	install := func(path string, h wire.Head) {
		t.Helper()
		data, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Use the original bytes under the wrong sequence (same slot) and vault.
	install(filepath.Join(s.revisions(id), "257"), first)
	if _, err := s.revision(id, 257); !errors.Is(err, errDamaged) {
		t.Fatalf("wrong sequence after warm read: %v", err)
	}
	other := randomID()
	if err := s.register(other, credentials{ReadHash: randomID(), WriteHash: randomID()}); err != nil {
		t.Fatal(err)
	}
	install(filepath.Join(s.revisions(other), "1"), first)
	if _, err := s.revision(other, 1); !errors.Is(err, errDamaged) {
		t.Fatalf("wrong vault after warm read: %v", err)
	}
	install(path, damaged) // Same vault, sequence and length, different bytes.
	if _, err := s.revision(id, 1); !errors.Is(err, errDamaged) {
		t.Fatalf("bad signature after warm read: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.revision(id, 1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing revision after warm read: %v", err)
	}
	install(path, first)
	read()
}

func BenchmarkReadRevisionRange(b *testing.B) {
	s, id, next := revisionUsageStore(b)
	var head wire.Head
	for range wire.MaxBatchRevisions {
		head = next(head)
		if err := s.commit(id, head); err != nil {
			b.Fatal(err)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	w.Body = nil
	s.readRevisions(w, req, id, 1, head.Sequence)
	if w.Code != http.StatusOK {
		b.Fatal(w.Code)
	}
	b.ReportAllocs()
	for b.Loop() {
		s.readRevisions(w, req, id, 1, head.Sequence)
	}
}
