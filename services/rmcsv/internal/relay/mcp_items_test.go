package relay

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"rmcsv/internal/wire"
)

func TestMCPLibraryFolders(t *testing.T) {
	s := &sharedView{chatSnapshot: &chatSnapshot{Documents: []chatDocument{
		{ID: "a", Kind: "folder", Title: "Physics"},
		{ID: "b", Kind: "folder", Title: "Physics"},
		{ID: "c", Kind: "folder", Title: "Exams", Parent: "a", Folder: "Physics"},
		{ID: "d", Kind: "folder", Title: "Exams", Parent: "b", Folder: "Physics"},
		{ID: "x", Kind: "pdf", Title: "Induction", Parent: "c", Folder: "Physics/Exams", Pinned: true},
		{ID: "y", Kind: "pdf", Title: "Induction", Parent: "d", Folder: "Physics/Exams", Pinned: true},
		{ID: "z", Kind: "notebook", Title: "Notes", Parent: "a", Folder: "Physics"},
		{ID: "orphan", Kind: "pdf", Parent: "missing"},
		{ID: "cycle", Kind: "folder", Parent: "cycle"},
	}}}
	check := func(in searchInput, direct bool, want ...string) {
		t.Helper()
		found, err := s.catalogItems(in, direct)
		if err != nil || found.Total != len(want) || len(found.Items) != len(want) {
			t.Fatalf("%+v direct=%v: %+v, %v", in, direct, found, err)
		}
		for i, item := range found.Items {
			if item.ID != want[i] || item.ParentID != s.item(item.ID).Parent {
				t.Fatalf("wrong item or parent: %+v, expected %v", found.Items, want)
			}
		}
	}
	check(searchInput{}, true, "a", "b")
	check(searchInput{FolderID: "a"}, true, "c", "z")
	check(searchInput{FolderID: "a"}, false, "c", "x", "z")
	check(searchInput{FolderID: "a", Kind: "pdf"}, true)
	check(searchInput{FolderID: "a", FavoritesOnly: true}, false, "x")
	check(searchInput{FolderID: "d", Query: "INDUCTION physics", Match: "terms"}, true, "y")
	check(searchInput{Query: "PHYSICS  Induction", Match: "terms"}, false, "x", "y")
	check(searchInput{Query: "PHYSICS  Induction"}, false)
	check(searchInput{FolderID: "cycle"}, false)
	for _, in := range []searchInput{
		{FolderID: "x"}, {FolderID: "missing"}, {Match: "unknown"},
		{Match: "terms", Query: strings.Repeat("a ", 33)}, {Offset: -1}, {Limit: 51},
	} {
		if _, err := s.catalogItems(in, false); err == nil {
			t.Errorf("accepted invalid input %+v", in)
		}
	}
}

func TestMCPLibraryRanking(t *testing.T) {
	s := &sharedView{chatSnapshot: &chatSnapshot{Documents: []chatDocument{
		{ID: "path", Kind: "pdf", Title: "Physics", Folder: "Lab", Modified: new(int64(500))},
		{ID: "inside", Kind: "pdf", Title: "Collaboration", Modified: new(int64(400))},
		{ID: "word", Kind: "pdf", Title: "Weekly–Lab", Modified: new(int64(300))},
		{ID: "prefix", Kind: "pdf", Title: "Lab 1", Modified: new(int64(200))},
		{ID: "folder", Kind: "folder", Title: "Lab", Modified: new(int64(100))},
		{ID: "exact", Kind: "pdf", Title: "LAB"},
	}}}
	for mode, want := range map[string][]string{
		"":      {"path", "inside", "word", "prefix", "folder", "exact"},
		"terms": {"exact", "folder", "prefix", "word", "inside", "path"},
	} {
		in := searchInput{Query: "lab", Match: mode, Limit: 2}
		for i := 0; i < len(want); i += 2 {
			got, err := s.catalogItems(in, false)
			if err != nil || len(got.Items) != 2 || got.Total != len(want) || got.Next != (i+2)%len(want) ||
				got.Items[0].ID != want[i] || got.Items[1].ID != want[i+1] {
				t.Fatalf("wrong ordering for %+v: %+v, %v", in, got, err)
			}
			in.Offset = got.Next
		}
	}
}

