//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"rmcsv/internal/library"
)

type interruptedUpload struct {
	*bytes.Reader
	cancel context.CancelFunc
}

func (r interruptedUpload) Read(buf []byte) (int, error) {
	n, err := r.Reader.Read(buf)
	r.cancel()
	return n, err
}

func TestNativePutStopsDuringStaging(t *testing.T) {
	f := newQueueFixture(t)
	data := make([]byte, 2<<20)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	body := interruptedUpload{bytes.NewReader(data), cancel}
	_, err := f.backend.Put(ctx, digest(data), body, int64(len(data)), "")
	if !errors.Is(err, context.Canceled) || body.Len() == 0 || f.calls.Load() != 0 {
		t.Fatalf("canceled at first read, consumed %d bytes, relay calls %d, error %v", len(data)-body.Len(), f.calls.Load(), err)
	}
}

func TestNativeMissingRepeatedIDs(t *testing.T) {
	f := newQueueFixture(t)
	one, two := digest([]byte("one")), digest([]byte("two"))
	check := func(want []string) {
		t.Helper()
		got, err := f.backend.Missing(t.Context(), []string{one, two, two, one})
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("missing %v, want %v, err %v", got, want, err)
		}
	}
	check([]string{one, two, two, one})
	if _, err := f.backend.Put(t.Context(), one, bytes.NewBufferString("one"), 3, ""); err != nil {
		t.Fatal(err)
	}
	check([]string{two, two})
}

func TestStageOriginal(t *testing.T) {
	f := newQueueFixture(t)
	ctx := t.Context()
	const name = "20000000-0000-4000-8000-000000000002.pdf"
	data := bytes.Repeat([]byte("a"), 1<<20+27)
	copy(data, "%PDF-1.4\n")
	original, err := library.StoreNativeObject(ctx, f.owner, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]library.NativeObject{"10000000-0000-4000-8000-000000000001.pdf": original}
	dir := t.TempDir()
	stage := func() library.NativeObject {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		f.calls.Store(0)
		refs, err := f.backend.stageRefs(ctx, f.owner, dir, files)
		if err != nil {
			t.Fatal(err)
		}
		return refs[name]
	}
	if ref := stage(); f.calls.Load() != 0 || ref.Hash != original.Hash || !slices.Equal(ref.Chunks, original.Chunks) {
		t.Fatal("a second copy should reuse the existing original without transferring it")
	}

	// Only the last byte differs. Staging must upload from byte zero after
	// the unsuccessful comparison and authenticate the complete new file.
	data[len(data)-1]++
	changed := stage()
	if f.calls.Load() == 0 || changed.Hash != digest(data) {
		t.Fatal("reused a different original of the same length")
	}
	var restored bytes.Buffer
	if err := library.FetchNativeObject(ctx, f.owner, changed, &restored); err != nil || !bytes.Equal(restored.Bytes(), data) {
		t.Fatalf("incorrect replacement bytes: %v", err)
	}
}

func TestMatchingOriginalScope(t *testing.T) {
	const book = "10000000-0000-4000-8000-000000000001"
	data := make([]byte, 1<<20)
	ref := library.NativeObject{Hash: digest(data), Size: int64(len(data)), Epoch: 3}
	files := map[string]library.NativeObject{book + ".epub": ref}
	for _, candidate := range []struct {
		name  string
		epoch uint64
	}{
		{book + ".pdf", ref.Epoch},
		{book + "/nested.epub", ref.Epoch},
		{book + ".epub", ref.Epoch + 1},
	} {
		r := bytes.NewReader(data)
		got, err := matchingOriginal(t.Context(), files, candidate.epoch, candidate.name, ref.Size, r)
		if err != nil || got.Hash != "" || r.Len() != len(data) {
			t.Fatal("considered a different format, nested attachment or prior epoch")
		}
	}
	for _, src := range [][]byte{data[:len(data)-1], append(data, 0)} {
		got, err := matchingOriginal(t.Context(), files, ref.Epoch, book+".epub", ref.Size, bytes.NewReader(src))
		if err == nil || got.Hash != "" {
			t.Fatal("accepted a truncated or growing original")
		}
		if len(src) < len(data) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("unexpected short read error: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := matchingOriginal(ctx, files, ref.Epoch, book+".epub", ref.Size, bytes.NewReader(data))
	if !errors.Is(err, context.Canceled) || got.Hash != "" {
		t.Fatal("accepted a canceled staged read")
	}
}
