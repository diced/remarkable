package library

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"rmcsv/internal/relay"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

func TestMCPTemplateInputs(t *testing.T) {
	const file = "book/templates/Paper.template"
	set, err := newMCPPageSet(&manifest{Entries: []entry{
		{Path: file, Hash: digest([]byte("original"))},
		{Path: "book/templates/Retired.template", Hash: digest([]byte("unrelated"))},
	}}, "book")
	if err != nil {
		t.Fatal(err)
	}
	page := wire.MCPSheet{ID: "one", Stable: true, Source: -1, Template: " Paper:l "}
	key := make([]byte, 32)
	before, files := set.inputs(key, page)
	if len(files) != 1 || files[file].Hash != set.manifest.Entries[0].Hash {
		t.Fatal("selected sheet must include only its custom template")
	}
	set.manifest.Entries[0].Hash = digest([]byte("revised"))
	if after, _ := set.inputs(key, page); before == after {
		t.Fatal("template edit did not invalidate the selected sheet preview")
	}
}

func TestMCPSelectionInputVersions(t *testing.T) {
	// Versions saved by the earlier full manifest walk must survive upgrade.
	// The same template can qualify both by name and by page directory.
	m := manifest{Epoch: 8}
	for _, name := range []string{
		"book.cache/Paper.template", "book.content", "book.epub", "book.local", "book.metadata", "book.pagedata", "book.pdf",
		"book/ink/note.rm", "book/note/Paper.template", "book/note/captures/figure.png", "book/note2/neighbor.png",
		"book/templates/Paper.template", "book/templates/Retired.template", "other/ink/note.rm",
	} {
		hash := digest([]byte(name))
		m.Entries = append(m.Entries, entry{Path: name, Hash: hash, Size: 1, Chunks: []string{hash}})
	}
	set, err := newMCPPageSet(&m, "book")
	if err != nil {
		t.Fatal(err)
	}
	for stable, want := range map[bool]string{
		true:  "23ac0f66b47d32d8745a39fa55cd49eded7cd0c8a91071001286fc54e7c1d8b6",
		false: "0f9fe64f944c88797c1a4bbf258b651a63bb018863e88cc09e6c1f59d3a3456b",
	} {
		page := wire.MCPSheet{ID: "note", Source: 3, Stable: stable, Template: "Paper:l"}
		got, files := set.inputs(make([]byte, 32), page)
		if got != want || len(files) != 8 {
			t.Fatalf("stable %t returned version %s with %d inputs", stable, got, len(files))
		}
		for _, name := range []string{"book.content", "book.pagedata", "book.pdf", "book.epub", "book/ink/note.rm",
			"book/note/Paper.template", "book/note/captures/figure.png", "book/templates/Paper.template"} {
			if files[name].Hash != digest([]byte(name)) || files[name].Epoch != 8 {
				t.Fatalf("wrong selected input for %s", name)
			}
		}
	}
}

