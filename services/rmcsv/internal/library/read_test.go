//go:build linux || darwin

package library

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type readerTransport func(*http.Request) (*http.Response, error)

func (f readerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestParallelReader(t *testing.T) {
	const id = "10000000-0000-4000-8000-000000000001"
	const trash = "20000000-0000-4000-8000-000000000001"
	var pdf strings.Builder
	pdf.WriteString("%PDF-1.7\n")
	for i := range readerWindow + 1 {
		pdf.WriteString(strings.Repeat(string(rune('a'+i)), chunkSize))
	}
	pdf.WriteString("\n%%EOF")
	files := map[string]string{
		id + ".metadata":             `{"type":"DocumentType","visibleName":"Lecture"}`,
		id + ".content":              `{"fileType":"pdf"}`,
		id + ".pdf":                  pdf.String(),
		id + ".local":                "private",
		id + ".thumbnails/cover.jpg": "preview",
		id + "/first/picture.png":    "asset",
		trash + ".metadata":          `{"type":"DocumentType","parent":"trash"}`,
		trash + ".content":           `{"fileType":"epub"}`,
		trash + ".epub":              "original",
	}
	for i := range 18 {
		files[fmt.Sprintf("%s/scene%d.rm", id, i)] = strings.Repeat("ink", i)
	}
	o, _, base := nativeSignedFixture(t, files)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	head := o.Checkpoint.ID()
	m, err := loadManifest(ctx, &o.Access, o.Checkpoint)
	checkNativeTest(t, err)
	original, ok := m.find(id + ".pdf")
	if !ok {
		t.Fatal("missing original")
	}
	chunks := make(map[string]int)
	for i, address := range original.Chunks {
		chunks[address] = i
	}
	// Block the first response until every other request in its window
	// arrives. The writer must still deliver exact bytes in manifest order.
	var arrived, active, peak atomic.Int32
	barrier := make(chan struct{})
	httpClient = &http.Client{Transport: readerTransport(func(r *http.Request) (*http.Response, error) {
		if _, ok := chunks[filepath.Base(r.URL.Path)]; !ok {
			return base.RoundTrip(r)
		}
		n := active.Add(1)
		defer active.Add(-1)
		for p := peak.Load(); p < n; p = peak.Load() {
			if peak.CompareAndSwap(p, n) {
				break
			}
		}
		if arrived.Add(1) == readerWindow {
			close(barrier)
		}
		select {
		case <-barrier:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return base.RoundTrip(r)
	})}
	var data bytes.Buffer
	h, err := OriginalPDF(ctx, &o.Access, id, &data)
	checkNativeTest(t, err)
	if data.String() != files[id+".pdf"] || h.ID() != head || peak.Load() != readerWindow || active.Load() != 0 || int(arrived.Load()) != len(original.Chunks) {
		t.Fatal("wrong chunk order, count or concurrency")
	}
	httpClient = &http.Client{Transport: base}
	data.Reset()
	h, err = WriteDocument(ctx, &o.Access, id, &data)
	checkNativeTest(t, err)
	if h.ID() != head {
		t.Fatal("changed signed head")
	}
	z, err := zip.NewReader(bytes.NewReader(data.Bytes()), int64(data.Len()))
	checkNativeTest(t, err)
	seen := map[string]bool{}
	for _, item := range z.File {
		if item.FileInfo().IsDir() {
			continue
		}
		if seen[item.Name] {
			t.Fatal("duplicate archive member")
		}
		seen[item.Name] = true
		src, err := item.Open()
		checkNativeTest(t, err)
		got, err := io.ReadAll(src)
		checkNativeTest(t, err)
		checkNativeTest(t, src.Close())
		if want, ok := files[item.Name]; !ok || string(got) != want {
			t.Fatal("archive bytes changed")
		}
	}
	restored := filepath.Join(t.TempDir(), "restored")
	h, err = Restore(ctx, &o.Access, restored)
	checkNativeTest(t, err)
	if h.ID() != head {
		t.Fatal("restore changed signed head")
	}
	for name, want := range files {
		if seen[name] != packageMember(name, id) {
			t.Fatalf("wrong archive membership for %s", name)
		}
		got, err := os.ReadFile(filepath.Join(restored, name))
		checkNativeTest(t, err)
		if string(got) != want {
			t.Fatalf("wrong restored bytes for %s", name)
		}
	}
	if _, err = Restore(ctx, &o.Access, restored); err == nil {
		t.Fatal("reused destination")
	}

	// A failed fetch in the middle of a parallel group must cancel its
	// peers, wait for them, then discard the entire unpublished directory.
	for _, stop := range []bool{true, false} {
		child, stopReading := context.WithCancel(ctx)
		parent := t.TempDir()
		httpClient = &http.Client{Transport: readerTransport(func(r *http.Request) (*http.Response, error) {
			i, ok := chunks[filepath.Base(r.URL.Path)]
			if !ok {
				return base.RoundTrip(r)
			}
			active.Add(1)
			defer active.Add(-1)
			if i == 1 {
				if stop {
					stopReading()
					return nil, context.Canceled
				}
				// Valid framing but incorrect bytes for this signed address.
				body := []byte("incomplete")
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}, nil
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
		_, err = Restore(child, &o.Access, filepath.Join(parent, "output"))
		stopReading()
		if err == nil || active.Load() != 0 || o.Checkpoint.ID() != head || (stop && !errors.Is(err, context.Canceled)) || (!stop && !strings.Contains(err.Error(), "checksum mismatch")) {
			t.Fatalf("wrong failed restore outcome: %v", err)
		}
		entries, err := os.ReadDir(parent)
		checkNativeTest(t, err)
		if len(entries) != 0 {
			t.Fatal("partial restore or private staging data left behind")
		}
	}
}
