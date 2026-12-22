package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"rmcsv/internal/wire"
)

const maxDocumentPages = 20000

// A nil selection means the whole document when PDF.js must discover its length.
func selectedNumbers(pages []int, pageRange string, count int) ([]int, error) {
	invalid := errors.New("use distinct one-based pages or page_range like 1-3,7 within the document")
	pageRange = strings.TrimSpace(pageRange)
	if len(pages) > 0 && pageRange != "" || count < 0 || count > maxDocumentPages || len(pages) > maxDocumentPages {
		return nil, invalid
	}
	if len(pages) == 0 && (pageRange == "" || pageRange == "all") {
		if count == 0 {
			return nil, nil
		}
		pages = make([]int, count)
		for i := range pages {
			pages[i] = i + 1
		}
		return pages, nil
	}
	if count == 0 {
		count = maxDocumentPages
	}
	if pageRange != "" {
		for part := range strings.SplitSeq(strings.ReplaceAll(pageRange, "–", "-"), ",") {
			left, right, span := strings.Cut(part, "-")
			start, err := strconv.Atoi(strings.TrimSpace(left))
			if err != nil || start < 1 || start > count {
				return nil, invalid
			}
			end := start
			if span {
				end, err = strconv.Atoi(strings.TrimSpace(right))
			}
			if err != nil || end < start || end > count || len(pages)+end-start+1 > count {
				return nil, invalid
			}
			for i := start; i <= end; i++ {
				pages = append(pages, i)
			}
		}
	}
	seen := make(map[int]bool, len(pages))
	for _, n := range pages {
		if n < 1 || n > count || seen[n] {
			return nil, invalid
		}
		seen[n] = true
	}
	return pages, nil
}

// Preserve the caller's selection order, expanding each local group in
// reading order. Never implicitly widen a selected-image share.
func (m *mcpService) withContext(ctx context.Context, s *sharedView, d *chatDocument, pages []int, count, radius int) ([]int, error) {
	if radius < 1 || radius > 10 || !s.All || len(pages) == 0 {
		return nil, errors.New("use context_pages 1-10 with specific pages on an all-document share")
	}
	if count == 0 {
		if isTextBook(d) {
			r, err := m.sourceText(ctx, s, d)
			if err != nil {
				return nil, err
			}
			count = r.Count
		} else {
			r, err := m.inspectDocument(ctx, s, d, nil)
			if err != nil {
				return nil, err
			}
			count = r.Count
		}
	}
	seen := make([]bool, count+1)
	var result []int
	for _, n := range pages {
		if n < 1 || n > count {
			return nil, errRender
		}
		for i := max(1, n-radius); i <= min(count, n+radius); i++ {
			if !seen[i] {
				seen[i] = true
				result = append(result, i)
			}
		}
	}
	return result, nil
}

func sharedFile(d *chatDocument, suffix string) *wire.MCPFile {
	name := d.ID + suffix
	for i := range d.Files {
		if d.Files[i].Path == name {
			return &d.Files[i]
		}
	}
	return nil
}
func isTextBook(d *chatDocument) bool {
	return d.Kind == "epub" && sharedFile(d, ".epub") != nil && sharedFile(d, ".pdf") == nil
}

// Check only the shared catalog here. The tablet can retain top-level files
// even when it cannot share a usable page list. A PDF without a native page
// count still needs its .content descriptor so the renderer can map sheets.
func (s *sharedView) hasReadablePages(d *chatDocument) bool {
	if d.Kind == "folder" {
		return false
	}
	if !s.All {
		return len(d.Pages) > 0
	}
	if !s.Ready {
		return false
	}
	if isTextBook(d) {
		size := sharedFile(d, ".epub").Size
		return size > 0 && size <= wire.MaxProposalFile
	}
	content := sharedFile(d, ".content")
	if content == nil || content.Size < 2 || content.Size > 16<<20 || d.PageCount > maxDocumentPages {
		return false
	}
	return d.PageCount > 0 || sharedFile(d, ".pdf") != nil
}

func (m *mcpService) fileBytes(ctx context.Context, s *sharedView, f *wire.MCPFile, limit int64) ([]byte, error) {
	if f.Size > limit {
		return nil, errors.New("shared file exceeds the reading limit")
	}
	var data bytes.Buffer
	data.Grow(int(f.Size))
	if err := m.writeSharedFile(ctx, s, *f, &data); err != nil {
		clear(data.Bytes())
		return nil, errors.New("shared file changed or unavailable. Check get_sync_status")
	}
	return data.Bytes(), nil
}

