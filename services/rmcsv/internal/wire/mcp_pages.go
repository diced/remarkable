package wire

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Mirror the web reader's viewer/pages.ts. Only explicit native IDs and
// legacy scene basenames identify sheets independently of their positions.
type MCPSheet struct {
	ID, Template string
	index        string
	order        int
	Source       int64
	Stable       bool
}

var ErrMCPPages = errors.New("invalid native page list")

// MCPTemplateStem matches DocumentTemplates.render in the reader. Custom
// template filenames are case-sensitive and omit the page orientation.
func MCPTemplateStem(name string) string {
	// JavaScript trim includes the byte-order mark and excludes NEXT LINE.
	name = strings.TrimFunc(name, func(r rune) bool {
		return r == '\ufeff' || (r != '\u0085' && unicode.IsSpace(r))
	})
	if strings.EqualFold(name, "blank") {
		return ""
	}
	if strings.HasSuffix(name, ":p") || strings.HasSuffix(name, ":l") {
		return name[:len(name)-2]
	}
	return name
}

func sheetID(v any) string {
	v = sheetNumber(v)
	switch v := v.(type) {
	case string:
		if mcpPageID.MatchString(v) {
			return v
		}
	case float64:
		if math.Trunc(v) == v && math.Abs(v) < 1<<53 {
			return strconv.FormatInt(int64(v), 10)
		}
	}
	return ""
}

// Preserve the spelling of modern deletion markers until we know which
// desktop versions could have included those rows in the recognition index.
func sheetNumber(v any) any {
	if n, ok := v.(json.Number); ok {
		f, _ := n.Float64()
		return f
	}
	return v
}

func sheetField(v any) any {
	if m, ok := v.(map[string]any); ok {
		if value, ok := m["value"]; ok {
			return value
		}
	}
	return v
}

func sheetDeleted(v any) bool {
	switch marker := sheetNumber(sheetField(v)).(type) {
	case map[string]any:
		return len(marker) != 0
	case []any:
		return len(marker) != 0
	case nil, bool, float64, string:
		return marker != nil && marker != false && marker != float64(0) && marker != ""
	}
	return true
}

func sheetSource(v any) int64 {
	v = sheetNumber(v)
	if v == nil || v == float64(-1) {
		return -1
	}
	if n, ok := v.(float64); ok && n >= 0 && n < 1<<53 && math.Trunc(n) == n {
		return int64(n)
	}
	return -2
}

// MCPSheetHistory records information that a list of live pages alone loses.
type MCPSheetHistory struct {
	Deleted           map[string]bool
	CorrectedInkOrder bool
}

func (h *MCPSheetHistory) remove(id string, marker any) {
	if h == nil {
		return
	}
	if h.Deleted != nil && id != "" {
		h.Deleted[id] = true
	}
	// Old desktop builds recognized only true, nonempty objects and
	// unsigned integers as tombstones. A sparse index may still fit the
	// live page count while containing text from a removed sheet.
	switch v := sheetField(marker).(type) {
	case string, []any:
		h.CorrectedInkOrder = true
	case json.Number:
		if _, err := strconv.ParseUint(string(v), 10, 64); err != nil {
			h.CorrectedInkOrder = true
		}
	}
}

