//go:build linux || darwin

package library

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rmcsv/internal/wire"
)

// Each copy replaces the original chunk IDs with the shared ones.
func inkShareSnapshot(m *manifest, doc string) wire.MCPSnapshot {
	var plan []wire.MCPFile
	for _, e := range m.Entries {
		if strings.HasSuffix(e.Path, ".rm") {
			plan = append(plan, wire.MCPFile{Path: e.Path, Hash: e.Hash, Size: e.Size, Chunks: slices.Clone(e.Chunks)})
		}
	}
	return wire.MCPSnapshot{All: true, Ready: true, Documents: []wire.MCPDocument{{ID: doc, Files: plan}}}
}

// Isolate the first-share copy step. The signed source and manifest are
// real. The receiver acknowledges the new encrypted chunks in memory.
func BenchmarkMCPInitialShare(b *testing.B) {
	for _, count := range []int{87, 512} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			const doc = "10000000-0000-4000-8000-000000000001"
			files := map[string]string{
				doc + ".metadata": `{"type":"DocumentType","visibleName":"Lecture"}`,
				doc + ".content":  `{"fileType":"notebook"}`,
			}
			for i := range count {
				files[fmt.Sprintf("%s/%04d.rm", doc, i)] = fmt.Sprintf("v6 sample %04d", i) + strings.Repeat("a", 8192)
			}
			o, _, base := nativeSignedFixture(b, files)
			ctx := b.Context()
			m, err := loadManifest(ctx, &o.Access, o.Checkpoint)
			checkNativeTest(b, err)
			r := wire.MCPRefresh{All: true, Mode: "catalog", Connection: strings.Repeat("c", 64)}
			key, err := mcpKey(o, &r, "")
			checkNativeTest(b, err)
			store := base.store
			base.store = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == "PUT" && strings.Contains(req.URL.Path, "/chatgpt/"+r.Connection+"/") {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				store.ServeHTTP(w, req)
			})
			httpClient = &http.Client{Transport: readerTransport(func(req *http.Request) (*http.Response, error) {
				time.Sleep(10 * time.Millisecond)
				return base.RoundTrip(req)
			})}
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				base.batches, base.singles, base.writes = 0, 0, 0
				s := inkShareSnapshot(m, doc)
				b.StartTimer()
				err = copyMCPFiles(ctx, o, &r, key, &s, make(map[string][]string), nil)
				checkNativeTest(b, err)
				if base.writes != count {
					b.Fatalf("copied %d of %d scenes", base.writes, count)
				}
			}
			b.ReportMetric(float64(base.singles+base.batches), "reads/op")
			b.ReportMetric(float64(base.writes), "writes/op")
		})
	}
}

func TestMCPShareSmallFiles(t *testing.T) {
	const doc = "10000000-0000-4000-8000-000000000001"
	const unique = wire.MaxBatchObjects + 2
	files := map[string]string{doc + ".metadata": `{"type":"DocumentType","visibleName":"Lecture"}`, doc + ".content": `{"fileType":"notebook"}`}
	// Duplicate the first file both within the first batch and across batches.
	for i := range unique + 2 {
		files[fmt.Sprintf("%s/%02d.rm", doc, i)] = fmt.Sprintf("ink %d", max(0, i-1)%unique)
	}
	o, _, base := nativeSignedFixture(t, files)
	ctx := t.Context()
	m, err := loadManifest(ctx, &o.Access, o.Checkpoint)
	checkNativeTest(t, err)
	r := wire.MCPRefresh{All: true, Mode: "catalog", Connection: strings.Repeat("c", 64)}
	key, err := mcpKey(o, &r, "")
	checkNativeTest(t, err)
	chunks := map[string][]byte{}
	store := base.store
	base.store = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "PUT" || !strings.Contains(req.URL.Path, "/chatgpt/"+r.Connection+"/") {
			store.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		id := filepath.Base(req.URL.Path)
		if err != nil || digest(body) != id {
			t.Error("bad upload")
			w.WriteHeader(400)
			return
		}
		chunks[id] = body
		w.WriteHeader(204)
	})
	copyFiles := func(ctx context.Context, prior map[string][]string, missing map[string]bool) error {
		t.Helper()
		base.batches, base.singles, base.writes = 0, 0, 0
		s := inkShareSnapshot(m, doc)
		if err := copyMCPFiles(ctx, o, &r, key, &s, prior, missing); err != nil {
			return err
		}
		for _, f := range s.Documents[0].Files {
			box, aad, err := wire.MCPFileBox(o.Vault, r.Connection, key, f.Hash)
			checkNativeTest(t, err)
			plain, err := box.Open(nil, nil, chunks[f.Chunks[0]], aad)
			checkNativeTest(t, err)
			if string(plain) != files[f.Path] {
				t.Fatalf("wrong copy of %s", f.Path)
			}
		}
		return nil
	}
	r.Expires = 1
	if err := copyFiles(ctx, make(map[string][]string), nil); err != errSharePermission || base.batches+base.singles+base.writes != 0 {
		t.Fatal("expired share started a transfer")
	}
	r.Expires = 0
	prior := make(map[string][]string)
	checkNativeTest(t, copyFiles(ctx, prior, nil))
	if base.batches != 2 || base.singles != 0 || base.writes != unique || len(chunks) != unique {
		t.Fatalf("batches=%d singles=%d writes=%d", base.batches, base.singles, base.writes)
	}
	checkNativeTest(t, copyFiles(ctx, prior, nil))
	if base.batches+base.singles+base.writes != 0 {
		t.Fatal("unchanged files transferred again")
	}
	lost := prior[digest([]byte("ink 0"))][0]
	delete(chunks, lost)
	checkNativeTest(t, copyFiles(ctx, prior, map[string]bool{lost: true}))
	if base.singles != 1 || base.batches != 0 || base.writes != 1 || len(chunks) != unique {
		t.Fatal("repair should replace one copy for all duplicates")
	}
	base.badBatch = true
	if copyFiles(ctx, make(map[string][]string), nil) == nil || base.writes != 0 {
		t.Fatal("corrupt batch reached the shared store")
	}
	base.badBatch, base.legacy = false, true
	checkNativeTest(t, copyFiles(ctx, make(map[string][]string), nil))
	if base.batches != 1 || base.singles != unique || base.writes != unique {
		t.Fatal("legacy fallback must be scoped to the transfer")
	}

	// One failed upload must stop its sibling before the connection key
	// can be cleared. No later group may start.
	base.legacy = false
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var started, done atomic.Int32
	ready := make(chan struct{})
	httpClient = &http.Client{Transport: readerTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != "PUT" {
			return base.RoundTrip(req)
		}
		defer done.Add(1)
		if started.Add(1) == 1 {
			close(ready)
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		<-ready
		return nil, io.ErrClosedPipe
	})}
	if copyFiles(wait, make(map[string][]string), nil) == nil || wait.Err() != nil || done.Load() != 2 {
		t.Fatalf("failed upload left outstanding work: started=%d completed=%d", started.Load(), done.Load())
	}
}