// Rows are sorted by physical page number. A filtered request or a
// partially recognized notebook can have many fewer rows than sheets.
type pageText struct {
	count    int
	pages    []wire.MCPOCRPage
	warnings []string
}

func textRow(rows []wire.MCPOCRPage, n int) *wire.MCPOCRPage {
	if n > 0 && n <= len(rows) && rows[n-1].Number == n {
		return &rows[n-1]
	}
	i, found := slices.BinarySearchFunc(rows, n, func(row wire.MCPOCRPage, target int) int {
		return row.Number - target
	})
	if !found {
		return nil
	}
	return &rows[i]
}

func (t pageText) label(n int) string {
	if row := textRow(t.pages, n); row != nil && row.Text != "" {
		return row.Text
	}
	return "[no indexed text]"
}

// This projection is transient. No plaintext index or parser inputs are persisted.
// Keep PDF/typed text separate so an OCR-only sync need not parse the PDF again.
func (m *mcpService) sourceText(ctx context.Context, s *sharedView, d *chatDocument) (*renderedPages, error) {
	load := func(ctx context.Context) (*renderedPages, int, error) {
		var r *renderedPages
		if isTextBook(d) {
			data, err := m.fileBytes(ctx, s, sharedFile(d, ".epub"), wire.MaxProposalFile)
			if err != nil {
				return nil, 0, err
			}
			defer clear(data)
			parts, err := epubText(data)
			if err != nil {
				return nil, 0, err
			}
			r = &renderedPages{Text: parts, Count: len(parts), Warnings: []string{"EPUB text sections use their own numbering, without annotations."}}
		} else {
			var err error
			r, err = m.renderDocument(ctx, s, d, renderInput{Action: "text"})
			if err != nil {
				return nil, 0, err
			}
		}
		return r, r.textBytes(), nil
	}
	key := s.documentKey(d, "sourceText")
	r, err := cached(ctx, &m.cache, key, load)
	if errors.Is(err, errNotebookGroup) {
		// A single-document read can join a broad search. A damaged
		// neighbor or older worker must not make that document unreadable.
		r, _, err = load(ctx)
	}
	return r, err
}

func (r *renderedPages) textBytes() int {
	if r.Truncated {
		return 0
	}
	size := 256 + 16*len(r.Text)
	for _, text := range r.Text {
		size += len(text)
	}
	return size
}

// Cache a narrow read per page, just like previews. Do not treat a worker
// output limit as an empty page. A smaller request can retrieve it later.
func (m *mcpService) selectedText(ctx context.Context, s *sharedView, d *chatDocument, numbers []int) (*renderedPages, error) {
	k := s.documentKey(d, "sourceText")
	if v, ok := m.cache.lookup(k); ok {
		if full := v.data.(*renderedPages); len(full.Warnings) == 0 {
			part := &renderedPages{Count: full.Count, Text: make([]string, len(numbers))}
			for i, n := range numbers {
				if n < 1 || n > len(full.Text) {
					return nil, errRender
				}
				part.Text[i] = full.Text[n-1]
			}
			return part, nil
		}
	}
	keys := make([]cacheKey, len(numbers))
	for i, n := range numbers {
		k.page = n
		keys[i] = k
	}
	type sourcePage struct {
		count    int
		value    string
		warnings []string
	}
	values, err := m.cache.many(ctx, keys, func(ctx context.Context, missing []int) ([]cacheValue, error) {
		pages := make([]int, len(missing))
		for i, pos := range missing {
			pages[i] = numbers[pos]
		}
		r, err := m.renderDocument(ctx, s, d, renderInput{Action: "text", Pages: pages})
		if err != nil {
			return nil, err
		}
		entries := make([]cacheValue, len(pages))
		for i, value := range r.Text {
			size := len(value) + 256
			// A batch warning may mean just one native sheet could not be
			// decoded. Do not turn that into a cached, apparently blank page.
			if r.Truncated || len(r.Warnings) != 0 {
				size = 0
			}
			entries[i] = cacheValue{sourcePage{r.Count, value, r.Warnings}, size}
		}
		return entries, nil
	})
	if err != nil {
		return nil, err
	}
	n := values[0].data.(sourcePage).count
	r := &renderedPages{Count: n, Text: make([]string, len(values))}
	for i, v := range values {
		page := v.data.(sourcePage)
		if page.count != n || numbers[i] < 1 || numbers[i] > n {
			return nil, errRender
		}
		r.Text[i] = page.value
		for _, w := range page.warnings {
			if !slices.Contains(r.Warnings, w) {
				r.Warnings = append(r.Warnings, w)
			}
		}
	}
	return r, nil
}

