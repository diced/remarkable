package wire

import "testing"

func TestMCPTemplateStem(t *testing.T) {
	for name, want := range map[string]string{
		"\ufeff Paper:l \r": "Paper",
		"Grid:p":            "Grid",
		"Grid:l:p":          "Grid:l",
		"Grid:P":            "Grid:P",
		"Mixed  Case":       "Mixed  Case",
		" BlaNk ":           "",
		"\t":                "",
	} {
		if got := MCPTemplateStem(name); got != want {
			t.Errorf("MCPTemplateStem(%q) = %q, want %q", name, got, want)
		}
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
	pages, err := MCPSheetOrder([]byte(modern), nil, true, 20, nil, &MCPSheetHistory{Deleted: deleted})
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

func TestMCPSheetOrderActiveFields(t *testing.T) {
	// The modern rows are authoritative. Ignore obsolete legacy values even
	// when their types are invalid, and do not merge case variants.
	raw := "\ufeff" + `{
		"pages": {}, "pageCount": {}, "redirectionPageMap": "unused",
		"cPages": {"pages":[
			{"id":"after","idx":{"value":"b"},"redir":{"value":0}},
			{"id":"gone","deleted":{"value":{"site":2}}},
			{"id":"before","idx":"a","redir":-1,"template":{"value":"Pattern"}}
		],"Pages":{}},
		"CPages": {"pages":[{"id":"other"}]}
	}`
	deleted := make(map[string]bool)
	pages, err := MCPSheetOrder([]byte(raw), nil, true, 1, nil, &MCPSheetHistory{Deleted: deleted})
	if err != nil || len(pages) != 2 || pages[0].ID != "before" || pages[0].Source != -1 ||
		pages[0].Template != "Pattern" || pages[1].ID != "after" || pages[1].Source != 0 || !deleted["gone"] {
		t.Fatalf("active rows = %v, %v, %v", pages, deleted, err)
	}
	for _, raw := range []string{
		`{"cPages":false,"pageCount":" 2 ","pages":["a","b"]}`,
		`{"cPages":{"pages":null},"pages":["a","b"],"Pages":{}}`,
		`{"pages":["a","b"],"pageCount":false}`,
	} {
		pages, err := MCPSheetOrder([]byte(raw), nil, false, 0, []string{"Lines", "Dots"}, nil)
		if err != nil || len(pages) != 2 || pages[0].ID != "a" || pages[1].ID != "b" || pages[1].Template != "Dots" {
			t.Fatalf("legacy rows = %v, %v", pages, err)
		}
	}
	for _, raw := range []string{
		`{"cPages":{"pages":{}},"pages":["wrong"]}`,
		`{"pages":{}}`, `{"redirectionPageMap":"wrong"}`, `null`,
		"{\"pages\":[\"a\"],\"name\":\"\xff\"}",
	} {
		if _, err := MCPSheetOrder([]byte(raw), map[string]string{"hidden": "hidden.rm"}, false, 0, nil, nil); err == nil {
			t.Errorf("used fallback scenes for invalid descriptor: %q", raw)
		}
	}
}

func TestMCPInkPageCompatibility(t *testing.T) {
	for _, tc := range []struct {
		marker             string
		corrected, removed bool
	}{
		{"null", false, false}, {"false", false, false}, {"true", false, true},
		{"{}", false, false}, {`{"value":{"author":1}}`, false, true},
		{"0", false, false}, {"1", false, true}, {"18446744073709551615", false, true},
		{"-1", true, true}, {"1.0", true, true}, {"1e1", true, true}, {"-0.0", false, false},
		{`{"value":"1"}`, true, true}, {`""`, false, false},
		{`{"value":[]}`, false, false}, {`[1]`, true, true},
	} {
		raw := `{"cPages":{"pages":[{"id":0,"idx":"a","deleted":` + tc.marker + `},{"id":1,"idx":"b","redir":{"value":4}}]}}`
		history := MCPSheetHistory{Deleted: map[string]bool{}}
		pages, err := MCPSheetOrder([]byte(raw), nil, true, 5, nil, &history)
		if err != nil || history.CorrectedInkOrder != tc.corrected || history.Deleted["0"] != tc.removed || (len(pages) == 1) != tc.removed || len(pages) == 0 || pages[len(pages)-1].Source != 4 {
			t.Errorf("marker %s returned %+v, %+v, %v", tc.marker, history, pages, err)
		}
	}
	var history MCPSheetHistory
	pages, err := MCPSheetOrder([]byte(`{"cPages":{"pages":[{"id":"later","idx":"\uE000"},{"id":"first","idx":"\ud83d\ude00"}]}}`), nil, false, 0, nil, &history)
	if err != nil || !history.CorrectedInkOrder || len(pages) != 2 || pages[0].ID != "first" {
		t.Errorf("supplementary index sorted incorrectly: %v %v", pages, err)
	}
}
