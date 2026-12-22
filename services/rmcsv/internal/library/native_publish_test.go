//go:build linux || darwin

package library

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"rmcsv/internal/relay"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// Exercise real encrypted publication against a disposable relay without
// opening a socket. The multi-chunk rotation path reads and writes concurrently.
type nativeTestRelay struct {
	sync.Mutex
	store                                      http.Handler
	batches, singles, writes                   int
	legacy, badBatch, missingHead, badReadback bool
	lastPut                                    string
}

func (f *nativeTestRelay) RoundTrip(r *http.Request) (*http.Response, error) {
	f.Lock()
	defer f.Unlock()
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	w := httptest.NewRecorder()
	path := r.URL.Path
	batch := strings.Contains(path, "/object-batch/")
	switch {
	case batch:
		f.batches++
	case r.Method == "PUT":
		f.writes++
		f.lastPut = path
	case strings.Contains(path, "/objects/"):
		f.singles++
	}
	if (batch && f.legacy) || (f.missingHead && strings.HasSuffix(path, "/head")) {
		http.NotFound(w, r)
	} else {
		f.store.ServeHTTP(w, r)
	}
	if r.Method == "GET" && w.Body.Len() > 0 && ((f.badBatch && batch) || (f.badReadback && f.lastPut == path)) {
		w.Body.Bytes()[0] ^= 1
	}
	return w.Result(), nil
}

func checkNativeTest(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func nativeSignedFixture(t testing.TB, files map[string]string) (*vault.Owner, string, *nativeTestRelay) {
	t.Helper()
	token := strings.Repeat("p", 32)
	store, err := relay.Open(t.TempDir(), token)
	checkNativeTest(t, err)
	f := &nativeTestRelay{store: store}
	old := httpClient
	httpClient = &http.Client{Transport: f}
	t.Cleanup(func() {
		httpClient = old
		store.Close()
	})
	o, err := vault.NewOwner("https://fixture.invalid")
	checkNativeTest(t, err)
	checkNativeTest(t, Register(t.Context(), o, token))
	state, source := filepath.Join(t.TempDir(), "owner"), t.TempDir()
	checkNativeTest(t, vault.Create(state, o))
	for name, data := range files {
		p := filepath.Join(source, name)
		checkNativeTest(t, os.MkdirAll(filepath.Dir(p), 0700))
		checkNativeTest(t, os.WriteFile(p, []byte(data), 0600))
	}
	checkNativeTest(t, Publish(t.Context(), o, state, source))
	f.batches, f.singles, f.writes = 0, 0, 0
	return o, state, f
}

func TestNativePurgeBatches(t *testing.T) {
	const active = "10000000-0000-4000-8000-000000000001"
	const folder = "20000000-0000-4000-8000-000000000001"
	const count = 2 * wire.MaxBatchObjects
	files := map[string]string{
		active + ".metadata": `{"type":"DocumentType"}`,
		active + ".content":  `{"fileType":"notebook"}`,
		folder + ".metadata": `{"type":"CollectionType","parent":"trash"}`,
		folder + ".content":  "{}",
	}
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("30000000-0000-4000-8000-%012d", i)
		files[id+".metadata"] = fmt.Sprintf(`{"type":"DocumentType","parent":"%s","visibleName":"Book %d"}`, folder, i)
		files[id+".content"] = "{}"
	}
	o, state, f := nativeSignedFixture(t, files)
	ctx := t.Context()
	prev, err := loadManifest(ctx, &o.Access, o.Checkpoint)
	checkNativeTest(t, err)
	graph, err := NativeFiles(ctx, o)
	checkNativeTest(t, err)
	for name := range graph {
		if !strings.HasPrefix(name, active+".") && !strings.HasPrefix(name, folder+".") {
			delete(graph, name)
		}
	}
	for _, legacy := range []bool{false, true} {
		f.legacy, f.batches, f.singles = legacy, 0, 0
		purged, err := nativePurges(ctx, o, prev, graph)
		checkNativeTest(t, err)
		if len(purged) != count || purged[active] || purged[folder] {
			t.Fatal("incorrect purge membership")
		}
		// Read the retained signed ancestor once, even across batches.
		if legacy && (f.batches != 1 || f.singles != count+1) ||
			!legacy && (f.batches != 2 || f.singles != 1) {
			t.Fatalf("legacy=%v: batches=%d, single reads=%d", legacy, f.batches, f.singles)
		}
	}
	f.legacy, f.badBatch = false, true
	if _, err := nativePurges(ctx, o, prev, graph); err == nil {
		t.Fatal("accepted damaged signed metadata")
	}
	f.badBatch = false
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := nativePurges(cancelled, o, prev, graph); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancelled purge")
	}
	// A similarly named path cannot authorize removal of the active book.
	graph[active+".metadata.old"] = graph[active+".metadata"]
	delete(graph, active+".metadata")
	before := o.Checkpoint.ID()
	err = PublishNative(ctx, o, state, graph, func(string) bool { return true }, func() error {
		t.Fatal("journal staged despite missing active document")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "omits an active") || o.Checkpoint.ID() != before || f.writes != 0 {
		t.Fatal("active document omission was not held")
	}
	graph[active+".metadata"] = graph[active+".metadata.old"]
	delete(graph, active+".metadata.old")
	checkNativeTest(t, PublishNative(ctx, o, state, graph, func(string) bool { return true }, nil))
	kept, err := NativeFiles(ctx, o)
	checkNativeTest(t, err)
	if len(kept) != len(graph) || o.Checkpoint.Parent != before {
		t.Fatal("unexpected signed Trash purge")
	}
	for name, ref := range graph {
		if kept[name].Hash != ref.Hash {
			t.Fatal("Trash purge changed a retained file")
		}
	}
}

