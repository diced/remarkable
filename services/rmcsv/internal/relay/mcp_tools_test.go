//go:build darwin || linux

package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"rmcsv/internal/wire"
)

func structuredCall[T any](t *testing.T, h http.Handler, token, name string, in any) T {
	t.Helper()
	data, ok := benchMCPCall(h, token, name, in)
	var reply struct{ Result struct{ StructuredContent T } }
	if !ok || json.Unmarshal(data, &reply) != nil {
		t.Fatalf("%s failed: %.300s", name, data)
	}
	return reply.Result.StructuredContent
}

func TestMCPSharedDocumentTools(t *testing.T) {
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		t.Skip("set RMCSV_MCP_RENDERER_DIR to the built site with renderer and search")
	}
	m, h, token, id := benchMCPWithOCR(t, 87)
	vault := tokenVault(token)
	// Keep both upload slots occupied to exercise MCP reads independently.
	m.uploads <- struct{}{}
	m.uploads <- struct{}{}
	defer func() { <-m.uploads; <-m.uploads }()
	call := func(name string, args any) measuredToolResult {
		t.Helper()
		data, ok := benchMCPCall(h, token, name, args)
		var reply struct{ Result measuredToolResult }
		if !ok || json.Unmarshal(data, &reply) != nil {
			t.Fatalf("%s failed: %.240s", name, data)
		}
		return reply.Result
	}
	// No physical tablet, browser session, or vault key is present.
	search := func() contentResults {
		t.Helper()
		result := call("search_content", map[string]any{"query": "handwritten assignment", "match": "phrase", "id": id, "page_range": "40-48"})
		var s contentResults
		if err := json.Unmarshal(result.StructuredContent, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	found := search()
	if len(found.Hits) != 7 || found.Hits[0].Page != 41 || found.Hits[6].Page != 47 || found.Hits[0].MatchScore != 3 {
		t.Fatalf("incorrect hits %+v", found)
	}
	// The HTTP resource can be opened without supplying the MCP OAuth token.
	result := call("export_pdf", map[string]any{"id": found.Hits[0].ID, "page_range": "41-47", "file_name": "Assignment.pdf"})
	if len(result.Content) != 2 || result.Content[1].Type != "resource_link" || !strings.Contains(result.Content[0].Text, "7 pages") {
		t.Fatal("missing seven-page download")
	}
	uri := result.Content[1].URI
	var file exportResult
	if err := json.Unmarshal(result.StructuredContent, &file); err != nil || file.DownloadURL != uri ||
		file.Source != "synced_document" || file.Revision == "" || file.Revision != found.Revisions[id] ||
		file.PageCount != 7 || file.FileName != "Assignment.pdf" || file.Bytes != result.Content[1].Size ||
		!strings.Contains(result.Content[0].Text, "[Download PDF]("+uri+")") || !strings.Contains(result.Content[0].Text, "Source pages 41-47.") {
		t.Fatal("structured export disagrees with the source selection or the original link")
	}
	if !strings.HasPrefix(uri, m.resource()+"/exports/") || strings.Contains(uri, vault) || strings.Contains(uri, id) {
		t.Fatal("download URL leaked an identifier")
	}
	get := func(url string, code int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		if w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("download HTTP %d", w.Code)
		}
		if code == 200 && (w.Header().Get("Content-Type") != "application/pdf" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;")) {
			t.Fatal("invalid delivery headers")
		}
		if code == 200 && url == file.DownloadURL && !strings.Contains(w.Header().Get("Content-Disposition"), "filename=Assignment.pdf") {
			t.Fatal("download did not use the requested file name")
		}
		return w.Body.Bytes()
	}
	pdf := get(uri, 200)
	if !bytes.HasPrefix(pdf, []byte("%PDF-")) || len(pdf) != result.Content[1].Size {
		t.Fatal("bad download")
	}
	data, ok := benchMCPCall(h, token, "export_pdf", map[string]any{"id": id, "pages": []int{41, 42, 43, 44, 45, 46, 47}, "delivery": "inline"})
	var inline struct {
		Result struct {
			Content []struct{ Resource struct{ Blob []byte } }
		}
	}
	if !ok || json.Unmarshal(data, &inline) != nil || len(inline.Result.Content) != 2 || !bytes.Equal(pdf, inline.Result.Content[1].Resource.Blob) || bytes.Contains(data, []byte("download_url")) {
		t.Fatal("inline resource mismatch")
	}
	invalid := func(name string, args any) {
		if _, ok := benchMCPCall(h, token, name, args); ok {
			t.Errorf("accepted invalid %s", name)
		}
	}
	invalid("read_pages", map[string]any{"id": id, "page_range": "1-49"})
	invalid("export_pdf", map[string]any{"id": id, "page_range": "87-88"})
	invalid("export_pdf", map[string]any{"id": id, "pages": []int{1, 1}})
	invalid("read_pages", map[string]any{"id": id, "pages": []int{41}, "width": 64})
	text := call("read_pages", map[string]any{"id": id, "page_range": "41-47", "mode": "ocr"})
	if len(text.Content) != 8 || !strings.Contains(text.Content[1].Text, "assignment") {
		t.Fatal("OCR response")
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			width := 320
			if i%2 == 1 {
				width = 640
			}
			data, ok := benchMCPCall(h, token, "read_pages", map[string]any{"id": id, "pages": []int{47, 41, 45, 42}, "width": width, "mode": "both"})
			var reply struct {
				Result struct {
					Content []struct {
						Text string
						Data []byte
					}
				}
			}
			if !ok || json.Unmarshal(data, &reply) != nil || len(reply.Result.Content) != 9 {
				t.Errorf("combined read failed: %.200s", data)
				return
			}
			parts := reply.Result.Content
			if !strings.Contains(parts[0].Text, `export_pdf with the same id, page_range "47,41,45,42" and revision "`+file.Revision+`"`) || bytes.Contains(data, []byte("/mcp/exports/")) {
				t.Error("preview omitted the ordered export selection or issued a download")
			}
			if !strings.Contains(parts[1].Text, "question 7") || !strings.Contains(parts[3].Text, "question 1") {
				t.Error("page order changed")
			}
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(parts[2].Data))
			if err != nil || cfg.Width != width || cfg.Height < cfg.Width {
				t.Errorf("wrong preview size %v, %v", cfg, err)
			}
		})
	}
	wg.Wait()
	m.cache.mu.Lock()
	previews := 0
	for k := range m.cache.items {
		if k.kind == "jpeg" {
			previews++
		}
	}
	m.cache.mu.Unlock()
	if previews != 8 {
		t.Fatalf("expected two resolutions of four pages, got %d", previews)
	}

	// Clearing the index must hide old OCR even before the next publication.
	mu := m.store.stripe(vault)
	mu.Lock()
	ink := m.store.inkFor(vault)
	ink.reset, ink.resetLoaded = randomID(), true
	m.store.changedInkLocked(vault, ink)
	mu.Unlock()
	if s := search(); len(s.Hits) > 0 {
		t.Fatal("OCR still visible after clear")
	}
	status := call("get_sync_status", struct{}{})
	if !bytes.Contains(status.StructuredContent, []byte(`"ocr_pending":true`)) || !bytes.Contains(status.StructuredContent, []byte(`"ocr_documents":0`)) {
		t.Fatal("missing reset progress")
	}
	// Delivery is short-lived and is checked again at download time.
	ticket := strings.TrimSuffix(strings.TrimPrefix(uri, m.resource()+"/exports/"), ".pdf")
	m.exports.mu.Lock()
	link := m.exports.links[tokenHash(ticket)]
	link.expires = time.Now().Add(-time.Second)
	m.exports.links[tokenHash(ticket)] = link
	m.exports.mu.Unlock()
	get(uri, 404)
	fresh := call("export_pdf", map[string]any{"id": id, "page_range": "41-47", "revision": file.Revision})
	uri = fresh.Content[1].URI
	if uri == file.DownloadURL || !bytes.Equal(get(uri, 200), pdf) {
		t.Fatal("renewing the link should deliver identical PDF bytes under a fresh URL")
	}
	mu.Lock()
	err := m.revokeGrant(vault)
	mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	get(uri, 404)
	invalid("read_pages", map[string]any{"id": id, "pages": []int{41}})
}

