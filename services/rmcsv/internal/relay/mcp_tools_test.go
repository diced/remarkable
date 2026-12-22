//go:build darwin || linux

package relay

import (
	"bytes"
	"encoding/json"
	"image/jpeg"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"rmcsv/internal/wire"
)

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
	result := call("export_pdf", map[string]any{"id": found.Hits[0].ID, "page_range": "41-47"})
	if len(result.Content) != 2 || result.Content[1].Type != "resource_link" || !strings.Contains(result.Content[0].Text, "7 pages") {
		t.Fatal("missing seven-page download")
	}
	uri := result.Content[1].URI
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
	if !ok || json.Unmarshal(data, &inline) != nil || len(inline.Result.Content) != 2 || !bytes.Equal(pdf, inline.Result.Content[1].Resource.Blob) {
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
	fresh := call("export_pdf", map[string]any{"id": id, "page_range": "41-47"})
	uri = fresh.Content[1].URI
	get(uri, 200)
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