var errHandwritingOrder = errors.New("Handwriting skipped because page order needs verification. Update the tablet proxy and desktops with handwriting sync, run Index now on one desktop and let the tablet sync.")

// The signed OCR projection is one file per document, including alternate
// readings. Keep it separate from page bodies so overlapping reads reuse it.
func (m *mcpService) handwriting(ctx context.Context, s *sharedView, d *chatDocument) ([]wire.MCPOCRPage, error) {
	f := sharedFile(d, ".ocr")
	if f == nil || s.InkReset != s.inkReset {
		return nil, nil
	}
	k := cacheKey{vault: s.vault, connection: s.grant.Connection, kind: "ocr", revision: f.Hash}
	legacy := s.grant.AutoProjection != wire.MCPProjectionVersion
	if legacy {
		// An older tablet can have attached the same sparse text to a
		// different sheet order. Bind this check to the descriptor too.
		k = s.documentKey(d, "text")
		k.kind = "legacyOCR"
	}
	return cached(ctx, &m.cache, k, func(ctx context.Context) ([]wire.MCPOCRPage, int, error) {
		if legacy {
			content := sharedFile(d, ".content")
			if content == nil {
				return nil, 0, errDamaged
			}
			raw, err := m.fileBytes(ctx, s, content, 16<<20)
			if err != nil {
				return nil, 0, err
			}
			var history wire.MCPSheetHistory
			_, err = wire.MCPSheetOrder(raw, nil, sharedFile(d, ".pdf") != nil, 0, nil, &history)
			clear(raw)
			if err != nil || history.CorrectedInkOrder {
				return nil, 0, errHandwritingOrder
			}
		}
		data, err := m.fileBytes(ctx, s, f, 32<<20)
		if err != nil {
			return nil, 0, err
		}
		defer clear(data)
		var pages []wire.MCPOCRPage
		if json.Unmarshal(data, &pages) != nil || len(pages) > maxDocumentPages {
			return nil, 0, errDamaged
		}
		size := len(data) + 80*len(pages)
		last := 0
		for _, p := range pages {
			if p.Number <= last || p.Number > maxDocumentPages {
				return nil, 0, errDamaged
			}
			last = p.Number
			size += cap(p.Alternatives) * 16
		}
		return pages, size, nil
	})
}

// Both read_pages and search_content can target one projection without
// opening files from the other. An empty source preserves old clients.
func validTextSource(source string) bool {
	return source == "" || source == "all" || source == "document" || source == "handwriting"
}

// Account for all source bytes even if a request will skip some paths.
func renderBytes(d *chatDocument) int64 {
	var size int64
	for _, f := range d.Files {
		size += f.Size
	}
	return size
}

func (m *mcpService) readText(ctx context.Context, s *sharedView, d *chatDocument, numbers []int, source string) (pageText, error) {
	if !s.All || !s.Ready || d.Kind == "folder" {
		return pageText{}, errUnauthorized
	}
	if source != "handwriting" {
		return m.contentPages(ctx, s, d, numbers, source != "document")
	}
	// OCR rows can be sparse. Preserve the physical page numbers without
	// treating the last recognized page as the end of the notebook.
	rows, err := m.handwriting(ctx, s, d)
	if err != nil {
		return pageText{}, err
	}
	if len(rows) == 0 {
		return pageText{}, errors.New("no synced handwriting text is available for this document. Check get_sync_status or use source all")
	}
	count := d.PageCount
	if count < 1 || count > maxDocumentPages {
		return pageText{}, errors.New("the shared page count is unavailable. Use source all to check the original")
	}
	if rows[len(rows)-1].Number > count {
		return pageText{}, errDamaged
	}
	result := pageText{count: count, pages: rows}
	if len(rows) < count {
		result.warnings = []string{"Some pages have no synced handwriting text."}
	}
	return result, nil
}

