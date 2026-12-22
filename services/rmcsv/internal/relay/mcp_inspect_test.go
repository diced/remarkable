package relay

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"rmcsv/internal/wire"
)

func TestMCPIncompleteInspectionCache(t *testing.T) {
	m := new(mcpService)
	s := &sharedView{chatSnapshot: &chatSnapshot{All: true, Ready: true}}
	d := &chatDocument{ID: "book", Kind: "pdf", PageCount: 300}
	full := &renderedPages{Count: 300, Warnings: []string{"Some PDF bookmarks could not be included."}}
	for n := 1; n <= full.Count; n++ {
		full.Details = append(full.Details, sheetDetail{Page: n})
		if n <= 256 {
			full.Outline = append(full.Outline, pageBookmark{Page: n, Title: "Chapter"})
		}
	}
	pages := []int{300}
	last := &renderedPages{Count: 300, Details: []sheetDetail{{Page: 300}}, Outline: []pageBookmark{{Page: 300, Title: "Appendix"}}}
	// A page-specific request has room for bookmarks beyond the global cap.
	// Priming the full cache afterwards must not hide that richer result.
	key := s.documentKey(d, "inspect")
	selection := key
	selection.revision = tokenHash(key.revision + fmt.Sprint(pages))
	m.cache.mu.Lock()
	m.cache.insert(selection, cacheValue{last, 512})
	m.cache.insert(key, cacheValue{full, 65536})
	m.cache.mu.Unlock()
	got, err := m.inspectDocument(t.Context(), s, d, pages)
	if err != nil || len(got.Warnings) != 0 || !slices.Equal(got.Outline, last.Outline) {
		t.Fatalf("lost last bookmark after a full inspection: %v", err)
	}
}

func TestMCPInspectionRanges(t *testing.T) {
	r := &renderedPages{Count: 500, Resume: 19, Details: make([]sheetDetail, 500), Outline: []pageBookmark{{18, "Unit one", 0}, {33, "Unit two", 0}}}
	for i := range r.Details {
		r.Details[i] = sheetDetail{Page: i + 1, Ink: true}
	}
	r.Details[2] = sheetDetail{Page: 3, Typed: true, Heading: "Plan", Tasks: 2, Done: 3}
	r.Details[3] = sheetDetail{Page: 4, Markup: true, Label: "iii"}
	r.Details[4] = sheetDetail{Page: 5, Hidden: true}
	if !r.validInspection(nil) {
		t.Fatal("valid inspection rejected")
	}
	var info documentInfo
	info.summarize(r, documentInfoInput{})
	if info.Checked != "1-500" || info.Ink != "1-2,6-500" || info.Annotated != "1-4,6-500" || info.Typed != "3" || info.Markup != "4" || info.Hidden != "5" || info.Resume != 19 || info.Next != 0 || len(info.Outline) != 2 || !slices.Equal(info.Notes, []pageNote{{Page: 3, Heading: "Plan", Open: 2, Done: 3}}) {
		t.Fatalf("wrong compact synopsis %+v", info)
	}
	if b, _ := json.Marshal(info); len(b) > 1024 {
		t.Fatalf("large summary %d", len(b))
	}
	for i := range r.Details {
		r.Details[i].Label = "x"
	}
	info = documentInfo{}
	info.summarize(r, documentInfoInput{Labels: true})
	var more documentInfo
	more.summarize(r, documentInfoInput{Start: info.Next, Labels: true})
	if info.Next != 33 || info.Checked != "1-32" || more.Checked != "33-64" || more.Next != 65 || len(more.Outline) != 1 || more.Outline[0].Page != 33 {
		t.Fatal("incomplete pagination")
	}
	r.Details[4].Unknown = true
	if _, err := r.markedPages(); err == nil {
		t.Fatal("uncertain page silently omitted")
	}
	if _, err := (&renderedPages{Details: []sheetDetail{{Page: 1}}}).markedPages(); err == nil {
		t.Fatal("empty marks became a full export")
	}
	r.Details = []sheetDetail{{Page: 7, Typed: true}, {Page: 5}, {Page: 3, Ink: true}, {Page: 6, Markup: true}}
	marked, err := r.markedPages()
	if err != nil || pageRanges(marked) != "7,3,6" || !r.validInspection([]int{7, 5, 3, 6}) || r.validInspection([]int{3, 5, 7, 6}) {
		t.Fatal("wrong filtered order")
	}
}

func TestMCPRenderSelection(t *testing.T) {
	files := []wire.MCPFile{}
	for _, name := range []string{"a.content", "a.pdf", "a.pagedata", "a/mine.rm", "a/other.rm", "a/used.template", "a/spare.template", "a/photo.JPG", "a.ocr", "a.epub"} {
		files = append(files, wire.MCPFile{Path: name})
	}
	order := []renderSheet{{"a/mine.rm", "used", -1}, {"a/other.rm", "spare", 4}}
	for _, tc := range []struct {
		action   string
		page     int
		expected []string
		assets   int
	}{
		{"text", 1, []string{"a.content", "a/mine.rm"}, 0},
		{"inspect", 2, []string{"a.content", "a.pdf", "a/other.rm"}, 0},
		{"render", 1, []string{"a.content", "a.pagedata", "a/mine.rm", "a/used.template"}, 1},
		{"pdf", 2, []string{"a.content", "a.pdf", "a.pagedata", "a/other.rm", "a/spare.template"}, 1},
	} {
		in := renderInput{Action: tc.action, Pages: []int{tc.page}}
		bodies, assets, err := renderFiles(&in, files, order)
		var got []string
		for _, f := range bodies {
			got = append(got, f.Path)
		}
		if err != nil || !slices.Equal(got, tc.expected) || len(assets) != tc.assets || len(got)+len(assets)+len(in.Paths) != len(files)-2 {
			t.Fatalf("unexpected %s %d selection %v, assets %v, paths %v, err=%v", tc.action, tc.page, got, assets, in.Paths, err)
		}
	}
	if _, _, err := renderFiles(&renderInput{Pages: []int{3}}, files, order); err == nil {
		t.Fatal("page beyond original order accepted")
	}
}

func TestMCPPageContext(t *testing.T) {
	m := new(mcpService)
	s := &sharedView{chatSnapshot: &chatSnapshot{All: true}}
	d := &chatDocument{PageCount: 87}
	for _, tc := range []struct {
		numbers []int
		radius  int
		expect  string
	}{
		{[]int{1, 2, 4, 87}, 1, "1-5,86-87"},
		{[]int{44}, 3, "41-47"},
		{[]int{84, 2, 4}, 2, "82-86,1-6"},
		{[]int{4}, -1, ""},
		{[]int{88}, 1, ""},
		{[]int{87}, 11, ""},
	} {
		pages, err := m.withContext(t.Context(), s, d, tc.numbers, d.PageCount, tc.radius)
		if (err == nil) != (tc.expect != "") || pageRanges(pages) != tc.expect {
			t.Fatalf("unexpected neighbors %+v: %v, %v", tc, pages, err)
		}
	}
	s.All = false
	if _, err := m.withContext(t.Context(), s, d, []int{4}, d.PageCount, 1); err == nil {
		t.Fatal("selected-image share was expanded")
	}
}
