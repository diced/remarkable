//go:build linux || darwin

package library

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rmcsv/internal/vault"
)

const transferBook = "10000000-0000-4000-8000-000000000008"

func transferFiles(size int) map[string]string {
	return map[string]string{
		transferBook + ".metadata": `{"type":"DocumentType","visibleName":"Test"}`,
		transferBook + ".content":  `{"fileType":"pdf"}`,
		transferBook + ".pdf":      "%PDF-1.7\n" + strings.Repeat("x", size) + "\n%%EOF",
	}
}

func TestCancelNativeFinalRead(t *testing.T) {
	files := transferFiles(2 * chunkSize)
	// Leave the last descriptor outside the small-object batch so the
	// cancellation lands as the final verification read completes.
	files[transferBook+".content"] += strings.Repeat(" ", 64<<10)
	o, state, base := nativeSignedFixture(t, files)
	graph, err := NativeFiles(t.Context(), o)
	checkNativeTest(t, err)
	before := o.Checkpoint.ID()
	last := "/objects/" + graph[transferBook+".content"].Chunks[0]
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	httpClient = &http.Client{Transport: readerTransport(func(r *http.Request) (*http.Response, error) {
		res, err := base.RoundTrip(r)
		if strings.HasSuffix(r.URL.Path, last) {
			cancel()
		}
		return res, err
	})}
	staged := false
	err = PublishNative(ctx, o, state, graph, func(string) bool { return true }, func() error {
		staged = true
		return nil
	})
	if !errors.Is(err, context.Canceled) || staged || o.Checkpoint.ID() != before || base.writes != 0 {
		t.Fatalf("canceled validation staged=%v err=%v", staged, err)
	}

	checkNativeTest(t, o.Rotate())
	for _, ref := range []NativeObject{graph[transferBook+".metadata"], graph[transferBook+".pdf"]} {
		ctx, cancel := context.WithCancel(t.Context())
		want := base.writes + len(ref.Chunks)
		httpClient = &http.Client{Transport: readerTransport(func(r *http.Request) (*http.Response, error) {
			res, err := base.RoundTrip(r)
			base.Lock()
			if r.Method == "GET" && base.writes == want && r.URL.Path == base.lastPut {
				cancel()
			}
			base.Unlock()
			return res, err
		})}
		got, err := reencryptNative(ctx, o, ref)
		cancel()
		if !errors.Is(err, context.Canceled) || got.Hash != "" || len(got.Chunks) != 0 || base.writes != want {
			t.Fatalf("rotation returned a reference after canceled readback: %v", err)
		}
	}
}

func TestNativeRotationInterruptedTransfer(t *testing.T) {
	files := transferFiles(2 * chunkSize)
	o, state, base := nativeSignedFixture(t, files)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	graph, err := NativeFiles(ctx, o)
	checkNativeTest(t, err)
	before := o.Checkpoint.ID()
	checkNativeTest(t, o.Rotate())
	checkNativeTest(t, vault.Save(state, o))
	name := transferBook + ".pdf"
	ref := graph[name]
	second := "/objects/" + ref.Chunks[1]

	// Hold the next source GET open while the first upload fails. Closing
	// the pipe by itself cannot interrupt a download waiting for its body.
	started, stopped := make(chan struct{}), make(chan struct{})
	writeErr := errors.New("upload interrupted")
	httpClient = &http.Client{Transport: readerTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, second):
			close(started)
			<-r.Context().Done()
			close(stopped)
			return nil, r.Context().Err()
		case r.Method == "PUT":
			select {
			case <-started:
				return nil, writeErr
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return base.RoundTrip(r)
	})}
	if _, err := reencryptNative(ctx, o, ref); !errors.Is(err, writeErr) {
		t.Fatalf("lost upload error: %v", err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("source still running after failed upload")
	}

	// Both kinds of truncated response must fail before staging a new
	// native root, including when the first complete chunk was uploaded.
	shared := func(string) bool { return true }
	for n, want := range []error{io.EOF, io.ErrUnexpectedEOF} {
		httpClient = &http.Client{Transport: readerTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method == "GET" && strings.HasSuffix(r.URL.Path, second) {
				return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(vault.CiphertextSize(chunkSize)),
					Body: io.NopCloser(bytes.NewReader(make([]byte, n)))}, nil
			}
			return base.RoundTrip(r)
		})}
		err := PublishNative(ctx, o, state, graph, shared, func() error {
			return errors.New("staged a truncated file")
		})
		if !errors.Is(err, want) || o.Checkpoint.ID() != before {
			t.Fatalf("expected %v and unchanged checkpoint, got %v", want, err)
		}
		checkNativeTest(t, CheckPublishCheckpoint(ctx, o))
	}
	httpClient = &http.Client{Transport: base}
	checkNativeTest(t, PublishNative(ctx, o, state, graph, shared, nil))
	var restored bytes.Buffer
	h, err := OriginalPDF(ctx, &o.Access, transferBook, &restored)
	checkNativeTest(t, err)
	if h.Parent != before || h.ID() != o.Checkpoint.ID() || restored.String() != files[name] {
		t.Fatal("rotation retry changed the signed lineage or PDF bytes")
	}
}

