package relay

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This is a precondition, never an authorization token. OCR-only refreshes
// do not change the on-paper order, backgrounds or strokes.
func (s *sharedView) pageRevision(d *chatDocument) string {
	return tokenHash(s.grant.Connection + "/" + s.documentKey(d, "visual").revision)[:32]
}

func (s *sharedView) checkRevision(d *chatDocument, expected string) error {
	if expected != "" && expected != s.pageRevision(d) {
		return errors.New("the shared document changed. Run search_content or get_document_info again before using those page numbers")
	}
	return nil
}

type sheetDetail struct {
	Page                                int
	Ink, Markup, Typed, Hidden, Unknown bool
	Tasks, Done                         int
	Heading, Label                      string
}

func (d sheetDetail) marked() bool { return d.Ink || d.Typed || d.Markup }

type pageBookmark struct {
	Page  int    `json:"page"`
	Title string `json:"title"`
	Depth int    `json:"depth,omitempty"`
}

func (r *renderedPages) validInspection(numbers []int) bool {
	n := len(numbers)
	if n == 0 {
		n = r.Count
	}
	if len(r.Details) != n || r.Resume < 0 || r.Resume > r.Count || len(r.Outline) > 256 {
		return false
	}
	for i, row := range r.Details {
		expected := i + 1
		if len(numbers) > 0 {
			expected = numbers[i]
		}
		if row.Page != expected || row.Page < 1 || row.Page > r.Count || row.Tasks < 0 || row.Done < 0 || len(row.Heading) > 132 || len(row.Label) > 52 {
			return false
		}
	}
	for _, b := range r.Outline {
		if b.Page < 1 || b.Page > r.Count || len(b.Title) > 164 || b.Depth < 0 || b.Depth > 32 {
			return false
		}
	}
	return true
}

// Keep the page order in the key. A selection of [2,1] differs from [1,2].
func (k cacheKey) withPages(pages []int) cacheKey {
	k.revision = tokenHash(k.revision + fmt.Sprint(pages))
	return k
}

// A whole-document hit also serves later page selections. Otherwise let
// the worker inspect just the requested scenes, without images or templates.
func (m *mcpService) inspectDocument(ctx context.Context, s *sharedView, d *chatDocument, pages []int) (*renderedPages, error) {
	if !s.All || !s.Ready || isTextBook(d) {
		return nil, errors.New("checking annotations needs a paginated document in an all-document share")
	}
	k := s.documentKey(d, "inspect")
	if len(pages) > 0 {
		// The worker filters by page before capping PDF bookmarks. A
		// selection can recover entries omitted by a full inspection.
		v, _ := m.cache.lookup(k)
		if full, ok := v.data.(*renderedPages); ok && len(full.Warnings) == 0 {
			part := *full
			part.Details = make([]sheetDetail, len(pages))
			for i, n := range pages {
				if n < 1 || n > full.Count {
					return nil, errRender
				}
				part.Details[i] = full.Details[n-1]
			}
			return &part, nil
		}
		k = k.withPages(pages)
	}
	return cached(ctx, &m.cache, k, func(ctx context.Context) (*renderedPages, int, error) {
		r, err := m.renderDocument(ctx, s, d, renderInput{Action: "inspect", Pages: pages})
		if err != nil {
			return nil, 0, err
		}
		size := 1024 + len(r.Outline)*224 + len(r.Details)*80
		for _, row := range r.Details {
			size += len(row.Label) + len(row.Heading)
		}
		return r, size, nil
	})
}

// Never silently discard a page whose annotations could not be examined.
func (r *renderedPages) markedPages() ([]int, error) {
	var pages []int
	for _, d := range r.Details {
		if d.marked() {
			pages = append(pages, d.Page)
		} else if d.Unknown {
			return nil, fmt.Errorf("could not determine annotations on page %d. Choose explicit pages or omit annotated_only", d.Page)
		}
	}
	if len(pages) == 0 {
		return nil, errors.New("no annotated pages found in this selection. Omit annotated_only to include unmarked pages")
	}
	return pages, nil
}

type documentInfoInput struct {
	ID        string `json:"id" jsonschema:"Document ID from search_library or search_content."`
	Revision  string `json:"revision,omitempty" jsonschema:"Optional expected page revision from search_content or the previous get_document_info result."`
	PageRange string `json:"page_range,omitempty" jsonschema:"Optional one-based range like 1-30,42. Defaults to the full document."`
	Start     int    `json:"start_page,omitempty" jsonschema:"Continue with next_page from a previous result and the same filters."`
	Labels    bool   `json:"include_labels,omitempty" jsonschema:"Also list PDF page labels, such as Roman page numbers. Use one-based page numbers for tool calls."`
}

type pageNote struct {
	Page    int    `json:"page"`
	Heading string `json:"heading,omitempty"`
	Open    int    `json:"open_tasks,omitempty"`
	Done    int    `json:"done_tasks,omitempty"`
	Label   string `json:"label,omitempty"`
}
type documentInfo struct {
	Document  itemInfo       `json:"document"`
	AsOf      string         `json:"shared_at"`
	Current   bool           `json:"catalog_current"`
	Revision  string         `json:"revision,omitempty"`
	Resume    int            `json:"last_opened_page,omitempty"`
	Checked   string         `json:"checked_pages,omitempty"`
	Annotated string         `json:"annotated_pages,omitempty" jsonschema:"Native ink, highlights, captures, typed text or embedded PDF markup. Erased strokes can still be detected."`
	Ink       string         `json:"ink_pages,omitempty"`
	Typed     string         `json:"typed_pages,omitempty"`
	Markup    string         `json:"pdf_markup_pages,omitempty"`
	Hidden    string         `json:"hidden_pdf_pages,omitempty"`
	Unknown   string         `json:"unchecked_annotations,omitempty"`
	Notes     []pageNote     `json:"notes,omitempty"`
	Outline   []pageBookmark `json:"bookmarks,omitempty"`
	Next      int            `json:"next_page,omitempty" jsonschema:"Continue with this start_page and the same range and revision."`
	Warnings  []string       `json:"warnings,omitempty"`
}