func TestMCPRefreshCatalog(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	token := strings.Repeat("a", 32)
	store, err := relay.Open(t.TempDir(), token)
	check(err)
	defer store.Close()
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (strings.Contains(r.URL.Path, "/objects/") || strings.Contains(r.URL.Path, "/object-batch/")) {
			reads.Add(1)
		}
		store.ServeHTTP(w, r)
	}))
	defer server.Close()
	o, err := vault.NewOwner(server.URL)
	check(err)
	check(Register(ctx, o, token))
	state, source := filepath.Join(t.TempDir(), "owner"), t.TempDir()
	check(vault.Create(state, o))
	write := func(file, content string) {
		t.Helper()
		name := filepath.Join(source, file)
		check(os.MkdirAll(filepath.Dir(name), 0700))
		check(os.WriteFile(name, []byte(content), 0600))
	}
	const (
		book   = "10000000-0000-4000-8000-000000000001"
		folder = "20000000-0000-4000-8000-000000000002"
		trash  = "30000000-0000-4000-8000-000000000003"
		hidden = "40000000-0000-4000-8000-000000000004"
		pdf    = "50000000-0000-4000-8000-000000000005"
	)
	write(folder+".metadata", `{"type":"CollectionType","visibleName":"Reading"}`)
	write(book+".metadata", `{"type":"DocumentType","visibleName":"Book"}`)
	write(book+".content", `{"fileType":"notebook","pages":["one","two","gone"]}`)
	write(book+"/one.rm", "first ink")
	write(book+"/two.rm", "second ink")
	write(book+"/gone.rm", "third ink")
	write(book+"/one/figure.jpg", "figure")
	write(book+".local", "private")
	write(book+".thumbnails/one.png", "private preview")
	write(book+".cache/data.png", "private cache")
	write(book+".ocr", "not a reader-authenticated record")
	write(book+"/other.txt", "private note")
	write(trash+".metadata", `{"type":"CollectionType","visibleName":"Trash folder","parent":"trash"}`)
	write(hidden+".metadata", `{"type":"DocumentType","visibleName":"Hidden","parent":"`+trash+`"}`)
	write(hidden+".content", `{"fileType":"notebook","pages":["private"]}`)
	write(hidden+"/private.rm", "never share")
	check(Publish(ctx, o, state, source))
	head := o.Checkpoint
	base := base64.StdEncoding.EncodeToString(head.Signature)
	var original bytes.Buffer
	check(jpeg.Encode(&original, image.NewGray(image.Rect(0, 0, 3, 3)), nil))
	selected := wire.MCPSnapshot{Base: base, Created: 42, Documents: []wire.MCPDocument{
		{ID: book, Title: "Book", Kind: "notebook", PageCount: 3, Pages: []wire.MCPPage{
			{ID: "one", Number: 1, JPEG: original.Bytes()},
			{ID: "two", Number: 2, JPEG: original.Bytes()},
			{ID: "gone", Number: 3, JPEG: original.Bytes()},
		}},
	}}
	all := wire.MCPSnapshot{Base: base, Created: 42, All: true, Documents: []wire.MCPDocument{}}
	neverPreview := func(string, string, map[string]NativeObject) []byte {
		t.Fatal("unexpected page access")
		return nil
	}
	check(refreshMCPCatalog(ctx, o, &all, neverPreview))
	if !all.Ready || !all.All || len(all.Documents) != 2 || len(all.Documents[1].Files) != 0 || all.Documents[0].PageCount != 3 {
		t.Fatal("initial live catalog or document selection is incorrect")
	}
	initial := all.Documents[0].Files
	paths := make([]string, 0, len(initial))
	for _, f := range initial {
		paths = append(paths, f.Path)
		if len(f.Chunks) != 1 || !wire.ValidID(f.Chunks[0]) {
			t.Fatal("expected a signed chunk")
		}
	}
	if !slices.Equal(paths, []string{book + ".content", book + "/gone.rm", book + "/one.rm", book + "/one/figure.jpg", book + "/two.rm"}) {
		t.Fatalf("unexpected native files: %v", paths)
	}
	// An isolated handwriting change needs only the signed manifest. The
	// old derived OCR entry must disappear until the current inventory
	// confirms it, even when a similarly named private file is present.
	version := all.Documents[0].OCRVersion
	all.Documents[0].Files = append(initial, wire.MCPFile{
		Path: book + ".ocr", Hash: digest([]byte("prior")), Size: 5, Chunks: []string{strings.Repeat("a", 64)},
	})
	reads.Store(0)
	check(refreshMCPCatalog(ctx, o, &all, neverPreview))
	if reads.Load() != 1 || !wire.ValidID(version) || all.Documents[0].OCRVersion != version || len(all.Documents[0].Files) != len(initial) {
		t.Fatal("same-head refresh reread descriptors or trusted the previous OCR entry")
	}
	write(book+".metadata", `{"type":"DocumentType","visibleName":"Notes","pinned":true,"lastModified":"1712345678000","parent":"`+folder+`"}`)
	write(book+".content", `{"fileType":"notebook","cPages":{"pages":[
		{"id":"one","idx":{"value":"C"}},{"id":"new","idx":"A"},{"id":"two","idx":"B"},
		{"id":"gone","idx":"D","deleted":{"value":{"a":1}}}]}}`)
	write(book+"/new.rm", "not authorized in selected mode")
	write(book+"/gone/picture.png", "former page asset")
	write(book+"/two.rm", "updated")
	write(pdf+".metadata", `{"type":"DocumentType","visibleName":"Paper"}`)
	write(pdf+".content", `{"fileType":"pdf","pages":[],"pageCount":0}`)
	write(pdf+".pdf", "%PDF-1.4\n%%EOF")
	check(Publish(ctx, o, state, source))
	mismatch := *o
	mismatch.Checkpoint = head
	if refreshMCPCatalog(ctx, &mismatch, &selected, neverPreview) == nil || selected.Created != 42 || selected.Base != base {
		t.Fatal("divergent checkpoint must hold the old share")
	}
	check(refreshMCPCatalog(ctx, o, &all, neverPreview))
	if len(all.Documents) != 3 || all.Documents[2].ID != pdf || all.Documents[2].PageCount != 0 || len(all.Documents[2].Files) != 2 {
		t.Fatal("future PDF was not shared")
	}
	if len(all.Documents[0].Files) != len(initial) || &all.Documents[0].Files[0] == &initial[0] || initial[0].Hash == all.Documents[0].Files[0].Hash {
		t.Fatal("expected an independent refreshed file plan")
	}
	for _, f := range all.Documents[0].Files {
		if strings.HasPrefix(f.Path, book+"/gone") {
			t.Fatal("tombstoned page data remained in transfer plan")
		}
	}
	calls := 0
	preview := func(doc, page string, files map[string]NativeObject) []byte {
		calls++
		if doc != book || page != "two" || files[book+"/two.rm"].Hash != digest([]byte("updated")) || files[book+".content"].Size <= 0 || len(files) != 2 {
			t.Fatal("preview requested without matching approved native files")
		}
		if calls == 1 {
			return nil
		}
		var result bytes.Buffer
		check(jpeg.Encode(&result, image.NewGray(image.Rect(0, 0, 4, 4)), nil))
		return result.Bytes()
	}
	check(refreshMCPCatalog(ctx, o, &selected, preview))
	d := selected.Documents[0]
	if calls != 1 || selected.Base != all.Base || len(selected.Documents) != 3 || d.Title != "Notes" || d.Folder != "Reading" || !d.Pinned || d.Modified == nil || *d.Modified != 1712345678000 || len(d.Files) > 0 {
		t.Fatal("refreshed catalog differs from the signed document")
	}
	if len(d.Pages) != 2 || d.PageCount != 3 || d.Pages[0].ID != "two" || d.Pages[0].Number != 2 || d.Pages[1].ID != "one" || d.Pages[1].Number != 3 {
		t.Fatal("reorder changed the set of authorized pages")
	}
	for _, p := range d.Pages {
		if p.Captured != 42 || p.Preview || !bytes.Equal(p.JPEG, original.Bytes()) || p.Version == "" {
			t.Fatal("original capture was lost")
		}
	}
	check(refreshMCPCatalog(ctx, o, &selected, preview))
	d = selected.Documents[0]
	if calls != 2 || !d.Pages[0].Preview || d.Pages[0].Captured != selected.Created || bytes.Equal(d.Pages[0].JPEG, original.Bytes()) || d.Pages[1].Preview {
		t.Fatal("unavailable preview was not retried")
	}
	check(refreshMCPCatalog(ctx, o, &selected, neverPreview))
	check(os.Remove(filepath.Join(source, book, "two.rm")))
	check(PublishWithRemovals(ctx, o, state, source, []string{book + "/two.rm"}))
	check(refreshMCPCatalog(ctx, o, &selected, neverPreview))
	if pages := selected.Documents[0].Pages; len(pages) != 1 || pages[0].ID != "one" {
		t.Fatal("deleted scene remained shared")
	}
	write(folder+".metadata", `{"type":"CollectionType","visibleName":"Reading","deleted":true}`)
	check(Publish(ctx, o, state, source))
	for _, s := range []*wire.MCPSnapshot{&selected, &all} {
		check(refreshMCPCatalog(ctx, o, s, neverPreview))
		if len(s.Documents) != 1 || s.Documents[0].ID != pdf {
			t.Fatal("a newly trashed folder left shared content behind")
		}
	}
	// A synthetic PDF page number must never turn into authority for a
	// subsequently created native sheet with the same numeric name.
	d = selected.Documents[0]
	d.PageCount = 1
	d.Pages = []wire.MCPPage{{ID: "0", Number: 1, JPEG: original.Bytes()}}
	selected.Documents[0] = d
	check(refreshMCPCatalog(ctx, o, &selected, neverPreview))
	if len(selected.Documents[0].Pages) != 1 {
		t.Fatal("lost unchanged PDF capture")
	}
	write(pdf+".content", `{"fileType":"pdf","pages":["0"],"pageCount":1}`)
	write(pdf+"/0.rm", "different sheet")
	check(Publish(ctx, o, state, source))
	check(refreshMCPCatalog(ctx, o, &selected, neverPreview))
	if len(selected.Documents[0].Pages) != 0 {
		t.Fatal("synthetic page followed a new native ID")
	}
	// A fresh selection of this explicit sheet remains authorized across
	// malformed *inactive* legacy fields, but not a broken live sheet list.
	d = selected.Documents[0]
	d.PageCount = 1
	d.Pages = []wire.MCPPage{{ID: "0", Number: 1, JPEG: original.Bytes()}}
	selected.Documents[0] = d
	check(refreshMCPCatalog(ctx, o, &selected, neverPreview))
	write(pdf+".content", `{"cPages":{"pages":[{"id":"0","redir":0}]},"pages":{}}`)
	check(Publish(ctx, o, state, source))
	check(refreshMCPCatalog(ctx, o, &selected, neverPreview))
	if len(selected.Documents[0].Pages) != 1 {
		t.Fatal("ignored legacy fields invalidated an approved live selection")
	}
	write(pdf+".content", `{"cPages":{"pages":{}},"pages":["0"]}`)
	check(Publish(ctx, o, state, source))
	check(refreshMCPCatalog(ctx, o, &selected, neverPreview))
	if selected.Base != base64.StdEncoding.EncodeToString(o.Checkpoint.Signature) || len(selected.Documents[0].Pages) != 0 {
		t.Fatal("an unverifiable page list kept previous selected images online")
	}

	// The first sync may happen before a corrected desktop index exists.
	// Retain the expected version through sealing and an OCR-only wake.
	write(pdf+".content", `{"fileType":"pdf","cPages":{"pages":[{"id":"gone","deleted":"1"},{"id":"0","redir":0}]}}`)
	check(Publish(ctx, o, state, source))
	check(refreshMCPCatalog(ctx, o, &all, neverPreview))
	doc := all.Documents[0]
	if !doc.CorrectedInkOrder || doc.PageCount != 1 || !wire.ValidID(doc.OCRVersion) {
		t.Fatal("unverified desktop page order")
	}
	key := bytes.Repeat([]byte{99}, 32)
	connection := strings.Repeat("b", 64)
	box, err := all.Seal(o.Vault, connection, key)
	check(err)
	reopened, err := wire.OpenMCPSnapshot(o.Vault, connection, key, box)
	check(err)
	if reopened.Documents[0].CorrectedInkOrder {
		t.Fatal("transient order flag serialized")
	}
	reads.Store(0)
	check(refreshMCPCatalog(ctx, o, reopened, neverPreview))
	if reads.Load() != 1 || !reopened.Documents[0].CorrectedInkOrder || reopened.Documents[0].OCRVersion != doc.OCRVersion {
		t.Fatal("order correction was lost or descriptors were fetched again")
	}
}
