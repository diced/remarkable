package relay

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"rmcsv/internal/wire"
)

func TestMCPParagraphCursor(t *testing.T) {
	// Place the text budget exactly between the two line breaks separating
	// document text from handwritten OCR. Neither source should lose bytes.
	const label, ink = "Page 1\n", "green 東京"
	const limit = 256
	printed := strings.Repeat("a", limit-len(label)-len(" amber\n")) + " amber"
	m := new(mcpService)
	s := &sharedView{chatSnapshot: &chatSnapshot{All: true, Ready: true}, grant: mcpGrant{AutoProjection: wire.MCPProjectionVersion}}
	d := &chatDocument{ID: "book", PageCount: 1, Files: []wire.MCPFile{{Path: "book.ocr", Hash: "ink"}}}
	m.cache.mu.Lock()
	m.cache.insert(s.documentKey(d, "sourceText"), cacheValue{&renderedPages{Count: 1, Text: []string{printed}}, len(printed)})
	m.cache.insert(cacheKey{kind: "ocr", revision: "ink"}, cacheValue{[]wire.MCPOCRPage{{Number: 1, Text: ink}}, len(ink)})
	m.cache.mu.Unlock()
	defer m.cache.forget(s.vault)

	in := pageInput{ID: d.ID, Mode: "ocr", Pages: []int{1}, TextBytes: limit}
	pages, err := m.contentPages(t.Context(), s, d, in.Pages, true)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{printed + "\n", "\n" + ink} {
		pos, err := in.position(s)
		if err != nil {
			t.Fatal(err)
		}
		reply := new(mcp.CallToolResult)
		if err := pos.appendText(reply, s, in, in.Pages, pages); err != nil {
			t.Fatal(err)
		}
		if got := reply.Content[0].(*mcp.TextContent).Text; got != label+want || len(got) > limit {
			t.Fatalf("wrong text at paragraph boundary in reply %d", i+1)
		}
		if i == 0 {
			in.Cursor = reply.StructuredContent.(map[string]any)["next_cursor"].(string)
		} else if reply.StructuredContent != nil {
			t.Fatal("unexpected third reply")
		}
	}
}