// Only requested rows are needed for a narrow read. Never put that
// partial result in the whole-document cache.
func (m *mcpService) contentPages(ctx context.Context, s *sharedView, d *chatDocument, numbers []int, includeInk bool) (pageText, error) {
	if !s.All || !s.Ready || d.Kind == "folder" {
		return pageText{}, errUnauthorized
	}
	k := s.documentKey(d, "text")
	if !includeInk || s.InkReset != s.inkReset {
		k.kind = "clearedText"
	} else if s.grant.AutoProjection != wire.MCPProjectionVersion {
		k.kind = "legacyText"
	}
	limited := len(numbers) > 0 && (d.PageCount == 0 || len(numbers) < d.PageCount) && !isTextBook(d)
	build := func(ctx context.Context) (pageText, int, error) {
		var t pageText
		var ocr []wire.MCPOCRPage
		var ocrErr error
		if includeInk {
			ocr, ocrErr = m.handwriting(ctx, s, d)
		}
		if errors.Is(ocrErr, errHandwritingOrder) {
			t.warnings = append(t.warnings, errHandwritingOrder.Error())
		} else if ocrErr != nil {
			t.warnings = append(t.warnings, "Some handwriting OCR is unavailable. Check get_sync_status.")
		}
		var source *renderedPages
		var err error
		if limited {
			// Preserve the caller's selection order for the final response.
			if !slices.IsSorted(numbers) {
				numbers = slices.Clone(numbers)
				slices.Sort(numbers)
			}
			source, err = m.selectedText(ctx, s, d, numbers)
		} else {
			source, err = m.sourceText(ctx, s, d)
		}
		if err != nil {
			if len(ocr) == 0 || ctx.Err() != nil {
				return t, 0, err
			}
			t.warnings = append(t.warnings, "Only handwriting OCR was available. Check the document renderer for typed and PDF text.")
			source = &renderedPages{Count: d.PageCount}
		}
		t.warnings = append(t.warnings, source.Warnings...)
		n := source.Count
		if n == 0 && len(ocr) > 0 {
			n = ocr[len(ocr)-1].Number
		}
		if n < 1 || n > maxDocumentPages {
			return t, 0, errRender
		}
		if len(ocr) > 0 && ocr[len(ocr)-1].Number > n {
			return t, 0, errDamaged
		}
		t.count = n
		length := n
		if limited {
			length = len(numbers)
		}
		t.pages = make([]wire.MCPOCRPage, length)
		for i := range t.pages {
			row := &t.pages[i]
			row.Number = i + 1
			if limited {
				row.Number = numbers[i]
				if row.Number < 1 || row.Number > n {
					return t, 0, errRender
				}
			}
			if i < len(source.Text) {
				row.Text = source.Text[i]
			}
			if ink := textRow(ocr, row.Number); ink != nil {
				if row.Text == "" {
					row.Text = ink.Text
				} else if ink.Text != "" && row.Text != ink.Text {
					// Keep handwriting separate from a printed or typed paragraph.
					row.Text += "\n\n" + ink.Text
				}
				row.Alternatives = ink.Alternatives
				row.Confidence = ink.Confidence
			}
		}
		if includeInk && len(ocr) == 0 && ocrErr == nil && !isTextBook(d) && slices.ContainsFunc(d.Files, func(f wire.MCPFile) bool { return strings.HasSuffix(f.Path, ".rm") }) {
			t.warnings = append(t.warnings, "Some documents have no synced handwriting OCR. Only typed or embedded text is searchable there.")
		}
		if limited || !includeInk || err != nil || ocrErr != nil || source.Truncated {
			return t, 0, nil
		}
		size := 256 + 80*n
		for _, p := range t.pages {
			size += len(p.Text) + cap(p.Alternatives)*16
			for _, alt := range p.Alternatives {
				size += len(alt)
			}
		}
		return t, size, nil
	}
	if !limited && includeInk {
		return cached(ctx, &m.cache, k, build)
	}
	if limited && includeInk {
		if v, ok := m.cache.lookup(k); ok {
			if t := v.data.(pageText); len(t.warnings) == 0 {
				return t, nil
			}
		}
	}
	t, _, err := build(ctx)
	return t, err
}