func TestMCPLibraryAvailability(t *testing.T) {
	d := chatDocument{ID: "a", Kind: "notebook", Title: "Tasks"}
	s := &sharedView{chatSnapshot: &chatSnapshot{}}
	if i := s.describeItem(&d); i.Availability != "catalog_only" || i.EditRevision != "" || i.AllPages {
		t.Fatalf("unexpected catalog access %+v", i)
	}
	d.PageCount = 3
	d.Pages = []chatPage{{Number: 2, ID: "private-sheet-id", JPEG: []byte("image")}}
	s.Documents = []chatDocument{d, {ID: "b", Kind: "pdf", Title: "Book"}}
	got, err := s.catalogItems(searchInput{SharedPagesOnly: true}, false)
	if err != nil || got.Total != 1 || got.Items[0].Availability != "selected_images" ||
		!slices.Equal(got.Items[0].SharedPages, []int{2}) || got.Items[0].AllPages {
		t.Fatalf("wrong selected pages %+v, %v", got, err)
	}
	data, err := json.Marshal(got.Items)
	if err != nil || strings.Contains(string(data), "private-sheet-id") || strings.Contains(string(data), "aW1hZ2U=") {
		t.Fatal("catalog returned private page data")
	}
	d.Pages, s.All = nil, true
	if s.describeItem(&d).Availability != "preparing" {
		t.Fatal("promised pages before the tablet shared the document")
	}
	s.Ready = true
	if s.describeItem(&d).Availability != "unavailable" {
		t.Fatal("promised pages without any shared files")
	}
	d.Kind, d.Files = "epub", []wire.MCPFile{{Path: "a.epub", Size: 320}}
	if i := s.describeItem(&d); i.Availability != "epub_text" || i.AllPages || i.PageCount != 0 {
		t.Fatalf("unconverted EPUB offered numbered images %+v", i)
	}
	d.Files = append(d.Files, wire.MCPFile{Path: "a.pdf", Size: 640}, wire.MCPFile{Path: "a.content", Size: 16})
	if i := s.describeItem(&d); i.Availability != "all_pages" || !i.AllPages || i.PageCount != 3 {
		t.Fatalf("converted EPUB did not offer pages %+v", i)
	}
	d.Kind, d.OCRVersion = "pdf", "indexed"
	d.Files = []wire.MCPFile{{Path: "a.pdf", Size: 640}, {Path: "a.content", Size: 16}, {Path: "a.ocr", Size: 120}}
	if !s.describeItem(&d).HandwritingOCR {
		t.Fatal("missing OCR availability")
	}
	s.inkReset = "cleared"
	if s.describeItem(&d).HandwritingOCR {
		t.Fatal("offered cleared OCR")
	}
}

func TestMCPCatalogReadablePages(t *testing.T) {
	for _, tc := range []struct {
		kind      string
		pages     int
		files     []wire.MCPFile
		available string
	}{
		{"pdf", 3, []wire.MCPFile{{Path: "a.pdf", Size: 100}}, "unavailable"},
		{"notebook", 3, []wire.MCPFile{{Path: "a.pagedata", Size: 10}}, "unavailable"},
		{"notebook", 3, []wire.MCPFile{{Path: "a.content"}}, "unavailable"},
		{"notebook", 3, []wire.MCPFile{{Path: "a.content", Size: 16<<20 + 1}}, "unavailable"},
		{"notebook", 0, []wire.MCPFile{{Path: "a.content", Size: 20}}, "unavailable"},
		{"notebook", maxDocumentPages + 1, []wire.MCPFile{{Path: "a.content", Size: 400}}, "unavailable"},
		{"notebook", 3, []wire.MCPFile{{Path: "a.content", Size: 16 << 20}}, "all_pages"},
		{"pdf", 0, []wire.MCPFile{{Path: "a.content", Size: 2}, {Path: "a.pdf", Size: 100}}, "all_pages"},
		{"epub", 3, []wire.MCPFile{{Path: "a.epub", Size: 100}, {Path: "a.pdf", Size: 100}}, "unavailable"},
		{"epub", 0, []wire.MCPFile{{Path: "a.epub", Size: wire.MaxProposalFile + 1}}, "unavailable"},
		{"epub", 0, []wire.MCPFile{{Path: "a.epub", Size: 100}}, "epub_text"},
	} {
		d := chatDocument{Kind: tc.kind, ID: "a", PageCount: tc.pages, Files: tc.files}
		s := &sharedView{chatSnapshot: &chatSnapshot{All: true, Ready: true, Documents: []chatDocument{d}}}
		readable := tc.available != "unavailable"
		results, err := s.catalogItems(searchInput{SharedPagesOnly: true}, false)
		if err != nil || (results.Total == 1) != readable {
			t.Fatalf("shared_pages_only mismatch for %+v: %+v, %v", tc, results, err)
		}
		if item := s.describeItem(&d); item.Availability != tc.available || item.AllPages != (tc.available == "all_pages") {
			t.Fatalf("wrong access hints for %+v: %+v", tc, item)
		}
		if _, err := s.document(d.ID); (err == nil) != readable {
			t.Fatalf("page access mismatch for %+v: %v", tc, err)
		}
	}
}

func TestMCPLibraryEscapedPaths(t *testing.T) {
	long := strings.Repeat("&", 3000)
	s := &sharedView{chatSnapshot: &chatSnapshot{Documents: []chatDocument{
		{ID: "a", Kind: "pdf", Title: "First", Folder: long},
		{ID: "b", Kind: "pdf", Title: "Second", Folder: long},
	}}}
	found, err := s.catalogItems(searchInput{}, false)
	if err != nil || found.Total != 2 || len(found.Items) != 1 || found.Next != 1 {
		t.Fatalf("escaped paths exceeded response budget: %d items, offset %d, %v", len(found.Items), found.Next, err)
	}
}

func TestMCPLibraryEditRevision(t *testing.T) {
	s := &sharedView{chatSnapshot: &chatSnapshot{}, grant: mcpGrant{Mode: "organize"}}
	d := chatDocument{ID: "a", Kind: "pdf", Title: "Plan"}
	revision := s.describeItem(&d).EditRevision
	d.OCRVersion, d.Modified = "index", new(int64(123))
	if len(revision) != 32 || itemRevision(&d) != revision {
		t.Fatal("expected stable revision for unchanged organization")
	}
	for _, change := range []func(*chatDocument){
		func(v *chatDocument) { v.Title = "New" },
		func(v *chatDocument) { v.Pinned = true },
		func(v *chatDocument) { v.Parent = "other" },
		func(v *chatDocument) { v.Folder = "Other" },
		func(v *chatDocument) { v.Kind = "notebook" },
		func(v *chatDocument) { v.ID = "b" },
	} {
		v := d
		change(&v)
		if itemRevision(&v) == revision {
			t.Fatalf("stale edit revision for %+v", v)
		}
	}
}