func TestMCPDocumentRevisionKeys(t *testing.T) {
	s := &sharedView{vault: "test", grant: mcpGrant{Connection: "one"}, chatSnapshot: &chatSnapshot{All: true}}
	d := &chatDocument{ID: "id"}
	d.Files = append(d.Files, wire.MCPFile{Path: "id/page.rm", Hash: tokenHash("scene1")}, wire.MCPFile{Path: "id.ocr", Hash: tokenHash("ink1")})
	first, text := s.documentKey(d, "jpeg"), s.documentKey(d, "text")
	d.Title = "different"
	d.Files[1].Hash = tokenHash("ink2")
	if first != s.documentKey(d, "jpeg") || text == s.documentKey(d, "text") {
		t.Fatal("OCR-only cache invalidation")
	}
	d.Files[0].Hash = tokenHash("scene2")
	if first == s.documentKey(d, "jpeg") {
		t.Fatal("stale page revision")
	}
	d.Files[0].Hash = tokenHash("scene1")
	s.grant.Connection = "new connection"
	if first == s.documentKey(d, "jpeg") {
		t.Fatal("cross-connection cache key")
	}
}

func TestMCPDocumentInspector(t *testing.T) {
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		t.Skip("requires renderer and search")
	}
	// Leave two sheets blank. A stale, unrelated capture and template
	// deliberately have no chunks on disk. Reading the other sheets should
	// still work without requesting either file or the neighboring original.
	m, h, token, id := benchMCPFixture(t, 87, true, func(d *chatDocument, add func(string, []byte)) {
		files := d.Files[:0]
		for _, f := range d.Files {
			if f.Path != d.ID+"/page-42.rm" && f.Path != d.ID+"/page-44.rm" && f.Path != d.ID+".content" {
				files = append(files, f)
			}
		}
		d.Files = files
		var rows []map[string]any
		for i := range d.PageCount {
			rows = append(rows, map[string]any{"id": fmt.Sprintf("page-%d", i)})
		}
		content, err := json.Marshal(map[string]any{"cPages": map[string]any{"pages": rows, "lastOpened": map[string]any{"value": "page-43"}}})
		if err != nil {
			t.Fatal(err)
		}
		add(d.ID+".content", content)
		for _, name := range []string{d.ID + "/other/picture.webp", d.ID + "/other.template", d.ID + ".pdf"} {
			d.Files = append(d.Files, wire.MCPFile{Path: name, Hash: tokenHash(name), Size: 10, Chunks: []string{randomID()}})
		}
	})
	hits := structuredCall[contentResults](t, h, token, "search_content", contentSearchInput{ID: id, Query: "assignment", PageRange: "47,41-46"})
	if hits.Partial || len(hits.Hits) != 7 || hits.Pages != 7 || hits.Hits[0].Page != 41 || len(hits.Revisions[id]) != 32 {
		t.Fatalf("narrow search %+v", hits)
	}
	rev := hits.Revisions[id]
	export := func(in exportInput, expect string) {
		t.Helper()
		data, ok := benchMCPCall(h, token, "export_pdf", in)
		if !ok || !bytes.Contains(data, []byte(expect)) {
			t.Fatalf("wrong pages %.500s", data)
		}
	}
	// Two calls suffice for the OCR hit and its three neighbors on each side.
	export(exportInput{ID: id, Revision: rev, Pages: []int{44}, ContextPages: 3}, "7 pages")
	info := structuredCall[documentInfo](t, h, token, "get_document_info", documentInfoInput{ID: id, Revision: rev})
	if info.Annotated != "1-42,44,46-87" || info.Ink != info.Annotated || info.Revision != rev || info.Resume != 44 || info.Checked != "1-87" {
		t.Fatalf("inspect: %+v", info)
	}
	part := structuredCall[documentInfo](t, h, token, "get_document_info", documentInfoInput{ID: id, PageRange: "47,43-45"})
	if part.Ink != "44,47" || part.Checked != "43-45,47" {
		t.Fatalf("subset: %+v", part)
	}
	export(exportInput{ID: id, Pages: []int{47, 45, 43, 44, 41}, AnnotatedOnly: true}, "Source pages 47,44,41.")
	data, ok := benchMCPCall(h, token, "read_pages", pageInput{ID: id, Pages: []int{44, 43}, Mode: "ocr", Revision: rev, ContextPages: 1})
	if !ok || !bytes.Contains(data, []byte("question 2")) || bytes.Contains(data, []byte("question 1")) || bytes.Count(data, []byte("Page ")) != 4 {
		t.Fatalf("read context: %.500s", data)
	}
	for _, name := range []string{"read_pages", "export_pdf", "get_document_info"} {
		if _, ok := benchMCPCall(h, token, name, map[string]any{"id": id, "revision": rev + "0", "page_range": "2"}); ok {
			t.Fatal("stale revision accepted", name)
		}
	}
	for _, in := range []exportInput{
		{ID: id, AnnotatedOnly: true, Pages: []int{43, 45}},
		{ID: id, AnnotatedOnly: true, ContextPages: 2, Pages: []int{43}},
	} {
		if _, ok := benchMCPCall(h, token, "export_pdf", in); ok {
			t.Fatal("invalid annotation selection accepted")
		}
	}
	m.cache.mu.Lock()
	defer m.cache.mu.Unlock()
	// The complete inspection served both smaller selections. The search
	// and subsequent OCR request shared one set of seven source-text rows.
	inspections, text := 0, 0
	for k := range m.cache.items {
		switch k.kind {
		case "inspect":
			inspections++
		case "sourceText":
			if k.page < 41 || k.page > 47 {
				t.Fatal("extracted unrelated pages")
			}
			text++
		}
	}
	if inspections != 1 || text != 7 {
		t.Fatalf("unexpected cold work: inspections %d, text %d", inspections, text)
	}
}

