package wire

import (
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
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

func sheetID(v any) string {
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

func sheetField(v any) any {
	if m, ok := v.(map[string]any); ok {
		if value, ok := m["value"]; ok {
			return value
		}
	}
	return v
}

func sheetDeleted(v any) bool {
	switch marker := sheetField(v).(type) {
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
	if v == nil || v == float64(-1) {
		return -1
	}
	if n, ok := v.(float64); ok && n >= 0 && n < 1<<53 && math.Trunc(n) == n {
		return int64(n)
	}
	return -2
}

// MCPSheetOrder parses the native document order, recording explicit tombstones when requested.
func MCPSheetOrder(raw []byte, scenes map[string]string, hasPDF bool, pdfCount int, templates []string, deleted map[string]bool) ([]MCPSheet, error) {
	const limit = 20000
	var content struct {
		Modern struct {
			Pages []map[string]any `json:"pages"`
		} `json:"cPages"`
		Pages     []any `json:"pages"`
		Count     any   `json:"pageCount"`
		Redirects []any `json:"redirectionPageMap"`
	}
	if json.Unmarshal(raw, &content) != nil || len(content.Modern.Pages) > 100000 {
		return nil, ErrMCPPages
	}
	modern := content.Modern.Pages
	if modern != nil && (len(modern) > 0 || !hasPDF) {
		pages := make([]MCPSheet, 0, min(limit, len(modern)))
		byID := make(map[string]int)
		for order, row := range modern {
			if row == nil {
				return nil, ErrMCPPages
			}
			id := sheetID(row["id"])
			if sheetDeleted(row["deleted"]) {
				if deleted != nil && id != "" {
					deleted[id] = true
				}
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

	var stated float64
	switch count := content.Count.(type) {
	case float64:
		stated = count
	case string:
		if count != "" {
			n, err := strconv.ParseFloat(count, 64)
			if err != nil {
				return nil, ErrMCPPages
			}
			stated = n
		}
	case nil:
	default:
		return nil, ErrMCPPages
	}
	if stated < 0 || stated > limit || math.Trunc(stated) != stated {
		return nil, ErrMCPPages
	}
	count := max(int(stated), len(content.Pages), len(content.Redirects))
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
		case i < len(content.Pages) && content.Pages[i] != nil:
			p.ID, p.Stable = sheetID(content.Pages[i]), true
		case i < len(fallback):
			p.ID, p.Stable = sheetID(fallback[i]), true
		default:
			p.ID = strconv.Itoa(i)
		}
		if p.ID == "" {
			return nil, ErrMCPPages
		}
		if i < len(content.Redirects) {
			p.Source = sheetSource(content.Redirects[i])
		} else if hasPDF {
			p.Source = int64(i)
		}
		if i < len(templates) {
			p.Template = strings.TrimSuffix(templates[i], "\r")
		}
	}
	return pages, nil
}