func (s *sharedView) document(id string) (*chatDocument, error) {
	d := s.item(id)
	if d == nil || d.Kind == "folder" {
		return nil, errors.New("choose a document ID from search_library or search_content")
	}
	if s.All && !s.Ready {
		return nil, errors.New("only the catalog has synced. Connect the updated tablet once to prepare documents and check get_sync_status")
	}
	if !s.hasReadablePages(d) {
		if !s.All {
			return nil, errors.New("no saved pages for this document. Change the selection in rmcsv")
		}
		return nil, errors.New("no readable shared pages for this document. Check get_sync_status")
	}
	return d, nil
}

func selectedImages(d *chatDocument, numbers []int) ([]chatPage, error) {
	available := make(map[int]chatPage, len(d.Pages))
	for _, p := range d.Pages {
		available[p.Number] = p
	}
	pages := make([]chatPage, len(numbers))
	for i, n := range numbers {
		p, ok := available[n]
		if !ok {
			return nil, errors.New("choose only shared_pages from search_library or change the selection in rmcsv")
		}
		pages[i] = p
	}
	return pages, nil
}

type pageInput struct {
	Source       string `json:"source,omitempty" jsonschema:"Text source for mode ocr or both: all (default), handwriting for synced handwriting only, or document for typed and embedded text only. Images still show the whole sheet."`
	Cursor       string `json:"cursor,omitempty" jsonschema:"In mode ocr, pass next_cursor with the original id and page selection to continue a long reply."`
	TextBytes    int    `json:"max_text_bytes,omitempty" jsonschema:"In mode ocr, limit labeled text to 256–131072 UTF-8 bytes. The default is 131072. Longer selections return next_cursor."`
	Revision     string `json:"revision,omitempty" jsonschema:"Optional expected page revision from get_document_info or search_content revisions[id]. Rejects changed pages."`
	ContextPages int    `json:"context_pages,omitempty" jsonschema:"Include up to this many neighbors on either side of each selected page, 0-10. Overlaps appear once. Requires all-document sharing."`
	ID           string `json:"id" jsonschema:"Document ID returned by search_library or search_content."`
	Pages        []int  `json:"pages,omitempty" jsonschema:"Distinct one-based pages in desired order. Use shared_pages for a selected-page connection."`
	PageRange    string `json:"page_range,omitempty" jsonschema:"Instead of pages, use a range like 2-8,12,15-16 or all."`
	Mode         string `json:"mode,omitempty" jsonschema:"image (default), ocr for recognized and embedded text only, or both."`
	Width        int    `json:"width,omitempty" jsonschema:"Target image width in pixels from 128 to 3072, default 1440. Aspect ratio is preserved. Selected-page snapshots retain their saved resolution."`
}

const maxReadText = 128 << 10

type textPosition struct{ index, offset int }

func (pos textPosition) cursor(s *sharedView, in pageInput) string {
	// The offset is a byte boundary in this precise selection and projection.
	// It must not slide onto another page when the tablet reorders a notebook.
	reset := s.inkReset
	if in.Source == "document" {
		reset = ""
	}
	key := fmt.Sprintf("%s/%s/%s/%s/%s/%v/%s/%d/%d/%d", s.grant.Connection, s.grant.SnapshotID, reset, in.Source, in.ID, in.Pages, in.PageRange, in.ContextPages, pos.index, pos.offset)
	return fmt.Sprintf("%d.%d.%s", pos.index, pos.offset, tokenHash(key)[:24])
}

var errTextCursor = errors.New("invalid text cursor or changed selection. Restart read_pages in mode ocr")

func (in pageInput) position(s *sharedView) (textPosition, error) {
	var pos textPosition
	if in.Cursor != "" {
		_, err := fmt.Sscanf(in.Cursor, "%d.%d.", &pos.index, &pos.offset)
		if err != nil || pos.index < 0 || pos.index >= maxDocumentPages || pos.offset < 0 || pos.cursor(s, in) != in.Cursor {
			return textPosition{}, errTextCursor
		}
	}
	return pos, nil
}