func TestMCPSearchSources(t *testing.T) {
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		t.Skip("requires renderer and search")
	}
	m, h, token, id := benchMCPWithOCR(t, 87)
	in := contentSearchInput{Source: "handwriting", Query: "assignment", Limit: 2}
	var pages []int
	for {
		result := structuredCall[contentResults](t, h, token, "search_content", in)
		if result.Documents != 2 || result.Pages != 174 || len(result.Warnings) > 0 || result.Revisions[id] == "" || len(result.Hits) == 0 {
			t.Fatalf("incomplete OCR coverage: %+v", result)
		}
		for _, hit := range result.Hits {
			if hit.ID != id {
				t.Fatal("wrong source document")
			}
			pages = append(pages, hit.Page)
		}
		if result.Next == "" {
			break
		}
		in.Cursor = result.Next
		if len(pages) > 7 {
			t.Fatal("cursor failed to advance")
		}
	}
	if pageRanges(pages) != "41-47" {
		t.Fatalf("unexpected pages %v", pages)
	}
	m.cache.mu.Lock()
	usedRenderer := m.cache.workers != nil
	m.cache.mu.Unlock()
	if usedRenderer {
		t.Fatal("OCR-only search opened an original")
	}
	in.Source = "document"
	if _, ok := benchMCPCall(h, token, "search_content", in); ok {
		t.Fatal("cursor reused across source filters")
	}
	in.Cursor = ""
	result := structuredCall[contentResults](t, h, token, "search_content", in)
	if result.Partial || len(result.Hits) != 0 || result.Pages != 174 {
		t.Fatalf("document search included OCR: %+v", result)
	}
	in.Source = "all"
	in.Query = "Lecture"
	in.Limit = 10
	in.Pages = []int{5, 1}
	result = structuredCall[contentResults](t, h, token, "search_content", in)
	if result.Partial || len(result.Hits) != 4 || result.Hits[0].Page != 1 || result.Hits[1].Page != 5 || result.Hits[2].Page != 1 || result.Hits[0].ID != id || result.Hits[2].ID == id {
		t.Fatalf("parallel merge lost stable document order: %+v", result)
	}
	vault := tokenVault(token)
	mu := m.store.stripe(vault)
	mu.Lock()
	ink := m.store.inkFor(vault)
	ink.reset, ink.resetLoaded = randomID(), true
	m.store.changedInkLocked(vault, ink)
	mu.Unlock()
	in.Source = "handwriting"
	result = structuredCall[contentResults](t, h, token, "search_content", in)
	if !result.Partial || len(result.Hits) > 0 || result.Pages != 0 || result.Documents != 0 || len(result.Warnings) == 0 {
		t.Fatalf("stale OCR remained available: %+v", result)
	}
}

