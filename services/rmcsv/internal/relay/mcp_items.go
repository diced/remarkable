package relay

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Resolve descendants by parent IDs. Different folders can have identical
// display paths. A missing parent or a cycle outside the subtree stops the walk.
func (s *sharedView) folderScope(id string) (func(*chatDocument) bool, error) {
	if id == "" {
		return func(*chatDocument) bool { return true }, nil
	}
	parents := make(map[string]string)
	for i := range s.Documents {
		d := &s.Documents[i]
		if d.Kind == "folder" {
			parents[d.ID] = d.Parent
		}
	}
	if _, ok := parents[id]; !ok {
		return nil, errors.New("choose a folder ID from search_library")
	}
	return func(d *chatDocument) bool {
		parent := d.Parent
		for depth := 0; parent != "" && depth < 128; depth++ {
			if parent == id {
				return d.ID != id
			}
			parent = parents[parent]
		}
		return false
	}, nil
}

// Guard the visible organization state, including an ancestor's renamed
// folder path. Updating handwriting or its search index leaves this stable.
func itemRevision(d *chatDocument) string {
	data, _ := json.Marshal([]any{d.ID, d.Kind, d.Parent, d.Folder, d.Title, d.Pinned})
	return tokenHash(string(data))[:32]
}

func (entry itemInfo) encodedSize() int {
	data, _ := json.Marshal(entry)
	return len(data) + 1
}

// A negative rank excludes the item. The default substring search keeps
// every match tied so that existing recency and folder order are unchanged.
func itemRank(d *chatDocument, query string, terms []string) int {
	if query == "" {
		return 0
	}
	if len(terms) == 0 {
		if strings.Contains(strings.ToLower(d.Folder+"/"+d.Title), query) {
			return 0
		}
		return -1
	}
	// Follow desktop Quick Open's title, prefix, word and path priorities.
	title := strings.ToLower(d.Title)
	if title == query {
		if d.Kind == "folder" {
			return 1
		}
		return 0
	}
	if pos := strings.Index(title, query); pos >= 0 {
		if pos == 0 {
			return 2
		}
		prev, _ := utf8.DecodeLastRuneInString(title[:pos])
		if !unicode.IsLetter(prev) && !unicode.IsNumber(prev) {
			return 3
		}
		return 4
	}
	var path string
	for _, term := range terms {
		if strings.Contains(title, term) {
			continue
		}
		if path == "" {
			path = strings.ToLower(d.Folder) + "/" + title
		}
		if !strings.Contains(path, term) {
			return -1
		}
	}
	if path == "" {
		return 4
	}
	return 5
}

// Derive access hints only from the shared catalog. Browsing does not
// decrypt any document or start a renderer.
func (s *sharedView) describeItem(d *chatDocument) itemInfo {
	entry := itemInfo{ID: d.ID, Title: d.Title, Folder: d.Folder, ParentID: d.Parent, Kind: d.Kind, Favorite: d.Pinned, PageCount: d.PageCount}
	if d.Modified != nil {
		entry.Modified = isoTime(*d.Modified)
	}
	if s.grant.Mode == "organize" {
		entry.EditRevision = itemRevision(d)
	}
	switch {
	case d.Kind == "folder":
	case !s.All && len(d.Pages) > 0:
		entry.Availability = "selected_images"
		for _, p := range d.Pages {
			entry.SharedPages = append(entry.SharedPages, p.Number)
		}
	case !s.All:
		entry.Availability = "catalog_only"
	case !s.Ready:
		entry.Availability = "preparing"
	case !s.hasReadablePages(d):
		entry.Availability = "unavailable"
	case isTextBook(d):
		// Unconverted EPUB text has section numbers independent of any
		// native page count. The renderer cannot export it as a PDF.
		entry.Availability, entry.PageCount = "epub_text", 0
	default:
		entry.Availability, entry.AllPages = "all_pages", true
		entry.HandwritingOCR = s.InkReset == s.inkReset && d.OCRVersion != "" && sharedFile(d, ".ocr") != nil
	}
	return entry
}