// Keep short replies and page order unchanged. Stop between pages where
// possible, splitting inside a page only when it exceeds a whole response.
func (pos textPosition) appendText(result *mcp.CallToolResult, s *sharedView, in pageInput, numbers []int, texts pageText) error {
	if pos.index >= len(numbers) {
		return errTextCursor
	}
	limit := in.TextBytes
	if limit == 0 {
		limit = maxReadText
	}
	remaining := limit
	for pos.index < len(numbers) {
		n := numbers[pos.index]
		if n < 1 || n > texts.count {
			return errRender
		}
		text := texts.label(n)
		if pos.offset >= len(text) || !utf8.RuneStart(text[pos.offset]) {
			return errTextCursor
		}
		label := fmt.Sprintf("Page %d\n", n)
		text = text[pos.offset:]
		take := len(text)
		if take+len(label) > remaining {
			if remaining != limit {
				break
			}
			take = remaining - len(label)
			for !utf8.RuneStart(text[take]) {
				take--
			}
		}
		result.Content = append(result.Content, &mcp.TextContent{Text: label + text[:take]})
		remaining -= len(label) + take
		if take < len(text) {
			pos.offset += take
			break
		}
		pos.index++
		pos.offset = 0
	}
	if pos.index < len(numbers) {
		next := pos.cursor(s, in)
		page := numbers[pos.index]
		result.StructuredContent = map[string]any{"next_cursor": next, "next_page": page}
		result.Content = append(result.Content, &mcp.TextContent{Text: fmt.Sprintf("More text on page %d. Repeat read_pages with the same selection and cursor %s", page, next)})
	}
	return nil
}