func TestMCPTextSelectionIgnoresUnrelatedPaper(t *testing.T) {
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		t.Skip("requires renderer")
	}
	_, h, token, id := benchMCPFixture(t, 3, false, func(d *chatDocument, _ func(string, []byte)) {
		// An oversized paper catalog and a missing scene for page 1 must
		// not disable a narrow text read or inspection of page 3.
		d.Files = append(d.Files, wire.MCPFile{Path: d.ID + ".pagedata", Size: 2<<20 + 1, Hash: randomID(), Chunks: []string{randomID(), randomID(), randomID()}})
		d.Files[0].Chunks[0] = randomID()
	})
	for _, tool := range []string{"read_pages", "get_document_info"} {
		in := map[string]any{"id": id, "page_range": "3"}
		if tool == "read_pages" {
			in["mode"] = "ocr"
		}
		if b, ok := benchMCPCall(h, token, tool, in); !ok {
			t.Fatalf("unrelated scene blocked %s: %.250s", tool, b)
		}
	}
	if _, ok := benchMCPCall(h, token, "read_pages", pageInput{ID: id, Pages: []int{1}, Mode: "ocr"}); ok {
		t.Fatal("missing selected scene accepted")
	}
}

func TestMCPPartialTextCache(t *testing.T) {
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		t.Skip("requires renderer")
	}
	_, h, token, id := benchMCPFixture(t, 4, false, func(d *chatDocument, add func(string, []byte)) {
		d.Files = slices.DeleteFunc(d.Files, func(f wire.MCPFile) bool { return f.Path == d.ID+"/page-1.rm" })
		add(d.ID+"/page-1.rm", []byte("broken page"))
	})
	check := func(pages string, warn, success bool) {
		t.Helper()
		b, ok := benchMCPCall(h, token, "read_pages", pageInput{ID: id, Mode: "ocr", PageRange: pages})
		if ok != success || bytes.Contains(b, []byte("unreadable notebook")) != warn {
			t.Fatalf("read %q: %.400s", pages, b)
		}
	}
	check("all", true, true)
	check("1-3", true, true)
	check("1", false, true)
	check("2", false, false)
}

func TestMCPSearchSparseHandwriting(t *testing.T) {
	_, h, token, id := benchMCPFixture(t, 5, true, func(d *chatDocument, add func(string, []byte)) {
		d.Files = slices.DeleteFunc(d.Files, func(f wire.MCPFile) bool { return f.Path == d.ID+".ocr" })
		add(d.ID+".ocr", []byte(`[{"number":3,"text":"margin note"}]`))
	})
	query := contentSearchInput{ID: id, Source: "handwriting", Query: "margin", Pages: []int{1, 5}}
	result := structuredCall[contentResults](t, h, token, "search_content", query)
	if result.Documents != 0 || result.Pages != 0 || !result.Partial || len(result.Warnings) == 0 || len(result.Hits) > 0 {
		t.Fatalf("reported coverage for missing recognition rows: %+v", result)
	}
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		return
	}
	for _, pages := range [][]int{{1, 3, 5}, {3}} {
		query.Pages = pages
		result = structuredCall[contentResults](t, h, token, "search_content", query)
		if result.Documents != 1 || result.Pages != 1 || result.Partial != (len(pages) > 1) || len(result.Hits) != 1 || result.Hits[0].Page != 3 {
			t.Fatalf("wrong recognition coverage for %v: %+v", pages, result)
		}
	}
}

