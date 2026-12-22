package library

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"rmcsv/internal/relay"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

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
	server := httptest.NewServer(store)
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
}

func TestMCPSheetOrder(t *testing.T) {
	modern := `{"cPages":{"pages":[
		{"id":"same","idx":{"value":"z"}},
		{"id":"first","idx":"a","deleted":{"value":{}}},
		{"id":"same","idx":"a","redir":{"value":3}},
		{"id":"removed","deleted":{"value":{"site":1}}},
		{"id":4,"idx":"b","template":{"value":"Lined"}}
	]}}`
	deleted := map[string]bool{}
	pages, err := mcpSheetOrder([]byte(modern), nil, true, 20, nil, deleted)
	if err != nil || len(pages) != 3 || pages[0].id != "first" || pages[1].id != "same" || pages[1].source != 3 || pages[2].id != "4" || pages[2].template != "Lined" || !pages[2].stable || !deleted["removed"] {
		t.Fatalf("modern pages: %v, %v", pages, err)
	}
	legacy := `{"pages":["last","first"],"redirectionPageMap":[2,-1],"pageCount":"3"}`
	pages, err = mcpSheetOrder([]byte(legacy), nil, true, 50, []string{"Blank", "Grid\r"}, nil)
	if err != nil || len(pages) != 3 || pages[0].source != 2 || pages[1].template != "Grid" || pages[1].source != -1 || pages[2].stable || pages[2].id != "2" {
		t.Fatalf("legacy pages: %v, %v", pages, err)
	}
	pages, err = mcpSheetOrder([]byte(`{}`), map[string]string{"old": "x", "first": "y"}, false, 0, nil, nil)
	if err != nil || len(pages) != 2 || pages[0].id != "first" || !pages[0].stable {
		t.Fatalf("unlisted notebook scene order: %v, %v", pages, err)
	}
	pages, err = mcpSheetOrder([]byte(`{"cPages":{"pages":[]}}`), nil, true, 2, nil, nil)
	if err != nil || len(pages) != 2 || pages[0].stable || pages[1].source != 1 {
		t.Fatalf("PDF synthetic sheets: %v, %v", pages, err)
	}
	for _, invalid := range []string{`{"pageCount":20001}`, `{"pages":["../ink"]}`, `{"cPages":{"pages":[null]}}`, `{"cPages":{"pages":[{"id":"a","idx":42}]}}`} {
		if _, err := mcpSheetOrder([]byte(invalid), nil, false, 0, nil, nil); err == nil {
			t.Errorf("accepted invalid pages: %s", invalid)
		}
	}
}