type cancelFinalWrite struct {
	remaining int
	cancel    context.CancelFunc
	err       error
}

func (w *cancelFinalWrite) Write(b []byte) (int, error) {
	w.remaining -= len(b)
	if w.remaining == 0 {
		w.cancel()
		if w.err != nil {
			return 0, w.err
		}
	}
	return len(b), nil
}

func TestCancelFinalDocumentWrite(t *testing.T) {
	o, _, _ := nativeSignedFixture(t, transferFiles(512))
	for name, export := range map[string]func(context.Context, *vault.Access, string, io.Writer) (*vault.Head, error){
		"pdf": OriginalPDF, "archive": WriteDocument,
	} {
		var want bytes.Buffer
		_, err := export(t.Context(), &o.Access, transferBook, &want)
		checkNativeTest(t, err)
		for _, failure := range []error{nil, io.ErrClosedPipe} {
			ctx, cancel := context.WithCancel(t.Context())
			w := &cancelFinalWrite{remaining: want.Len(), cancel: cancel, err: failure}
			h, err := export(ctx, &o.Access, transferBook, w)
			cancel()
			if failure == nil {
				failure = context.Canceled
			}
			if w.remaining != 0 || h != nil || !errors.Is(err, failure) {
				t.Fatalf("%s final write returned head=%v, error=%v", name, h != nil, err)
			}
		}
		if name == "archive" {
			dest := filepath.Join(t.TempDir(), "book.rmdoc")
			h, err := ExportDocument(t.Context(), &o.Access, transferBook, dest)
			checkNativeTest(t, err)
			got, err := os.ReadFile(dest)
			checkNativeTest(t, err)
			if h.ID() != o.Checkpoint.ID() || !bytes.Equal(got, want.Bytes()) {
				t.Fatal("retry saved the wrong document")
			}
		}
	}
}

func TestCancelRestoreBeforeDirectorySync(t *testing.T) {
	o, _, base := nativeSignedFixture(t, transferFiles(512))
	m, err := loadManifest(t.Context(), &o.Access, o.Checkpoint)
	checkNativeTest(t, err)
	pdf, ok := m.find(transferBook + ".pdf")
	if !ok {
		t.Fatal("missing PDF")
	}
	// A single final file has no peer to observe cancellation. Cancel as
	// its last GET returns, before the directory sync and marker removal.
	m.Entries = []entry{*pdf}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	httpClient = &http.Client{Transport: readerTransport(func(r *http.Request) (*http.Response, error) {
		res, err := base.RoundTrip(r)
		cancel()
		return res, err
	})}
	stage := t.TempDir()
	if err := restoreContents(ctx, &o.Access, m, stage); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled restore returned %v", err)
	}
	markers, err := filepath.Glob(filepath.Join(stage, ".rmcsv-restore-incomplete-*"))
	checkNativeTest(t, err)
	if len(markers) != 1 {
		t.Fatal("canceled restore removed the incomplete marker")
	}
}

func TestMovedStage(t *testing.T) {
	o, _, base := nativeSignedFixture(t, transferFiles(512))
	for _, name := range []string{"restored", "book.rmdoc"} {
		parent := t.TempDir()
		dest := filepath.Join(parent, name)
		var replacement string
		httpClient = &http.Client{Transport: readerTransport(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/object-batch/") && replacement == "" {
				entries, err := os.ReadDir(parent)
				checkNativeTest(t, err)
				if len(entries) != 1 {
					t.Fatal("missing stage")
				}
				replacement = filepath.Join(parent, entries[0].Name())
				checkNativeTest(t, os.Rename(replacement, filepath.Join(parent, "moved")))
				if entries[0].IsDir() {
					checkNativeTest(t, os.Mkdir(replacement, 0700))
					replacement = filepath.Join(replacement, "keep")
				}
				checkNativeTest(t, os.WriteFile(replacement, []byte("untouched"), 0600))
			}
			return base.RoundTrip(r)
		})}
		var h *vault.Head
		var err error
		if name == "restored" {
			h, err = Restore(t.Context(), &o.Access, dest)
		} else {
			h, err = ExportDocument(t.Context(), &o.Access, transferBook, dest)
		}
		if err == nil || h != nil {
			t.Fatalf("%s succeeded after its stage moved", name)
		}
		if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s published a replacement: %v", name, err)
		}
		data, err := os.ReadFile(replacement)
		if err != nil || string(data) != "untouched" {
			t.Fatalf("%s changed a replacement: %v", name, err)
		}
	}
}
