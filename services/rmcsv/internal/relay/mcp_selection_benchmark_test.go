//go:build darwin || linux

package relay

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// Isolate the cost of unrelated captures. The bytes are opaque to both
// renderers because no selected scene names any of the attachments.
func TestMCPMeasurementsSelection(t *testing.T) {
	if os.Getenv("RMCSV_BENCH") == "" {
		t.Skip("opt-in synthetic selection measurements")
	}
	m, h, token, id := benchMCPFixture(t, 512, true, func(d *chatDocument, add func(string, []byte)) {
		if d.Title != "Notebook 1" {
			return
		}
		data := make([]byte, 512<<10)
		for i := range 64 {
			data[0] = byte(i)
			add(fmt.Sprintf("%s/page-%d/picture-%d.png", d.ID, i, i), data)
		}
	})
	for _, op := range []struct {
		name, tool string
		args       map[string]any
	}{
		{"preview", "read_pages", map[string]any{"id": id, "pages": []int{41}, "width": 432}},
		{"text", "read_pages", map[string]any{"id": id, "pages": []int{41}, "mode": "ocr"}},
		{"search_range", "search_content", map[string]any{"id": id, "page_range": "41-47", "query": "assignment"}},
		{"pdf", "export_pdf", map[string]any{"id": id, "page_range": "41-47"}},
	} {
		measureMCP(t, "selection_"+op.name, 3, func() (int, bool) {
			m.cache.forget(tokenVault(token))
			data, ok := benchMCPCall(h, token, op.tool, op.args)
			return len(data), ok
		})
	}
}

// This uses the same two books and match set as TestMCPMeasurementsTools,
// with a cold handwriting-only request and a separate metadata inspection.
func TestMCPMeasurementsReading(t *testing.T) {
	if os.Getenv("RMCSV_BENCH") == "" {
		t.Skip("opt-in synthetic handler measurements")
	}
	for _, count := range []int{87, 512} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			m, h, token, id := benchMCPWithOCR(t, count)
			for _, mode := range []string{"ocr", "both"} {
				measureMCP(t, "read_"+mode, 3, func() (int, bool) {
					m.cache.forget(tokenVault(token))
					b, ok := benchMCPCall(h, token, "read_pages", pageInput{ID: id, Mode: mode, PageRange: "41-47", Width: 432})
					return len(b), ok
				})
			}
			measureMCP(t, "read_handwriting", 3, func() (int, bool) {
				m.cache.forget(tokenVault(token))
				b, ok := benchMCPCall(h, token, "read_pages", pageInput{ID: id, Mode: "ocr", Source: "handwriting", PageRange: "41-47"})
				return len(b), ok
			})
			measureMCP(t, "handwriting", 3, func() (int, bool) {
				m.cache.forget(tokenVault(token))
				b, ok := benchMCPCall(h, token, "search_content", contentSearchInput{Source: "handwriting", Query: "handwritten assignment", Match: "phrase"})
				var r struct {
					Result struct{ StructuredContent contentResults }
				}
				if !ok || json.Unmarshal(b, &r) != nil {
					return len(b), false
				}
				c := r.Result.StructuredContent
				return len(b), len(c.Hits) == 7 && c.Hits[0].ID == id && c.Hits[6].Page == 47 && !c.Partial && c.Pages == 2*count
			})
			for _, n := range []int{1, 5} {
				measureMCP(t, "inspect", n, func() (int, bool) {
					b, ok := benchMCPCall(h, token, "get_document_info", documentInfoInput{ID: id})
					return len(b), ok
				})
			}
		})
	}
}
