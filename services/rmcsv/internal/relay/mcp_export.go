package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"rmcsv/internal/wire"
)

type exportInput struct {
	Revision      string `json:"revision,omitempty" jsonschema:"Optional expected page revision from get_document_info or search_content revisions[id]. Rejects changed pages."`
	ContextPages  int    `json:"context_pages,omitempty" jsonschema:"Include up to this many neighbors on either side of each selected page, 0-10. Overlaps appear once. Requires all-document sharing."`
	AnnotatedOnly bool   `json:"annotated_only,omitempty" jsonschema:"Only export pages containing ink, highlights, captures, typed notes or embedded PDF markup. Requires all-document sharing. Omit context_pages."`
	ID            string `json:"id" jsonschema:"Document ID from search_content or search_library."`
	Pages         []int  `json:"pages,omitempty" jsonschema:"Ordered one-based page numbers. Omit both selections for the entire document."`
	PageRange     string `json:"page_range,omitempty" jsonschema:"Instead of pages, specify ranges like 2-8,12,20-21."`
	Delivery      string `json:"delivery,omitempty" jsonschema:"link (default, anyone with the temporary URL can download) or inline (embedded MCP PDF resource)."`
	FileName      string `json:"file_name,omitempty" jsonschema:"Optional download name for this excerpt. Does not rename the notebook or change the PDF."`
}

// Clients that consume only structured results still get the original file
// link. Inline delivery never creates a second, unauthenticated download.
type exportResult struct {
	DownloadURL    string   `json:"download_url,omitempty" jsonschema:"Return this PDF link unchanged. Anyone with the URL can download for up to five minutes."`
	FileName       string   `json:"file_name"`
	PageCount      int      `json:"page_count"`
	Bytes          int      `json:"bytes"`
	Revision       string   `json:"revision" jsonschema:"Reuse with the same selection to renew an expired link."`
	Source         string   `json:"source" jsonschema:"synced_document or saved_images"`
	CatalogCurrent bool     `json:"catalog_current"`
	Warnings       []string `json:"warnings,omitempty"`
}

// Pin a bounded number of recent exports so image-cache churn does not
// immediately invalidate returned links. Only a digest of the ticket is kept.
// The file data is shared with the render cache, never written to disk.
type exportLink struct {
	vault, connection, snapshot, name string
	expires                           time.Time
	pdf                               *renderedPages
}
type exportStore struct {
	mu     sync.Mutex
	links  map[string]exportLink
	pins   map[*renderedPages]int
	used   int
	expiry *time.Timer
}

const linkTTL = 5 * time.Minute

func (e *exportStore) remove(id string) {
	pdf := e.links[id].pdf
	e.pins[pdf]--
	if e.pins[pdf] == 0 {
		delete(e.pins, pdf)
		e.used -= len(pdf.PDF)
	}
	delete(e.links, id)
}
func (e *exportStore) forget(vault string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, l := range e.links {
		if l.vault == vault {
			e.remove(k)
		}
	}
	if len(e.links) == 0 && e.expiry != nil && e.expiry.Stop() {
		e.expiry = nil
	}
}

// A burst of repeated exports can evict thousands of tickets in five
// minutes. Schedule only the next expiry, even when the oldest link is
// evicted early. The download handler always checks the exact expiry.
func (e *exportStore) expire() {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	var next time.Time
	for id, l := range e.links {
		if !l.expires.After(now) {
			e.remove(id)
		} else if next.IsZero() || l.expires.Before(next) {
			next = l.expires
		}
	}
	if next.IsZero() {
		e.expiry = nil
	} else {
		e.expiry.Reset(time.Until(next))
	}
}

func (e *exportStore) issue(l exportLink) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.links == nil {
		e.links = make(map[string]exportLink)
		e.pins = make(map[*renderedPages]int)
	}
	// A cache hit pins the same immutable rendering. Count its bytes once,
	// even if we evict the previous ticket while issuing this one.
	e.pins[l.pdf]++
	if e.pins[l.pdf] == 1 {
		e.used += len(l.pdf.PDF)
	}
	for len(e.links) >= 128 || e.used > 128<<20 {
		var oldest string
		for id, prev := range e.links {
			if oldest == "" || prev.expires.Before(e.links[oldest].expires) {
				oldest = id
			}
		}
		e.remove(oldest)
	}
	ticket := randomID()
	digest := tokenHash(ticket)
	l.expires = time.Now().Add(linkTTL)
	if e.expiry == nil {
		e.expiry = time.AfterFunc(linkTTL, e.expire)
	}
	e.links[digest] = l
	return ticket
}

func (m *mcpService) downloadPDF(w http.ResponseWriter, r *http.Request) {
	ticket := strings.TrimSuffix(strings.TrimPrefix(r.URL.EscapedPath(), "/mcp/exports/"), ".pdf")
	if (r.Method != "GET" && r.Method != "HEAD") || !wire.ValidID(ticket) {
		http.NotFound(w, r)
		return
	}
	m.exports.mu.Lock()
	l, ok := m.exports.links[tokenHash(ticket)]
	m.exports.mu.Unlock()
	if !ok || !l.expires.After(time.Now()) {
		http.NotFound(w, r)
		return
	}
	mu := m.store.stripe(l.vault)
	mu.Lock()
	g, err := m.loadGrant(l.vault)
	mu.Unlock()
	if err != nil || !g.shared() || g.Connection != l.connection || g.SnapshotID != l.snapshot || !g.AccessUntil.After(time.Now()) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": l.name}))
	http.ServeContent(w, r, l.name, time.Time{}, bytes.NewReader(l.pdf.PDF))
}

