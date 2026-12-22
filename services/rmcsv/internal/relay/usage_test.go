//go:build linux || darwin

package relay

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"rmcsv/internal/wire"
)

func revisionUsageStore(t testing.TB) (*Store, string, func(wire.Head) wire.Head) {
	t.Helper()
	s, err := Open(t.TempDir(), randomID())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(pub)
	if err := s.register(id, credentials{ReadHash: randomID(), WriteHash: randomID()}); err != nil {
		t.Fatal(err)
	}
	manifest := batchObject(t, s, id, []byte("opaque manifest"))
	return s, id, func(last wire.Head) wire.Head {
		h := wire.Head{Vault: id, Sequence: last.Sequence + 1, Parent: last.ID(), Manifest: manifest}
		message, err := h.SigningBytes()
		if err != nil {
			t.Fatal(err)
		}
		h.Signature = ed25519.Sign(key, message)
		return h
	}
}

func TestRevisionUsageAfterCommit(t *testing.T) {
	s, id, next := revisionUsageStore(t)
	dir := s.revisions(id)
	var head wire.Head
	commit := func(h wire.Head, warm bool) {
		t.Helper()
		if err := s.commit(id, h); err != nil {
			t.Fatal(err)
		}
		head = h
		cached, ok := s.sizes.Load(dir)
		actual, err := countFiles(dir)
		if err != nil || ok != warm || warm && cached != actual {
			t.Fatalf("warm=%v cached=%v actual=%v error=%v", warm, cached, actual, err)
		}
		u, err := s.usage(t.Context(), id)
		if err != nil || u.Revisions != actual || uint64(actual.Count) != head.Sequence {
			t.Fatalf("reported %v, disk %v, error %v", u.Revisions, actual, err)
		}
	}
	commit(next(head), false)
	for range 9 { // Cross the first change in the encoded sequence length.
		commit(next(head), true)
	}
	commit(head, true) // Retrying an already committed head cannot count twice.

	// A scan that was underway at commit time must not replace newer totals.
	pending := &sizeScan{}
	s.sizes.Store(dir, pending)
	commit(next(head), false)
	if s.sizes.CompareAndSwap(dir, pending, totals{}) {
		t.Fatal("a stale scan still owns the measurement")
	}
	s.sizes.Store(dir, totals{Count: 2, Bytes: 1})
	commit(next(head), false)

	// Force installation of the next file to fail after the head is cached.
	h := next(head)
	path := filepath.Join(dir, strconv.FormatUint(h.Sequence, 10))
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.commit(id, h); err == nil {
		t.Fatal("unexpected successful append")
	}
	if _, err := s.usage(t.Context(), id); !errors.Is(err, errDamaged) {
		t.Fatalf("failed append hid damage: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	commit(h, false)
}

func TestRevisionUsageConcurrent(t *testing.T) {
	s, id, next := revisionUsageStore(t)
	var heads [13]wire.Head
	var want [13]totals
	for i := 1; i < len(heads); i++ {
		heads[i] = next(heads[i-1])
		body, err := json.Marshal(heads[i])
		if err != nil {
			t.Fatal(err)
		}
		want[i] = totals{Count: int64(i), Bytes: want[i-1].Bytes + int64(len(body))}
	}
	var wg sync.WaitGroup
	done := make(chan struct{})
	defer func() { close(done); wg.Wait() }()
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				u, err := s.usage(t.Context(), id)
				n := u.Revisions.Count
				if err != nil || n < 0 || n >= int64(len(want)) || u.Revisions != want[n] {
					t.Errorf("inconsistent revision totals %v, error %v", u.Revisions, err)
					return
				}
			}
		})
	}
	for i, h := range heads {
		if i%2 == 0 {
			// Exercise cold scans alongside appends as well as warm reads.
			s.sizes.Delete(s.revisions(id))
		}
		if i != 0 {
			if err := s.commit(id, h); err != nil {
				t.Fatal(err)
			}
		}
		u, err := s.usage(t.Context(), id)
		if err != nil || u.Revisions != want[i] {
			t.Fatalf("after commit %d got %v, error %v", i, u.Revisions, err)
		}
	}
}