func TestMCPReadHandwritingSource(t *testing.T) {
	m, h, token, id := benchMCPFixture(t, 5, true, func(d *chatDocument, add func(string, []byte)) {
		d.Files = slices.DeleteFunc(d.Files, func(f wire.MCPFile) bool { return f.Path == d.ID+".ocr" })
		encoded, err := json.Marshal([]wire.MCPOCRPage{{Number: 3, Text: "margin note"}})
		if err != nil {
			t.Fatal(err)
		}
		add(d.ID+".ocr", encoded)
	})
	in := pageInput{ID: id, Mode: "ocr", Source: "handwriting", Pages: []int{5, 3, 1}}
	data, ok := benchMCPCall(h, token, "read_pages", in)
	var reply struct{ Result measuredToolResult }
	if !ok || json.Unmarshal(data, &reply) != nil || len(reply.Result.Content) != 4 {
		t.Fatalf("sparse handwriting read: %.300s", data)
	}
	for i, expected := range []string{"Page 5\n[no indexed text]", "Page 3\nmargin note", "Page 1\n[no indexed text]"} {
		if reply.Result.Content[i+1].Text != expected {
			t.Fatalf("sparse row %d: %q", i, reply.Result.Content[i+1].Text)
		}
	}
	if !strings.Contains(reply.Result.Content[0].Text, "5 pages") {
		t.Fatal("truncated sparse document")
	}
	m.cache.mu.Lock()
	started := m.cache.workers != nil
	m.cache.mu.Unlock()
	if started {
		t.Fatal("handwriting-only read opened a source")
	}
	for _, bad := range []pageInput{
		{ID: id, Mode: "image", Source: "handwriting", Pages: []int{3}},
		{ID: id, Mode: "ocr", Source: "unknown"},
	} {
		if _, ok := benchMCPCall(h, token, "read_pages", bad); ok {
			t.Fatal("invalid source accepted")
		}
	}
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		return
	}
	in.Source = "document"
	data, ok = benchMCPCall(h, token, "read_pages", in)
	if !ok || bytes.Contains(data, []byte("margin note")) {
		t.Fatal("printed text included handwriting")
	}
	in.Mode, in.Source, in.Width = "both", "all", 256
	data, ok = benchMCPCall(h, token, "read_pages", in)
	if !ok || json.Unmarshal(data, &reply) != nil || len(reply.Result.Content) != 7 ||
		reply.Result.Content[3].Text != "Page 3\nmargin note" || reply.Result.Content[4].Type != "image" {
		t.Fatalf("combined read lost selection or order: %.300s", data)
	}
	vault := tokenVault(token)
	mu := m.store.stripe(vault)
	mu.Lock()
	ink := m.store.inkFor(vault)
	ink.reset, ink.resetLoaded = randomID(), true
	m.store.changedInkLocked(vault, ink)
	mu.Unlock()
	in.Mode, in.Source = "ocr", "handwriting"
	if data, ok = benchMCPCall(h, token, "read_pages", in); ok || bytes.Contains(data, []byte("margin note")) {
		t.Fatal("cleared handwriting is still readable")
	}
}

func TestMCPPaginatedOCR(t *testing.T) {
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		t.Skip("requires renderer")
	}
	first := strings.Repeat("🌍東京 checklist ☑ ", 5200)
	second := "second page"
	_, h, token, id := benchMCPFixture(t, 2, true, func(d *chatDocument, add func(string, []byte)) {
		d.Files = slices.DeleteFunc(d.Files, func(f wire.MCPFile) bool { return f.Path == d.ID+".ocr" })
		raw, err := json.Marshal([]wire.MCPOCRPage{{Number: 1, Text: second}, {Number: 2, Text: first}})
		if err != nil {
			t.Fatal(err)
		}
		add(d.ID+".ocr", raw)
	})
	type continuation struct {
		Next string `json:"next_cursor"`
		Page int    `json:"next_page"`
	}
	in := pageInput{ID: id, Mode: "ocr", Pages: []int{2, 1}, TextBytes: 4096}
	var got strings.Builder
	var last string
	for part := 0; ; part++ {
		data, ok := benchMCPCall(h, token, "read_pages", in)
		var reply struct{ Result measuredToolResult }
		if !ok || json.Unmarshal(data, &reply) != nil || part > 64 {
			t.Fatalf("nonterminating OCR page: %.250s", data)
		}
		result := reply.Result
		var next continuation
		if len(result.StructuredContent) > 0 {
			if err := json.Unmarshal(result.StructuredContent, &next); err != nil {
				t.Fatal(err)
			}
		}
		if part == 0 {
			last = next.Next
		}
		total := 0
		for _, block := range result.Content[1:] {
			if !strings.HasPrefix(block.Text, "Page ") {
				continue
			}
			label, body, ok := strings.Cut(block.Text, "\n")
			if !ok || strings.Contains(body, "\ufffd") {
				t.Fatal("split a Unicode code point")
			}
			if label == "Page 1" && body != second {
				t.Fatal("mixed pages")
			}
			total += len(block.Text)
			got.WriteString(body)
		}
		if total == 0 || total > in.TextBytes {
			t.Fatalf("reply size %d", total)
		}
		if next.Next == "" {
			break
		}
		if in.Cursor == next.Next || next.Page == 0 {
			t.Fatal("no cursor progress")
		}
		in.Cursor = next.Next
	}
	if last == "" || got.String() != first+second {
		t.Fatal("cursor lost or repeated characters")
	}
	for _, bad := range []pageInput{
		{ID: id, Mode: "ocr", Pages: []int{1, 2}, Cursor: last},
		{ID: id, Mode: "ocr", Pages: []int{2, 1}, Cursor: last + "x"},
		{ID: id, Mode: "ocr", Source: "document", Pages: []int{2, 1}, Cursor: last},
		{ID: id, Mode: "both", Pages: []int{1}, Cursor: last},
		{ID: id, Mode: "ocr", TextBytes: 1},
		{ID: id, Mode: "ocr", TextBytes: maxReadText + 1},
	} {
		if _, ok := benchMCPCall(h, token, "read_pages", bad); ok {
			t.Fatal("accepted invalid continuation")
		}
	}
}

