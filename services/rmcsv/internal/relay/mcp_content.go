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

func sharedFile(d *chatDocument, suffix string) *wire.MCPFile {
	for i := range d.Files {
		if d.Files[i].Path == d.ID+suffix {
			return &d.Files[i]
		}
	}
	return nil
}
func isTextBook(d *chatDocument) bool {
	return sharedFile(d, ".epub") != nil && sharedFile(d, ".pdf") == nil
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

type pageText struct {
	pages    []wire.MCPOCRPage
	warnings []string
}

// This projection is transient. No plaintext index or parser inputs are persisted.
// Keep PDF/typed text separate so an OCR-only sync need not parse the PDF again.
func (m *mcpService) sourceText(ctx context.Context, s *sharedView, d *chatDocument) (*renderedPages, error) {
	return cached(ctx, &m.cache, s.documentKey(d, "sourceText"), func() (*renderedPages, int, error) {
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
			r, err = m.renderDocument(ctx, s, d, "text", nil, 0)
			if err != nil {
				return nil, 0, err
			}
		}
		size := 256 + 16*len(r.Text)
		for _, t := range r.Text {
			size += len(t)
		}
		return r, size, nil
	})
}

func (m *mcpService) contentPages(ctx context.Context, s *sharedView, d *chatDocument) ([]wire.MCPOCRPage, []string, error) {
	if !s.All || !s.Ready || d.Kind == "folder" {
		return nil, nil, errUnauthorized
	}
	k := s.documentKey(d, "text")
	ink := sharedFile(d, ".ocr")
	if ink != nil && s.InkReset != s.inkReset {
		ink = nil
		k.kind = "clearedText"
	}
	result, err := cached(ctx, &m.cache, k, func() (pageText, int, error) {
		var t pageText
		size := 256
		var ocr []wire.MCPOCRPage
		if ink != nil {
			data, err := m.fileBytes(ctx, s, ink, 32<<20)
			if err != nil || json.Unmarshal(data, &ocr) != nil || len(ocr) > maxDocumentPages {
				t.warnings = append(t.warnings, "Some handwriting OCR is unavailable. Check get_sync_status.")
				ocr = nil
			}
			size += len(data) * 2
			clear(data)
		}
		source, err := m.sourceText(ctx, s, d)
		if err != nil {
			if len(ocr) == 0 {
				return t, 0, err
			}
			t.warnings = append(t.warnings, "Only handwriting OCR was available. Check the document renderer for typed and PDF text.")
			source = &renderedPages{Count: d.PageCount}
		}
		t.warnings = append(t.warnings, source.Warnings...)
		n := source.Count
		if n == 0 {
			for _, p := range ocr {
				n = max(n, p.Number)
			}
		}
		if n < 1 || n > maxDocumentPages {
			return t, 0, errRender
		}
		t.pages = make([]wire.MCPOCRPage, n)
		for i := range t.pages {
			t.pages[i].Number = i + 1
			if i < len(source.Text) {
				t.pages[i].Text = source.Text[i]
			}
		}
		if len(ocr) == 0 && !isTextBook(d) {
			t.warnings = append(t.warnings, "Some documents have no synced handwriting OCR. Only typed or embedded text is searchable there.")
		}
		for _, p := range ocr {
			if p.Number < 1 || p.Number > n {
				return t, 0, errDamaged
			}
			dst := &t.pages[p.Number-1]
			if dst.Text == "" {
				dst.Text = p.Text
			} else if p.Text != "" && dst.Text != p.Text {
				dst.Text += "\n" + p.Text
			}
			dst.Alternatives = p.Alternatives
			dst.Confidence = p.Confidence
		}
		for _, p := range t.pages {
			size += len(p.Text) + 80
		}
		if err != nil {
			size = 0
		}
		return t, size, nil
	})
	return result.pages, result.warnings, err
}

func (s *sharedView) document(id string) (*chatDocument, error) {
	d := s.item(id)
	if d == nil || d.Kind == "folder" {
		return nil, errors.New("choose a document ID from search_library or search_content")
	}
	if s.All && !s.Ready {
		return nil, errors.New("only the catalog has synced. Connect the updated tablet once to prepare documents and check get_sync_status")
	}
	if s.All && len(d.Files) == 0 {
		return nil, errors.New("no shared files for this document. Check get_sync_status")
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
	ID        string `json:"id" jsonschema:"Document ID returned by search_library or search_content."`
	Pages     []int  `json:"pages,omitempty" jsonschema:"Distinct one-based pages in desired order. Use shared_pages for a selected-page connection."`
	PageRange string `json:"page_range,omitempty" jsonschema:"Instead of pages, use a range like 2-8,12,15-16 or all."`
	Mode      string `json:"mode,omitempty" jsonschema:"image (default), ocr for recognized and embedded text only, or both."`
	Width     int    `json:"width,omitempty" jsonschema:"Target image width in pixels from 128 to 3072, default 1440. Aspect ratio is preserved. Selected-page snapshots retain their saved resolution."`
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
	textBook := isTextBook(doc)
	count := doc.PageCount
	if textBook {
		count = 0
	}
	numbers, err := selectedNumbers(in.Pages, in.PageRange, count)
	if err != nil {
		return nil, nil, err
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
		if in.Mode == "ocr" {
			return nil, nil, errors.New("selected-page shares have saved images only. Use mode image")
		}
		if len(numbers) == 0 {
			return nil, nil, errors.New("specify the shared page numbers")
		}
		pages, err := selectedImages(doc, numbers)
		if err != nil {
			return nil, nil, err
		}
		for _, page := range pages {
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
			addText(label)
			addImage(page.JPEG)
		}
	} else {
		var texts []wire.MCPOCRPage
		var images []pageImage
		var warnings []string
		if wantText {
			texts, warnings, err = m.contentPages(ctx, s, doc)
			if err != nil {
				return nil, nil, err
			}
			count = len(texts)
			numbers, err = selectedNumbers(in.Pages, in.PageRange, count)
			if err != nil {
				return nil, nil, err
			}
		}
		if wantImages {
			if len(numbers) < 1 || len(numbers) > 48 {
				return nil, nil, errors.New("specify 1–48 image page numbers or use export_pdf")
			}
			images, err = m.images(ctx, s, doc, numbers, in.Width)
			if err != nil {
				return nil, nil, err
			}
			count = images[0].n
			for _, im := range images {
				for _, w := range im.warnings {
					if !slices.Contains(warnings, w) {
						warnings = append(warnings, w)
					}
				}
			}
		}
		header := fmt.Sprintf("%q · %d pages · synced %s", doc.Title, count, isoTime(s.Created))
		if !s.current {
			header += ". A newer tablet revision is pending."
		}
		if len(warnings) > 0 {
			header += " " + strings.Join(warnings, " ")
		}
		addText(header)
		size := 0
		for i, n := range numbers {
			label := fmt.Sprintf("Page %d", n)
			if wantText {
				if n > len(texts) {
					return nil, nil, errRender
				}
				value := texts[n-1].Text
				if value == "" {
					value = "[no indexed text]"
				}
				size += len(value) + len(label) + 2
				if size > 128<<10 {
					return nil, nil, errors.New("text exceeds 128 KiB. Narrow page_range or use search_content")
				}
				label += "\n" + value
			}
			addText(label)
			if wantImages {
				addImage(images[i].jpeg)
			}
		}
	}
	if err = m.authorizeView(s); err != nil {
		return nil, nil, err
	}
	return result, nil, nil
}