func BenchmarkCommitWithUsage(b *testing.B) {
	s, id, next := revisionUsageStore(b)
	dir := s.revisions(id)
	var h wire.Head
	// Seed retained history without timing 4,096 individual disk syncs.
	for range 4096 {
		h = next(h)
		body, err := json.Marshal(h)
		if err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, strconv.FormatUint(h.Sequence, 10)), body, 0600); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := s.usage(b.Context(), id); err != nil {
		b.Fatal(err)
	}
	if _, err := s.latest(id); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		h = next(h)
		if err := s.commit(id, h); err != nil {
			b.Fatal(err)
		}
		u, err := s.usage(b.Context(), id)
		if err != nil || uint64(u.Revisions.Count) != h.Sequence {
			b.Fatalf("revision totals %v, error %v", u.Revisions, err)
		}
	}
}

func TestUsageProposalPreviews(t *testing.T) {
	s, id := newTransferStore(t)
	dir := s.vaultDir(id)
	const maxPreview = wire.MinProposalSize + wire.MaxProposalHeader
	body := make([]byte, wire.MinProposalSize)
	previews := map[string][]byte{
		randomID(): nil,
		randomID(): bytes.Repeat([]byte{1}, wire.MinProposalSize),
		randomID(): bytes.Repeat([]byte{2}, maxPreview),
	}
	var path string
	for name, preview := range previews {
		if err := s.deposit(id, filepath.Join(dir, "proposals"), name, bytes.NewReader(body), preview, nil); err != nil {
			t.Fatal(err)
		}
		if len(preview) == maxPreview {
			prefix := filepath.Join(dir, "proposal-info", name)
			path = prefix + ".preview"
			if err := os.WriteFile(prefix+".conflict", nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	u, err := s.usage(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if u.Pending != (totals{3, 3 * wire.MinProposalSize}) || u.Conflicts != 1 ||
		u.PreviewBytes != wire.MinProposalSize+maxPreview || u.TotalBytes != u.Pending.Bytes+u.PreviewBytes {
		t.Fatalf("incorrect pending totals: %+v", u)
	}
	rows, err := s.proposalIndexLocked(id, true)
	if err != nil || len(rows) != len(previews) {
		t.Fatalf("proposal index: %d entries, %v", len(rows), err)
	}
	for _, row := range rows {
		if !bytes.Equal(row.Preview, previews[row.ID]) {
			t.Fatal("proposal preview changed")
		}
	}

	checkError := func(t *testing.T, want error) {
		t.Helper()
		if _, err := s.usage(t.Context(), id); !errors.Is(err, want) {
			t.Errorf("usage returned %v, want %v", err, want)
		}
		if _, err := s.proposalIndexLocked(id, true); !errors.Is(err, want) {
			t.Errorf("proposal index returned %v, want %v", err, want)
		}
		if _, err := s.proposalIndexLocked(id, false); err != nil {
			t.Errorf("tablet list depends on the preview: %v", err)
		}
	}
	t.Run("unreadable", func(t *testing.T) {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(path, 0600)
		if f, err := os.Open(path); err == nil {
			f.Close()
			t.Skip("current user bypasses file permissions")
		}
		checkError(t, fs.ErrPermission)
	})
	for _, n := range []int{0, wire.MinProposalSize - 1, maxPreview + 1} {
		if err := os.WriteFile(path, make([]byte, n), 0600); err != nil {
			t.Fatal(err)
		}
		checkError(t, errDamaged)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	checkError(t, errDamaged)
}

func BenchmarkUsageWithPreviews(b *testing.B) {
	s, id := newTransferStore(b)
	dir := filepath.Join(s.vaultDir(id), "proposals")
	preview := make([]byte, wire.MinProposalSize+wire.MaxProposalHeader)
	for range maxPendingProposals {
		if err := s.deposit(id, dir, randomID(), bytes.NewReader(preview), preview, nil); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		u, err := s.usage(b.Context(), id)
		if err != nil || u.PreviewBytes != int64(maxPendingProposals*len(preview)) {
			b.Fatalf("preview bytes %d, error %v", u.PreviewBytes, err)
		}
	}
}