func TestMCPCatalogDigests(t *testing.T) {
	id := "book"
	view := func(snapshot, ink, scene string, all bool) *sharedView {
		d := chatDocument{ID: id}
		if all {
			d.Files = []wire.MCPFile{
				{Path: "book.content", Hash: tokenHash("content")},
				{Path: "book.ocr", Hash: tokenHash(ink)},
				{Path: "book/page.rm", Hash: tokenHash(scene)},
			}
		}
		c := indexCatalog(&chatSnapshot{Documents: []chatDocument{d}, All: all, Ready: all})
		return &sharedView{chatSnapshot: c.snapshot, byID: c.byID, grant: mcpGrant{Connection: "connection", SnapshotID: snapshot}, vault: "vault"}
	}
	before := view("a", "ink", "one", true)
	visual := tokenHash("book\x00book.content" + tokenHash("content") + "\x00book/page.rm" + tokenHash("one"))
	text := tokenHash("book\x00book.content" + tokenHash("content") + "\x00book.ocr" + tokenHash("ink") + "\x00book/page.rm" + tokenHash("one"))
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if before.item("missing") != nil || before.documentKey(before.item(id), "jpeg").revision != visual || before.documentKey(before.item(id), "text").revision != text {
				t.Error("file identity or order changed")
			}
		})
	}
	wg.Wait()
	ocr := view("b", "new", "one", true)
	edited := view("c", "new", "two", true)
	if ocr.documentKey(ocr.item(id), "pdf").revision != visual || ocr.documentKey(ocr.item(id), "text").revision == text || edited.documentKey(edited.item(id), "jpeg").revision == visual {
		t.Fatal("wrong revision after refresh")
	}
	a, b := view("d", "", "", false), view("e", "", "", false)
	if a.pageRevision(a.item(id)) == b.pageRevision(b.item(id)) {
		t.Fatal("different image selections shared a revision")
	}
}

func TestMCPCompactRows(t *testing.T) {
	// A document-wide source cache can serve a narrow selection without
	// a new worker. Only requested rows need to be copied and merged.
	const n = 5000
	m := new(mcpService)
	d := &chatDocument{ID: "book", Kind: "notebook", PageCount: n, Files: []wire.MCPFile{{Path: "book.ocr", Hash: tokenHash("ocr")}}}
	s := &sharedView{chatSnapshot: &chatSnapshot{Ready: true, All: true}, vault: "test", grant: mcpGrant{Connection: "connection", AutoProjection: wire.MCPProjectionVersion}}
	full := &renderedPages{Count: n, Text: make([]string, n)}
	full.Text[1] = "printed"
	full.Text[n-1] = "last"
	ocr := []wire.MCPOCRPage{{Number: 2, Text: "writing", Alternatives: []string{"writing?"}}, {Number: n - 1, Text: "near end"}}
	m.cache.mu.Lock()
	m.cache.insert(s.documentKey(d, "sourceText"), cacheValue{full, 200000})
	m.cache.insert(cacheKey{vault: s.vault, connection: s.grant.Connection, kind: "ocr", revision: d.Files[0].Hash}, cacheValue{ocr, 1024})
	m.cache.mu.Unlock()
	input := []int{n, 2, n - 1}
	got, err := m.contentPages(t.Context(), s, d, input, true)
	if err != nil || got.count != n || len(got.pages) != 3 || !slices.Equal(input, []int{n, 2, n - 1}) {
		t.Fatalf("narrow read: %d rows, count %d, selection %v, error %v", len(got.pages), got.count, input, err)
	}
	if got.label(2) != "printed\n\nwriting" || got.label(n-1) != "near end" || got.label(n) != "last" || got.pages[0].Number != 2 || !slices.Equal(got.pages[0].Alternatives, []string{"writing?"}) {
		t.Fatalf("lost page numbers or readings: %+v", got.pages)
	}
	ink, err := m.readText(t.Context(), s, d, input, "handwriting")
	if err != nil || ink.count != n || len(ink.pages) != 2 || ink.label(n) != "[no indexed text]" || ink.label(2) != "writing" {
		t.Fatal("sparse handwriting changed")
	}
	unfiltered, err := m.contentPages(t.Context(), s, d, nil, true)
	if err != nil || len(unfiltered.pages) != n || unfiltered.label(2) != got.label(2) || unfiltered.label(n) != got.label(n) {
		t.Fatal("incomplete rows entered whole document cache")
	}
}

