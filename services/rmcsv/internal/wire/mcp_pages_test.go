package wire

import "testing"

func TestMCPSheetOrder(t *testing.T) {
	modern := `{"cPages":{"pages":[
		{"id":"same","idx":{"value":"z"}},
		{"id":"first","idx":"a","deleted":{"value":{}}},
		{"id":"same","idx":"a","redir":{"value":3}},
		{"id":"removed","deleted":{"value":{"site":1}}},
		{"id":4,"idx":"b","template":{"value":"Lined"}}
	]}}`
	deleted := map[string]bool{}
	pages, err := MCPSheetOrder([]byte(modern), nil, true, 20, nil, deleted)
	if err != nil || len(pages) != 3 || pages[0].ID != "first" || pages[1].ID != "same" || pages[1].Source != 3 || pages[2].ID != "4" || pages[2].Template != "Lined" || !pages[2].Stable || !deleted["removed"] {
		t.Fatalf("modern pages: %v, %v", pages, err)
	}
	legacy := `{"pages":["last","first"],"redirectionPageMap":[2,-1],"pageCount":"3"}`
	pages, err = MCPSheetOrder([]byte(legacy), nil, true, 50, []string{"Blank", "Grid\r"}, nil)
	if err != nil || len(pages) != 3 || pages[0].Source != 2 || pages[1].Template != "Grid" || pages[1].Source != -1 || pages[2].Stable || pages[2].ID != "2" {
		t.Fatalf("legacy pages: %v, %v", pages, err)
	}
	pages, err = MCPSheetOrder([]byte(`{}`), map[string]string{"old": "x", "first": "y"}, false, 0, nil, nil)
	if err != nil || len(pages) != 2 || pages[0].ID != "first" || !pages[0].Stable {
		t.Fatalf("unlisted notebook scene order: %v, %v", pages, err)
	}
	pages, err = MCPSheetOrder([]byte(`{"cPages":{"pages":[]}}`), nil, true, 2, nil, nil)
	if err != nil || len(pages) != 2 || pages[0].Stable || pages[1].Source != 1 {
		t.Fatalf("PDF synthetic sheets: %v, %v", pages, err)
	}
	for _, invalid := range []string{`{"pageCount":20001}`, `{"pages":["../ink"]}`, `{"cPages":{"pages":[null]}}`, `{"cPages":{"pages":[{"id":"a","idx":42}]}}`} {
		if _, err := MCPSheetOrder([]byte(invalid), nil, false, 0, nil, nil); err == nil {
			t.Errorf("accepted invalid pages: %s", invalid)
		}
	}
}