func exportName(title string) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) || strings.ContainsRune("/\\:*?\"<>|", r) {
			return '_'
		}
		return r
	}, title)
	name = strings.Trim(name, " .")
	if strings.HasSuffix(strings.ToLower(name), ".pdf") {
		name = name[:len(name)-4]
	}
	if name == "" {
		name = "reMarkable"
	}
	if chars := []rune(name); len(chars) > 120 {
		name = string(chars[:120])
	}
	return name + ".pdf"
}

func (m *mcpService) exportPDF(ctx context.Context, req *mcp.CallToolRequest, in exportInput) (*mcp.CallToolResult, *exportResult, error) {
	if in.Delivery != "" && in.Delivery != "link" && in.Delivery != "inline" {
		return nil, nil, errors.New("choose delivery link or inline")
	}
	s, err := m.sharedView(ctx, req, false)
	if err != nil {
		return nil, nil, err
	}
	d, err := s.document(in.ID)
	if err != nil {
		return nil, nil, err
	}
	if err := s.checkRevision(d, in.Revision); err != nil {
		return nil, nil, err
	}
	if isTextBook(d) {
		return nil, nil, errors.New("this EPUB has no paginated PDF yet. Use read_pages for text sections")
	}
	var pages []int
	span := strings.TrimSpace(in.PageRange)
	whole := span == "" || (span == "all" && in.ContextPages == 0)
	if len(in.Pages) > 0 || !whole || !s.All {
		pages, err = selectedNumbers(in.Pages, in.PageRange, d.PageCount)
		if err != nil {
			return nil, nil, err
		}
	}
	if in.AnnotatedOnly {
		if in.ContextPages != 0 {
			return nil, nil, errors.New("choose annotated_only or context_pages, not both")
		}
		info, err := m.inspectDocument(ctx, s, d, pages)
		if err != nil {
			return nil, nil, err
		}
		pages, err = info.markedPages()
		if err != nil {
			return nil, nil, err
		}
	} else if in.ContextPages != 0 {
		pages, err = m.withContext(ctx, s, d, pages, d.PageCount, in.ContextPages)
		if err != nil {
			return nil, nil, err
		}
	}
	var saved []chatPage
	if !s.All {
		if len(pages) == 0 {
			return nil, nil, errors.New("select shared page numbers explicitly")
		}
		saved, err = selectedImages(d, pages)
		if err != nil {
			return nil, nil, err
		}
	}
	k := s.documentKey(d, "pdf")
	build := func(ctx context.Context) (*renderedPages, int, error) {
		var pdf *renderedPages
		var err error
		if s.All {
			pdf, err = m.renderDocument(ctx, s, d, renderInput{Action: "pdf", Pages: pages})
		} else {
			input := renderInput{ID: d.ID, Action: "pdf"}
			for i, p := range saved {
				input.Files = append(input.Files, renderFile{d.ID + "/" + strconv.Itoa(i+1) + ".jpg", int64(len(p.JPEG))})
			}
			pdf, err = m.invokeRenderer(ctx, input, func(_ context.Context, w io.Writer) error {
				for _, p := range saved {
					if _, err := w.Write(p.JPEG); err != nil {
						return err
					}
				}
				return nil
			})
		}
		if err != nil {
			return nil, 0, err
		}
		return pdf, len(pdf.PDF) + 512, nil
	}
	var r *renderedPages
	if s.All && len(pages) > 0 && pages[0] == 1 && pages[len(pages)-1] == len(pages) && slices.IsSorted(pages) {
		// A cached whole book proves its actual length. Never widen an
		// explicit range on a catalog count alone, or reorder a selection.
		full := k.withPages(nil)
		v, _ := m.cache.lookup(full)
		if book, ok := v.data.(*renderedPages); ok && book.Count == len(pages) {
			r, k = book, full
		}
	}
	if r == nil {
		k = k.withPages(pages)
		r, err = cached(ctx, &m.cache, k, build)
	}
	if err != nil {
		return nil, nil, err
	}
	if err = m.authorizeView(s); err != nil {
		return nil, nil, err
	}
	n := len(pages)
	if n == 0 {
		n = r.Count
	}
	name := exportName(d.Title)
	if strings.TrimSpace(in.FileName) != "" {
		name = exportName(in.FileName)
	}
	out := &exportResult{
		FileName: name, PageCount: n, Bytes: len(r.PDF), Revision: s.pageRevision(d),
		Source: "synced_document", CatalogCurrent: s.current, Warnings: r.Warnings,
	}
	msg := fmt.Sprintf("PDF · %d pages · %d bytes.", n, len(r.PDF))
	if len(pages) > 0 {
		msg += " Source pages " + searchClip(pageRanges(pages), 256) + "."
	}
	if !s.current {
		msg += " A newer tablet revision is pending."
	}
	if !s.All {
		out.Source = "saved_images"
		msg += " Saved page images only, which may predate recent edits."
	}
	if len(r.Warnings) > 0 {
		msg += " " + strings.Join(r.Warnings, " ")
	}
	var resource mcp.Content
	if in.Delivery == "inline" {
		msg += " Save the embedded PDF bytes unchanged."
		resource = &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "rmcsv://export/" + k.revision + ".pdf", MIMEType: "application/pdf", Blob: r.PDF}}
	} else {
		ticket := m.exports.issue(exportLink{vault: s.vault, connection: s.grant.Connection, snapshot: s.grant.SnapshotID, name: name, pdf: r})
		uri := m.resource() + "/exports/" + ticket + ".pdf"
		out.DownloadURL = uri
		msg += " [Download PDF](" + uri + "). Return this link unchanged. Anyone with it can download for up to five minutes."
		resource = &mcp.ResourceLink{URI: uri, Name: name, MIMEType: "application/pdf", Size: new(int64(len(r.PDF)))}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: msg}, resource}}, out, nil
}