func TestMCPReadDisconnect(t *testing.T) {
	// Reserve the only worker until cleanup. The legacy stateless HTTP
	// requests must exit on disconnect without waiting for the renderer.
	t.Setenv("RMCSV_MCP_RENDERER_DIR", "disabled")
	for _, name := range []string{"search_content", "read_pages", "export_pdf"} {
		t.Run(name, func(t *testing.T) {
			m, h, token, id := benchMCPBooks(t, 3, 1, false)
			args := map[string]any{
				"search_content": contentSearchInput{Query: "book", Source: "document"},
				"read_pages":     pageInput{ID: id, Mode: "ocr", Source: "document"},
				"export_pdf":     exportInput{ID: id},
			}
			synctest.Test(t, func(t *testing.T) {
				m.cache.workers = make(chan struct{}, 1)
				m.cache.workers <- struct{}{}
				defer func() { <-m.cache.workers; synctest.Wait() }()
				done := make(chan int, 2)
				start := func(client int) context.CancelFunc {
					ctx, cancel := context.WithCancel(t.Context())
					handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						h.ServeHTTP(w, r.WithContext(ctx))
					})
					go func() {
						benchMCPCall(handler, token, name, args[name])
						done <- client
					}()
					synctest.Wait()
					return cancel
				}
				first, second := start(1), start(2)
				defer first()
				defer second()
				live := len(m.cache.active)
				if live == 0 || len(done) != 0 {
					t.Fatal("two readers did not start")
				}
				first()
				synctest.Wait()
				if len(m.cache.active) != live || len(done) != 1 || <-done != 1 {
					t.Fatal("expected only the second reader to continue")
				}
				second()
				synctest.Wait()
				if len(m.cache.active) != 0 || len(done) != 1 || <-done != 2 {
					t.Fatal("work remained after both clients disconnected")
				}
			})
		})
	}
}

func TestMCPGroupedNotebookSearch(t *testing.T) {
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		t.Skip("set RMCSV_MCP_RENDERER_DIR to the built site with renderer and search")
	}
	for _, damaged := range []bool{false, true} {
		t.Run(fmt.Sprintf("damaged=%t", damaged), func(t *testing.T) {
			m, h, token, _ := benchMCPBooks(t, 6, 2, false, func(d *chatDocument, add func(string, []byte)) {
				if d.Title == "Notebook 4" && damaged {
					d.Files = nil
					add(d.ID+".content", []byte("invalid descriptor"))
				}
			})
			// A partial group must not poison the source-text cache of a
			// healthy neighbor. Full reads retry separately if a book fails.
			query := contentSearchInput{Query: "no typed text here", Source: "document"}
			out := structuredCall[contentResults](t, h, token, "search_content", query)
			want := 6
			if damaged {
				want--
			}
			if out.Partial != damaged || out.Pages != want*2 || out.Documents != want || len(out.Hits) != 0 {
				t.Fatalf("unexpected search coverage: %+v", out)
			}
			m.cache.mu.Lock()
			defer m.cache.mu.Unlock()
			cached := 0
			for key := range m.cache.items {
				if key.kind == "sourceText" {
					cached++
				}
			}
			if cached != want {
				t.Errorf("retained %d whole notebooks, want %d", cached, want)
			}
		})
	}
}

