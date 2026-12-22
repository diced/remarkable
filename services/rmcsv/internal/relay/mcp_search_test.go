package relay

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	"rmcsv/internal/wire"
)

func TestContentSearchCatalogCounts(t *testing.T) {
	// A failed group can retry via the ordinary whole-document cache.
	// Compact page ranges must still fit the shared document. A legacy
	// PDF with no native count and an EPUB's sections use worker counts.
	m := new(mcpService)
	s := &sharedView{chatSnapshot: &chatSnapshot{All: true, Ready: true, Documents: []chatDocument{
		{ID: "book", Kind: "notebook", PageCount: 1, Files: []wire.MCPFile{{Path: "book.content", Size: 2}}},
		{ID: "pdf", Kind: "pdf", Files: []wire.MCPFile{{Path: "pdf.content", Size: 2}, {Path: "pdf.pdf", Size: 1}}},
		{ID: "epub", Kind: "epub", PageCount: 1, Files: []wire.MCPFile{{Path: "epub.epub", Size: 1}}},
	}}}
	defer m.cache.forget(s.vault)
	m.cache.mu.Lock()
	for i := range s.Documents {
		d := &s.Documents[i]
		text := &renderedPages{Count: 2, Text: []string{"one", "two"}}
		m.cache.insert(s.documentKey(d, "sourceText"), cacheValue{text, text.textBytes()})
	}
	m.cache.mu.Unlock()
	// The second combined search reuses cached pageText.
	for _, source := range []string{"document", "all", "all"} {
		b := newSearchBatch(contentSearchInput{Compact: true})
		b.cursor.end = len(s.Documents) * searchStride
		var result contentResults
		if err := m.scanText(t.Context(), s, b, &result, source, func(*chatDocument) bool { return true }, nil); err != nil {
			t.Fatal(err)
		}
		if !result.Partial || len(result.Warnings) == 0 || result.Documents != 2 || len(b.pages) != 4 ||
			b.pages[0].document.ID != "pdf" || b.pages[2].document.ID != "epub" {
			t.Fatalf("%s returned inconsistent pages: %+v, %d pages", source, result, len(b.pages))
		}
	}
}

func TestContentSearchInvalidatedGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &mcpService{store: &Store{dir: t.TempDir()}}
		// Keep the renderer busy so the entire group waits for a slot.
		m.cache.workers = make(chan struct{})
		s := &sharedView{vault: "test", chatSnapshot: &chatSnapshot{All: true, Ready: true}}
		for _, id := range []string{"a", "b", "c"} {
			s.Documents = append(s.Documents, chatDocument{ID: id, Kind: "notebook", PageCount: 1,
				Files: []wire.MCPFile{{Path: id + ".content", Size: 2}}})
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			b := newSearchBatch(contentSearchInput{})
			b.cursor.end = len(s.Documents) * searchStride
			done <- m.scanText(ctx, s, b, new(contentResults), "document", func(*chatDocument) bool { return true }, nil)
		}()
		synctest.Wait()
		if len(m.cache.active) != len(s.Documents) {
			t.Fatal("missing grouped render")
		}
		m.cache.forget(s.vault)
		synctest.Wait()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("continued after the grant was removed")
			}
		default:
			t.Fatal("retried stale documents after group cancellation")
		}
	})
}