func TestNativeRotationIntegrity(t *testing.T) {
	const id = "10000000-0000-4000-8000-000000000001"
	files := map[string]string{
		id + ".metadata": `{"type":"DocumentType","visibleName":"Test"}`,
		id + ".content":  `{"fileType":"notebook"}`,
		id + ".local":    "",
		id + "/one.rm":   strings.Repeat("a", chunkSize),
		id + "/two.rm":   strings.Repeat("b", chunkSize+1),
	}
	o, state, f := nativeSignedFixture(t, files)
	ctx := t.Context()
	graph, err := NativeFiles(ctx, o)
	checkNativeTest(t, err)
	before := o.Checkpoint.ID()
	checkNativeTest(t, o.Rotate())
	checkNativeTest(t, vault.Save(state, o))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, name := range []string{id + ".local", id + ".metadata", id + "/one.rm"} {
		ref := graph[name]
		if _, err := reencryptNative(cancelled, o, ref); !errors.Is(err, context.Canceled) {
			t.Fatal("ignored cancelled rotation")
		}
		ref.Hash = strings.Repeat("0", 64)
		if _, err := reencryptNative(ctx, o, ref); !errors.Is(err, errFileChecksum) {
			t.Fatal("accepted wrong plaintext hash")
		}
	}
	if f.writes != 0 {
		t.Fatal("rekeyed unauthenticated source")
	}
	delete(graph, id+".local") // The old revision retains private files.
	shared := func(name string) bool { return name != id+".local" }
	f.missingHead = true
	if err := PublishNative(ctx, o, state, graph, shared, nil); err == nil || f.writes != 0 {
		t.Fatal("missing head was not held")
	}
	f.missingHead, f.badReadback = false, true
	if _, err := reencryptNative(ctx, o, graph[id+".metadata"]); err == nil || f.writes != 1 || o.Checkpoint.ID() != before {
		t.Fatal("rekey accepted a damaged readback")
	}
	f.badReadback = false
	checkNativeTest(t, PublishNative(ctx, o, state, graph, shared, nil))
	if o.Checkpoint.Parent != before {
		t.Fatal("rotation broke the signed revision chain")
	}
	updated, err := NativeFiles(ctx, o)
	checkNativeTest(t, err)
	if len(updated) != len(files) {
		t.Fatal("rotation changed the set of files")
	}
	destination := filepath.Join(t.TempDir(), "restored")
	_, err = Restore(ctx, &o.Access, destination)
	checkNativeTest(t, err)
	for name, want := range files {
		data, err := os.ReadFile(filepath.Join(destination, name))
		checkNativeTest(t, err)
		if string(data) != want || updated[name].Epoch != o.Epoch {
			t.Fatalf("restored data differs for %s", name)
		}
	}
}