func TestMCPCompactSearchAndExport(t *testing.T) {
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		t.Skip("set RMCSV_MCP_RENDERER_DIR to the built site with renderer and search")
	}
	_, h, token, id := benchMCPWithOCR(t, 87)
	query := contentSearchInput{Source: "handwriting", Query: "Handwritten assignment", Match: "phrase", Compact: true}
	data, ok := benchMCPCall(h, token, "search_content", query)
	var response struct {
		Result struct{ StructuredContent contentResults }
	}
	if !ok || json.Unmarshal(data, &response) != nil {
		t.Fatalf("compact search: %.256s", data)
	}
	r := response.Result.StructuredContent
	if r.Partial || len(r.Hits) != 1 || len(r.Revisions[id]) != 32 {
		t.Fatalf("wrong coverage: %+v", r)
	}
	hit := r.Hits[0]
	if hit.ID != id || hit.Page != 41 || hit.PageRange != "41-47" || hit.MatchedPages != 7 || hit.MatchScore != 3 || !strings.Contains(hit.Excerpt, "question 1") {
		t.Fatalf("unusable page range: %+v", hit)
	}
	result, ok := benchMCPCall(h, token, "export_pdf", exportInput{ID: hit.ID, Revision: r.Revisions[hit.ID], PageRange: hit.PageRange})
	if !ok || !bytes.Contains(result, []byte("PDF · 7 pages")) {
		t.Fatalf("export: %.256s", result)
	}
	query.Compact = false
	full, ok := benchMCPCall(h, token, "search_content", query)
	if !ok || bytes.Contains(full, []byte("matched_pages")) || len(data)*2 >= len(full) {
		t.Fatalf("ordinary %d vs compact %d", len(full), len(data))
	}
	t.Logf("search=%d bytes, compact=%d bytes, export=%d bytes", len(full), len(data), len(result))
	// The limit and cursor still count pages, even in a long group.
	query.Compact = true
	query.Limit = 4
	query.PageRange = "40-42,44-47"
	first := structuredCall[contentResults](t, h, token, "search_content", query)
	if !first.Partial || first.Next == "" || len(first.Hits) != 1 || first.Hits[0].PageRange != "41-42,44-45" {
		t.Fatalf("first: %+v", first)
	}
	query.Cursor = first.Next
	query.Compact = false
	second := structuredCall[contentResults](t, h, token, "search_content", query)
	if second.Partial || second.Next != "" || len(second.Hits) != 2 || second.Hits[0].Page != 46 || second.Hits[1].Page != 47 {
		t.Fatalf("second: %+v", second)
	}
}

func TestMCPWholeExportSelection(t *testing.T) {
	if os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
		t.Skip("set RMCSV_MCP_RENDERER_DIR to the built site")
	}
	for _, count := range []int{3, 2} {
		m, h, token, id := benchMCPBooks(t, 1, 3, false, func(d *chatDocument, _ func(string, []byte)) {
			d.PageCount = count // The actual book always has three pages.
		})
		export := func(span, label string, pins int) {
			t.Helper()
			reply, ok := benchMCPCall(h, token, "export_pdf", exportInput{ID: id, PageRange: span})
			if !ok || !bytes.Contains(reply, []byte(label)) {
				t.Fatalf("catalog %d, selection %q: %.250s", count, span, reply)
			}
			m.exports.mu.Lock()
			defer m.exports.mu.Unlock()
			if len(m.exports.pins) != pins {
				t.Fatalf("catalog %d, selection %q held %d PDFs, want %d", count, span, len(m.exports.pins), pins)
			}
		}
		export("", "3 pages", 1)
		export(" all ", "3 pages", 1)
		export("1-2", "2 pages", 2)
		if count == 3 {
			export("1-3", "3 pages", 2)
			export("2,1,3", "3 pages", 3)
		}
	}
}

func TestMCPUnverifiedPageOrder(t *testing.T) {
	// The old desktop indexed sheet 0. Sheet 2 is blank so the obsolete
	// record has no out-of-bounds rows to flag the page shift.
	m, h, token, id := benchMCPFixture(t, 2, true, func(d *chatDocument, add func(string, []byte)) {
		d.Files = slices.DeleteFunc(d.Files, func(f wire.MCPFile) bool { return f.Path == d.ID+".content" || f.Path == d.ID+".ocr" })
		add(d.ID+".content", []byte(`{"cPages":{"pages":[{"id":"gone","deleted":{"value":"1"}},{"id":"page-0","idx":"a"},{"id":"page-1","idx":"b"}]}}`))
		add(d.ID+".ocr", []byte(`[{"number":1,"text":"unverified handwriting"}]`))
	})
	vault := tokenVault(token)
	g, err := m.loadGrant(vault)
	if err != nil {
		t.Fatal(err)
	}
	read := func(projection int) ([]byte, bool) {
		g.AutoProjection = projection
		if err := m.saveGrant(vault, &g, nil); err != nil {
			t.Fatal(err)
		}
		return benchMCPCall(h, token, "read_pages", pageInput{ID: id, Mode: "ocr", Source: "handwriting", Pages: []int{1}})
	}
	for _, projection := range []int{0, wire.MCPProjectionVersion, 0} {
		reply, ok := read(projection)
		if ok != (projection != 0) || bytes.Contains(reply, []byte("unverified handwriting")) != ok {
			t.Fatalf("unexpected access with projection %d: %.250s", projection, reply)
		}
		if projection == 0 {
			status := structuredCall[syncResult](t, h, token, "get_sync_status", syncInput{})
			if !status.InventoryPending || status.OCRDocuments == 0 || !strings.Contains(status.Guidance, "page order") {
				t.Fatalf("no explanation for unavailable handwriting despite a stored index: %+v", status)
			}
			for _, source := range []string{"handwriting", "all"} {
				if source == "all" && os.Getenv("RMCSV_MCP_RENDERER_DIR") == "" {
					continue
				}
				query := contentSearchInput{ID: id, Source: source, Query: "unverified"}
				result := structuredCall[contentResults](t, h, token, "search_content", query)
				if !result.Partial || len(result.Hits) != 0 || !strings.Contains(strings.Join(result.Warnings, " "), "Index now") {
					t.Fatalf("missing next step for %s: %+v", source, result)
				}
			}
		}
	}
}