func TestContentSearchFilters(t *testing.T) {
	for _, in := range []contentSearchInput{
		{Query: " \t  "}, {Query: strings.Repeat("é", 513)}, {Query: "text", Match: "regex"}, {Query: "test", Source: "title"},
		{Query: strings.Repeat("word ", 17)}, {Query: "ok", Kind: "folder"}, {Query: "ok", Limit: 51},
		{Query: "ok", Cursor: strings.Repeat("0", 65)}, {Query: "ok", Pages: []int{0}}, {Query: "ok", PageRange: "1-2", Pages: []int{1}},
	} {
		if _, err := in.validate(); err == nil {
			t.Errorf("accepted invalid search %+v", in)
		}
	}
	in := contentSearchInput{Query: "text", FolderID: "a", Kind: "pdf", PageRange: "1-2,7"}
	pages, err := in.validate()
	if err != nil || in.Limit != 20 || in.Match != "keyword" || !pages[1] || !pages[2] || !pages[7] || pages[3] || len(pages) != 3 {
		t.Fatalf("invalid default options or page range %v, %v", pages, err)
	}
	view := &sharedView{chatSnapshot: &chatSnapshot{Documents: []chatDocument{
		{ID: "a", Kind: "folder", Title: "Meeting"},
		{ID: "b", Parent: "a", Kind: "folder"},
		{ID: "c", Kind: "folder", Title: "Meeting"},
		{ID: "d", Parent: "b", Kind: "pdf"},
		{ID: "e", Parent: "b", Kind: "notebook"},
		{ID: "f", Parent: "c", Kind: "pdf"},
		{ID: "g", Parent: "missing", Kind: "pdf"},
	}}}
	match, err := in.scope(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range view.Documents {
		if match(&doc) != (doc.ID == "d") {
			t.Errorf("scope mismatch for %s", doc.ID)
		}
	}
	for _, in := range []contentSearchInput{{ID: "b"}, {ID: "missing"}, {FolderID: "d"}} {
		if _, err := in.scope(view); err == nil {
			t.Errorf("invalid scope %+v", in)
		}
	}
}

func TestContentSearchCursor(t *testing.T) {
	view := &sharedView{chatSnapshot: &chatSnapshot{Documents: []chatDocument{{}, {}}}}
	in := contentSearchInput{Query: "a"}
	c, err := in.cursor(view)
	if err != nil {
		t.Fatal(err)
	}
	c.start, c.end, c.kind, c.next = 5, searchStride+10, 2, 12
	in.Cursor = c.String()
	if resumed, err := in.cursor(view); err != nil || resumed != c {
		t.Fatalf("wrong window %+v %v", resumed, err)
	}
	for _, raw := range []string{"bad", c.String() + "a", c.tag + ".0.2.1.3", c.tag + ".-1.5.2.1", c.tag + ".0.3.4.2", c.tag + ".3.2.1.1"} {
		in.Cursor = raw
		if _, err := in.cursor(view); err == nil {
			t.Fatalf("accepted invalid cursor %q", raw)
		}
	}
	in.Cursor, in.Query = c.String(), "changed"
	if _, err := in.cursor(view); err == nil {
		t.Fatal("accepted changed query")
	}
	in.Query, view.grant.SnapshotID = "a", "new"
	if _, err := in.cursor(view); err == nil {
		t.Fatal("accepted changed catalog")
	}
}

func TestContentSearchCursorAfterOCRClear(t *testing.T) {
	for _, source := range []string{"", "all", "handwriting", "document"} {
		view := &sharedView{chatSnapshot: &chatSnapshot{Documents: []chatDocument{{}}}}
		in := contentSearchInput{Query: "assignment", Source: source}
		cursor, err := in.cursor(view)
		if err != nil {
			t.Fatal(err)
		}
		cursor.kind, cursor.next = 1, 2
		in.Cursor = cursor.String()
		view.inkReset = randomID()
		got, err := in.cursor(view)
		if source == "document" {
			if err != nil || got != cursor {
				t.Fatalf("document-only cursor changed on OCR clear: %+v, %v", got, err)
			}
		} else if err == nil {
			t.Fatalf("accepted stale cursor after OCR clear with source %q", source)
		}
	}
}

func TestContentSearchWorker(t *testing.T) {
	root := t.TempDir()
	if _, err := exec.LookPath("rustc"); err == nil {
		dir := filepath.Join(root, "renderer-dist")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(dir, "search")
		if output, err := exec.Command("rustc", "--edition=2024", "../../search/main.rs", "-o", bin).CombinedOutput(); err != nil {
			t.Fatalf("could not build search worker: %v %s", err, output)
		}
	} else {
		root = rendererRoot()
		if _, err := os.Stat(filepath.Join(root, "renderer-dist", "search")); err != nil {
			t.Skip("rustc and the installed search worker are unavailable")
		}
	}
	doc := &chatDocument{ID: "notebook", Title: "Lecture notes"}
	view := &sharedView{chatSnapshot: &chatSnapshot{Documents: []chatDocument{*doc}}}
	rows := []wire.MCPOCRPage{
		{Number: 2, Text: "İstanbul\n  Project   bookcase today."},
		{Number: 7, Text: "drawings", Alternatives: []string{"an extra bookcase"}},
		{Number: 8, Text: "A bookcaze diagram."},
		{Number: 11, Text: "only the project"},
	}
	for _, tc := range []struct {
		query, mode string
		limit       int
		want        []int
		next        int
	}{
		{"project bookcase", "phrase", 20, []int{2}, 0},
		{"project bookcase", "keyword", 20, []int{2, 11, 7}, 0},
		{"today project", "all", 20, []int{2}, 0},
		{"bookcase", "fuzzy", 20, []int{2, 7, 8}, 0},
		{"bookcase", "fuzzy", 2, []int{2, 7}, 8},
		{"missing", "phrase", 20, nil, 0},
	} {
		in := contentSearchInput{Query: tc.query, Match: tc.mode, Limit: tc.limit}
		batch := newSearchBatch(in)
		batch.cursor, _ = in.cursor(view)
		result := contentResults{}
		for _, row := range rows {
			if !batch.add(doc, row.Number, row, &result) {
				t.Fatal("unexpected scan limit")
			}
		}
		if err := batch.run(t.Context(), root, tc.limit, &result); err != nil {
			t.Fatal(err)
		}
		in.Cursor = result.Next
		resume, err := in.cursor(view)
		if err != nil || len(result.Hits) != len(tc.want) || resume.next != tc.next || result.Partial != (tc.next != 0) {
			t.Fatalf("%s %s: %+v", tc.mode, tc.query, result)
		}
		for i, hit := range result.Hits {
			if hit.Page != tc.want[i] || hit.ID != doc.ID || hit.Title != doc.Title {
				t.Fatalf("wrong page identity: %+v", hit)
			}
			want := map[int]string{2: "exact", 7: "alternative", 8: "one_edit", 11: "exact"}[hit.Page]
			score := map[string]int{"exact": 3, "alternative": 2, "one_edit": 1}[want]
			if hit.MatchConfidence != want || hit.MatchScore != score || !utf8.ValidString(hit.Excerpt) {
				t.Fatalf("wrong excerpt: %+v", hit)
			}
		}
	}
	// The first exact hit comes after more weak hits than the output limit.
	// Ties follow source order and no hit repeats when the rank changes.
	in := contentSearchInput{Query: "bookcase", Match: "fuzzy", Limit: 1}
	for i, number := range []int{4, 3, 1, 2} {
		batch := newSearchBatch(in)
		cursor, err := in.cursor(view)
		if err != nil {
			t.Fatal(err)
		}
		batch.cursor = cursor
		result := contentResults{}
		for j, p := range []wire.MCPOCRPage{rows[2], rows[2], rows[1], rows[0]} {
			p.Number = j + 1
			batch.add(doc, p.Number, p, &result)
		}
		if err := batch.run(t.Context(), root, in.Limit, &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Hits) != 1 || result.Hits[0].Page != number || (result.Next != "") != (i < 3) || result.Pages != 4 {
			t.Fatalf("ranked result %d %+v", i, result)
		}
		in.Cursor = result.Next
	}
}

func TestContentSearchBounds(t *testing.T) {
	doc := &chatDocument{Title: strings.Repeat("資料", 80)}
	in := contentSearchInput{Query: "x", Match: "keyword", Limit: 50}
	b := newSearchBatch(in)
	view := &sharedView{chatSnapshot: &chatSnapshot{Documents: []chatDocument{*doc}}}
	b.cursor, _ = in.cursor(view)
	var result contentResults
	b.add(doc, 1, wire.MCPOCRPage{Number: 1, Text: strings.Repeat("x", 1<<20)}, &result)
	if !result.Partial || len(b.pages) != 0 {
		t.Fatal("oversized page not skipped")
	}
	var raw []byte
	for i := 0; i < 50; i++ {
		b.add(doc, i+1, wire.MCPOCRPage{Number: i + 1, Text: "text"}, &result)
		raw = binary.BigEndian.AppendUint32(raw, uint32(i))
		raw = append(raw, 1)
		raw = binary.BigEndian.AppendUint32(raw, 512)
		raw = append(raw, strings.Repeat("x", 512)...)
	}
	if err := b.decode(raw, 50, &result); err != nil {
		t.Fatal(err)
	}
	msg, err := json.Marshal(result)
	in.Cursor = result.Next
	resume, cursorErr := in.cursor(view)
	if err != nil || len(msg) > 18<<10 || cursorErr != nil || resume.next != len(result.Hits)+1 || !utf8.ValidString(result.Hits[0].Title) {
		t.Fatal("missing result budget or invalid continuation")
	}
	for _, bad := range [][]byte{{0}, raw[:12], {0, 0, 0, 99, 1, 0, 0, 0, 1, 65}} {
		if err := b.decode(bad, 50, &contentResults{}); err == nil {
			t.Fatal("accepted invalid worker reply")
		}
	}
}

func TestContentSearchDefaultCursor(t *testing.T) {
	s := &sharedView{chatSnapshot: &chatSnapshot{Documents: []chatDocument{{}}}}
	var token string
	for _, source := range []string{"", "all"} {
		for _, selection := range []string{"", "all", " all "} {
			in := contentSearchInput{Query: "assignment", Source: source, PageRange: selection, Cursor: token}
			if numbers, err := in.validate(); err != nil || numbers != nil {
				t.Fatalf("default search became a page selection (%d, %v)", len(numbers), err)
			}
			cursor, err := in.cursor(s)
			if err != nil {
				t.Fatalf("equivalent filters invalidated the search: %v", err)
			}
			cursor.kind, cursor.next = 1, 3
			token = cursor.String()
		}
	}
}

func TestContentSearchWindowWarning(t *testing.T) {
	in := contentSearchInput{Query: "assignment", Match: "fuzzy", Limit: 1}
	batch := newSearchBatch(in)
	result := contentResults{}
	doc := &chatDocument{ID: "id"}
	batch.pages = make([]searchPage, maxSearchPages)
	if batch.add(doc, searchStride+1, wire.MCPOCRPage{Number: 1, Text: "assignment"}, &result) || batch.cursor.end != searchStride+1 || !result.Partial || len(result.Warnings) == 0 {
		t.Fatal("unexplained search limit")
	}
}

func TestContentSearchCompactRanks(t *testing.T) {
	a, b := &chatDocument{ID: "A"}, &chatDocument{ID: "B"}
	batch := newSearchBatch(contentSearchInput{Query: "sample", Match: "fuzzy", Compact: true})
	var result contentResults
	for _, doc := range []*chatDocument{a, b} {
		for n := 1; n <= 6; n++ {
			batch.add(doc, len(batch.pages)+1, wire.MCPOCRPage{Number: n, Text: "sample"}, &result)
		}
	}
	var raw []byte
	for i, index := range []int{0, 1, 4, 6, 2, 3, 8, 9, 10, 5, 7, 11} {
		kind := byte(1)
		if i >= 4 {
			kind = 2
		}
		if i >= 9 {
			kind = 3
		}
		raw = binary.BigEndian.AppendUint32(raw, uint32(index))
		raw = append(raw, kind, 0, 0, 0, 1, byte('a'+index))
	}
	if err := batch.decode(raw, 20, &result); err != nil {
		t.Fatal(err)
	}
	ranges := []string{"1-2,5", "1", "3-4", "3-5", "6", "2,6"}
	if len(result.Hits) != len(ranges) {
		t.Fatalf("wrong groups %+v", result.Hits)
	}
	for i, h := range result.Hits {
		if h.ID != []string{"A", "B"}[i%2] || h.MatchScore != 3-i/2 || h.PageRange != ranges[i] || h.MatchedPages != []int{3, 1, 2, 3, 1, 2}[i] {
			t.Fatalf("mixed group %+v", h)
		}
	}
}
