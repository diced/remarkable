package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"rmcsv/internal/wire"
)

type exportInput struct {
	ID        string `json:"id" jsonschema:"Document ID from search_content or search_library."`
	Pages     []int  `json:"pages,omitempty" jsonschema:"Ordered one-based page numbers. Omit both selections for the entire document."`
	PageRange string `json:"page_range,omitempty" jsonschema:"Instead of pages, specify ranges like 2-8,12,20-21."`
	Delivery  string `json:"delivery,omitempty" jsonschema:"link (default, anyone with the temporary URL can download) or inline (embedded MCP PDF resource)."`
}

// Pin a bounded number of recent exports so image-cache churn does not
// immediately invalidate returned links. Only a digest of the ticket is kept.
// The file data is shared with the render cache, never written to disk.
type exportLink struct {
	vault, connection, snapshot, name string
	expires                           time.Time
	data                              []byte
}
type exportStore struct {
	mu    sync.Mutex
	links map[string]exportLink
	used  int
}

const linkTTL = 5 * time.Minute

func (e *exportStore) remove(id string) {
	e.used -= len(e.links[id].data)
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
}
func (e *exportStore) issue(l exportLink) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.links == nil {
		e.links = make(map[string]exportLink)
	}
	for len(e.links) >= 128 || e.used+len(l.data) > 128<<20 {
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
	e.links[digest] = l
	e.used += len(l.data)
	time.AfterFunc(linkTTL, func() { e.mu.Lock(); defer e.mu.Unlock(); e.remove(digest) })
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
	http.ServeContent(w, r, l.name, time.Time{}, bytes.NewReader(l.data))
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

func (m *mcpService) exportPDF(ctx context.Context, req *mcp.CallToolRequest, in exportInput) (*mcp.CallToolResult, any, error) {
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
	if isTextBook(d) {
		return nil, nil, errors.New("this EPUB has no paginated PDF yet. Use read_pages for text sections")
	}
	var pages []int
	if len(in.Pages) > 0 || in.PageRange != "" || !s.All {
		pages, err = selectedNumbers(in.Pages, in.PageRange, d.PageCount)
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
	k.revision = tokenHash(k.revision + fmt.Sprint(pages))
	r, err := cached(ctx, &m.cache, k, func() (*renderedPages, int, error) {
		var pdf *renderedPages
		var err error
		if s.All {
			pdf, err = m.renderDocument(ctx, s, d, "pdf", pages, 0)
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
	})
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
	msg := fmt.Sprintf("PDF · %d pages · %d bytes.", n, len(r.PDF))
	if !s.current {
		msg += " A newer tablet revision is pending."
	}
	if !s.All {
		msg += " Saved page images only, which may predate recent edits."
	}
	if len(r.Warnings) > 0 {
		msg += " " + strings.Join(r.Warnings, " ")
	}
	var resource mcp.Content
	if in.Delivery == "inline" {
		resource = &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "rmcsv://export/" + k.revision + ".pdf", MIMEType: "application/pdf", Blob: r.PDF}}
	} else {
		ticket := m.exports.issue(exportLink{vault: s.vault, connection: s.grant.Connection, snapshot: s.grant.SnapshotID, name: name, data: r.PDF})
		uri := m.resource() + "/exports/" + ticket + ".pdf"
		msg += " [Download PDF](" + uri + "). Anyone with this link can download for up to five minutes."
		resource = &mcp.ResourceLink{URI: uri, Name: name, MIMEType: "application/pdf", Size: new(int64(len(r.PDF)))}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: msg}, resource}}, nil, nil
}