// MCPSheetOrder parses the native document order, recording explicit tombstones when requested.
func MCPSheetOrder(raw []byte, scenes map[string]string, hasPDF bool, pdfCount int, templates []string, history *MCPSheetHistory) ([]MCPSheet, error) {
	const limit = 20000
	// Decode only the active representation, with the same case-sensitive
	// field names as JSON.parse. A modern tablet may leave stale or malformed
	// legacy fields alongside a complete, authoritative cPages list.
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	var content map[string]json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &content) != nil || content == nil {
		return nil, ErrMCPPages
	}
	var modern []map[string]any
	if value := content["cPages"]; len(value) != 0 && value[0] == '{' {
		var fields map[string]json.RawMessage
		if json.Unmarshal(value, &fields) != nil {
			return nil, ErrMCPPages
		}
		if pages := fields["pages"]; pages != nil {
			decoder := json.NewDecoder(bytes.NewReader(pages))
			decoder.UseNumber()
			if decoder.Decode(&modern) != nil || len(modern) > 100000 {
				return nil, ErrMCPPages
			}
		}
	}
	if modern != nil && (len(modern) > 0 || !hasPDF) {
		pages := make([]MCPSheet, 0, min(limit, len(modern)))
		byID := make(map[string]int)
		for order, row := range modern {
			if row == nil {
				return nil, ErrMCPPages
			}
			id := sheetID(row["id"])
			if sheetDeleted(row["deleted"]) {
				history.remove(id, row["deleted"])
				continue
			}
			idx := sheetField(row["idx"])
			index, ok := idx.(string)
			if id == "" || (!ok && idx != nil) {
				return nil, ErrMCPPages
			}
			// Browser string comparison sorts by UTF-16 code units.
			var units strings.Builder
			for _, unit := range utf16.Encode([]rune(index)) {
				if history != nil && utf16.IsSurrogate(rune(unit)) {
					history.CorrectedInkOrder = true
				}
				units.WriteByte(byte(unit >> 8))
				units.WriteByte(byte(unit))
			}
			template, _ := sheetField(row["template"]).(string)
			p := MCPSheet{ID: id, index: units.String(), order: order, Source: sheetSource(sheetField(row["redir"])), Template: template, Stable: true}
			if i, exists := byID[id]; exists {
				if p.index < pages[i].index {
					pages[i] = p
				}
				continue
			}
			if len(pages) == limit {
				return nil, ErrMCPPages
			}
			byID[id] = len(pages)
			pages = append(pages, p)
		}
		slices.SortFunc(pages, func(a, b MCPSheet) int {
			return cmp.Or(strings.Compare(a.index, b.index), cmp.Compare(a.order, b.order))
		})
		return pages, nil
	}

	var listed, redirects []any
	var countValue any
	for name, dest := range map[string]any{"pages": &listed, "redirectionPageMap": &redirects, "pageCount": &countValue} {
		if value := content[name]; value != nil && json.Unmarshal(value, dest) != nil {
			return nil, ErrMCPPages
		}
	}
	var stated float64
	switch count := countValue.(type) {
	case float64:
		stated = count
	case string:
		count = strings.TrimSpace(count)
		if count != "" {
			n, err := strconv.ParseFloat(count, 64)
			if err != nil {
				return nil, ErrMCPPages
			}
			stated = n
		}
	case bool:
		if count {
			stated = 1
		}
	case nil:
	default:
		return nil, ErrMCPPages
	}
	if stated < 0 || stated > limit || math.Trunc(stated) != stated {
		return nil, ErrMCPPages
	}
	count := max(int(stated), len(listed), len(redirects))
	var fallback []string
	if count == 0 {
		if hasPDF {
			// Only an already shared PDF has an approved fallback count.
			// A changed PDF invalidates these synthetic IDs during comparison.
			count = pdfCount
			if count == 0 {
				return nil, nil // Full-library rendering determines the PDF count.
			}
		} else {
			for id := range scenes {
				fallback = append(fallback, id)
			}
			slices.Sort(fallback)
			count = len(fallback)
		}
	}
	if count < 0 || count > limit {
		return nil, ErrMCPPages
	}
	pages := make([]MCPSheet, count)
	for i := range pages {
		p := &pages[i]
		p.Source = -1
		switch {
		case i < len(listed) && listed[i] != nil:
			p.ID, p.Stable = sheetID(listed[i]), true
		case i < len(fallback):
			p.ID, p.Stable = sheetID(fallback[i]), true
		default:
			p.ID = strconv.Itoa(i)
		}
		if p.ID == "" {
			return nil, ErrMCPPages
		}
		if i < len(redirects) {
			p.Source = sheetSource(redirects[i])
		} else if hasPDF {
			p.Source = int64(i)
		}
		if i < len(templates) {
			p.Template = strings.TrimSuffix(templates[i], "\r")
		}
	}
	return pages, nil
}