// Convert adjacent one-based pages to a form accepted by page_range.
// Preserve explicit export order, including descending and disjoint runs.
func pageRanges(pages []int) string {
	var out strings.Builder
	for i := 0; i < len(pages); {
		if i > 0 {
			out.WriteByte(',')
		}
		start := pages[i]
		out.WriteString(strconv.Itoa(start))
		i++
		for i < len(pages) && pages[i] == pages[i-1]+1 {
			i++
		}
		if end := pages[i-1]; end != start {
			out.WriteByte('-')
			out.WriteString(strconv.Itoa(end))
		}
	}
	return out.String()
}

func (info *documentInfo) summarize(r *renderedPages, in documentInfoInput) {
	info.Document.PageCount = r.Count
	info.Resume = r.Resume
	info.Warnings = slices.Clone(r.Warnings)
	var checked, marked, ink, typed, markup, hidden, unknown []int
	spans := 0
	add := func(list *[]int, n int) {
		if len(*list) == 0 || (*list)[len(*list)-1] != n-1 {
			spans++
		}
		*list = append(*list, n)
	}
	bookmarks := make(map[int][]pageBookmark)
	for _, b := range r.Outline {
		bookmarks[b.Page] = append(bookmarks[b.Page], b)
	}
	for _, d := range r.Details {
		n := d.Page
		if n < in.Start {
			continue
		}
		// Bound the response by actual detail, not notebook length. A
		// thousand consecutive handwritten sheets take just one range.
		if spans >= 160 || len(info.Notes) >= 32 || len(info.Outline) >= 32 {
			info.Next = n
			break
		}
		add(&checked, n)
		if d.marked() {
			add(&marked, n)
		}
		if d.Ink {
			add(&ink, n)
		}
		if d.Typed {
			add(&typed, n)
		}
		if d.Markup {
			add(&markup, n)
		}
		if d.Hidden {
			add(&hidden, n)
		}
		if d.Unknown {
			add(&unknown, n)
		}
		note := pageNote{Page: n, Heading: d.Heading, Open: d.Tasks, Done: d.Done}
		if in.Labels {
			note.Label = d.Label
		}
		if note.Heading != "" || note.Label != "" || note.Open+note.Done > 0 {
			info.Notes = append(info.Notes, note)
		}
		for _, b := range bookmarks[n] {
			if len(info.Outline) >= 64 {
				info.Warnings = append(info.Warnings, "Additional bookmarks on one page were omitted.")
				break
			}
			info.Outline = append(info.Outline, b)
		}
	}
	info.Checked = pageRanges(checked)
	info.Annotated = pageRanges(marked)
	info.Ink = pageRanges(ink)
	info.Typed = pageRanges(typed)
	info.Markup = pageRanges(markup)
	info.Hidden = pageRanges(hidden)
	info.Unknown = pageRanges(unknown)
}

func (m *mcpService) documentInfo(ctx context.Context, req *mcp.CallToolRequest, in documentInfoInput) (*mcp.CallToolResult, documentInfo, error) {
	var empty documentInfo
	s, err := m.sharedView(ctx, req, false)
	if err != nil {
		return nil, empty, err
	}
	d := s.item(in.ID)
	if d == nil || d.Kind == "folder" {
		return nil, empty, errors.New("choose a document ID from search_library or search_content")
	}
	if err := s.checkRevision(d, in.Revision); err != nil {
		return nil, empty, err
	}
	if in.Start < 0 || in.Start > maxDocumentPages {
		return nil, empty, errors.New("use next_page from the previous result or omit start_page")
	}
	info := documentInfo{Document: s.describeItem(d), AsOf: isoTime(s.Created), Current: s.current}
	switch info.Document.Availability {
	case "selected_images":
		info.Revision = s.pageRevision(d)
		info.Warnings = []string{"Only the saved page images are shared. Request shared_pages explicitly."}
	case "epub_text":
		info.Revision = s.pageRevision(d)
		source, err := m.sourceText(ctx, s, d)
		if err != nil {
			return nil, empty, err
		}
		info.Document.PageCount = source.Count
		info.Warnings = source.Warnings
	case "all_pages":
		info.Revision = s.pageRevision(d)
		var numbers []int
		if in.PageRange != "" && in.PageRange != "all" {
			numbers, err = selectedNumbers(nil, in.PageRange, d.PageCount)
			if err != nil {
				return nil, empty, err
			}
			slices.Sort(numbers)
		}
		r, err := m.inspectDocument(ctx, s, d, numbers)
		if err != nil {
			return nil, empty, err
		}
		if r.Count < in.Start {
			return nil, empty, errors.New("start_page exceeds the document length")
		}
		info.summarize(r, in)
	}
	if err := m.authorizeView(s); err != nil {
		return nil, empty, err
	}
	return nil, info, nil
}