func (m *mcpService) readPages(ctx context.Context, req *mcp.CallToolRequest, in pageInput) (*mcp.CallToolResult, any, error) {
	if in.Width == 0 {
		in.Width = 1440
	}
	if in.Mode == "" {
		in.Mode = "image"
	}
	if in.Width < 128 || in.Width > 3072 || !slices.Contains([]string{"image", "ocr", "both", "combined"}, in.Mode) {
		return nil, nil, errors.New("choose mode image, ocr or both and width 128 to 3072")
	}
	if in.Source == "all" {
		in.Source = ""
	}
	if !validTextSource(in.Source) || (in.Source != "" && in.Mode == "image") {
		return nil, nil, errors.New("use source all, handwriting or document with mode ocr or both")
	}
	if (in.TextBytes != 0 || in.Cursor != "") && (in.Mode != "ocr" || len(in.Cursor) > 64 || in.TextBytes != 0 && (in.TextBytes < 256 || in.TextBytes > maxReadText)) {
		return nil, nil, errors.New("use cursor and max_text_bytes (256–131072) only with mode ocr")
	}
	if len(in.Pages) == 0 && strings.TrimSpace(in.PageRange) == "" && in.Mode != "ocr" {
		return nil, nil, errors.New("specify pages or page_range, or use export_pdf for a whole document")
	}
	s, err := m.sharedView(ctx, req, false)
	if err != nil {
		return nil, nil, err
	}
	doc, err := s.document(in.ID)
	if err != nil {
		return nil, nil, err
	}
	if err := s.checkRevision(doc, in.Revision); err != nil {
		return nil, nil, err
	}
	textBook := isTextBook(doc)
	count := doc.PageCount
	if textBook {
		count = 0
	}
	numbers, err := selectedNumbers(in.Pages, in.PageRange, count)
	if err != nil {
		return nil, nil, err
	}
	if in.ContextPages != 0 {
		numbers, err = m.withContext(ctx, s, doc, numbers, count, in.ContextPages)
		if err != nil {
			return nil, nil, err
		}
		in.Pages, in.PageRange = numbers, ""
	}
	wantImages := in.Mode != "ocr" && !textBook
	wantText := in.Mode != "image" || textBook
	if wantImages && len(numbers) > 48 {
		return nil, nil, errors.New("choose up to 48 images, use mode ocr, or use export_pdf for larger selections")
	}
	result := &mcp.CallToolResult{}
	addText := func(t string) { result.Content = append(result.Content, &mcp.TextContent{Text: t}) }
	addImage := func(b []byte) {
		result.Content = append(result.Content, &mcp.ImageContent{MIMEType: "image/jpeg", Data: b})
	}
	if !s.All {
		if in.Mode == "ocr" || in.Source != "" {
			return nil, nil, errors.New("selected-page shares have saved images only. Use mode image")
		}
		if len(numbers) == 0 {
			return nil, nil, errors.New("specify the shared page numbers")
		}
		pages, err := selectedImages(doc, numbers)
		if err != nil {
			return nil, nil, err
		}
		for i, page := range pages {
			captured := page.Captured
			if captured == 0 {
				captured = s.Created
			}
			label := fmt.Sprintf("Page %d of %d in %q. Image captured %s. Catalog shared %s.", page.Number, doc.PageCount, doc.Title, isoTime(captured), isoTime(s.Created))
			if page.Preview {
				label += " This saved preview may omit details."
			}
			if captured < s.Created || !s.current {
				label += " The image may predate recent edits."
			}
			if wantText {
				label += " Selected page images have no synced OCR."
			}
			if i == 0 {
				label += " For a PDF use export_pdf with these page numbers. Only saved images are shared."
			}
			addText(label)
			addImage(page.JPEG)
		}
	} else {
		var texts pageText
		var images []pageImage
		var warnings []string
		pos, err := in.position(s)
		if err != nil {
			return nil, nil, err
		}
		remaining := numbers
		if len(remaining) > 0 {
			if pos.index >= len(remaining) {
				return nil, nil, errTextCursor
			}
			remaining = remaining[pos.index:]
		}
		// Use the existing per-page caches and shared worker limit. Large
		// originals stay sequential so a combined read need not hold two
		// extra copies of a large PDF in memory simultaneously.
		var imageErr error
		loadImages := func() { images, imageErr = m.images(ctx, s, doc, numbers, in.Width) }
		parallel := wantImages && wantText && in.Source != "handwriting" && count > 0 && len(numbers) > 0 && renderBytes(doc) <= 16<<20
		var work sync.WaitGroup
		if parallel {
			work.Go(loadImages)
		}
		if wantText {
			texts, err = m.readText(ctx, s, doc, remaining, in.Source)
			warnings = slices.Clone(texts.warnings)
			work.Wait()
			if err != nil {
				return nil, nil, err
			}
			if parallel && count != texts.count {
				return nil, nil, errRender
			}
			count = texts.count
			numbers, err = selectedNumbers(in.Pages, in.PageRange, count)
			if err != nil {
				return nil, nil, err
			}
		}
		if wantImages {
			if len(numbers) < 1 || len(numbers) > 48 {
				return nil, nil, errors.New("specify 1–48 image page numbers or use export_pdf")
			}
			if !parallel {
				loadImages()
			}
			if imageErr != nil {
				return nil, nil, imageErr
			}
			count = images[0].n
			reduced := false
			for _, im := range images {
				reduced = reduced || im.reducedAt > 0
				for _, w := range im.warnings {
					if !slices.Contains(warnings, w) {
						warnings = append(warnings, w)
					}
				}
			}
			if reduced {
				warnings = append(warnings, "Preview quality was reduced to fit the image limits.")
			}
		}
		header := fmt.Sprintf("%q · %d pages · synced %s.", doc.Title, count, isoTime(s.Created))
		if wantImages {
			// Preserve the exact order, including expanded context pages. Never
			// issue a bearer download link just because someone viewed a page.
			header += fmt.Sprintf(" JPEG previews only. For a PDF call export_pdf with the same id, page_range %q and revision %q. Never assemble previews into a PDF.", pageRanges(numbers), s.pageRevision(doc))
		}
		if !s.current {
			header += " A newer tablet revision is pending."
		}
		if len(warnings) > 0 {
			header += " " + strings.Join(warnings, " ")
		}
		addText(header)
		if !wantImages {
			if err := pos.appendText(result, s, in, numbers, texts); err != nil {
				return nil, nil, err
			}
			if err := m.authorizeView(s); err != nil {
				return nil, nil, err
			}
			return result, nil, nil
		}
		size := 0
		for i, n := range numbers {
			label := fmt.Sprintf("Page %d", n)
			if wantText {
				if n > texts.count {
					return nil, nil, errRender
				}
				value := texts.label(n)
				size += len(value) + len(label) + 2
				if size > maxReadText {
					return nil, nil, errors.New("combined text exceeds 128 KiB. Narrow page_range or use mode ocr for a paginated reply")
				}
				label += "\n" + value
			}
			addText(label)
			addImage(images[i].jpeg)
		}
	}
	if err = m.authorizeView(s); err != nil {
		return nil, nil, err
	}
	return result, nil, nil
}
