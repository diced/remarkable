package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"rmcsv/internal/wire"
)

var errRender = errors.New("could not render those pages. Check the page numbers and the server's page renderer")

// Each process sees only the requested documents, via stdin. Never pass
// OAuth credentials, object addresses or keys to the document parser.
type renderFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}
type renderInput struct {
	Books     []renderInput `json:"books,omitempty"`
	BatchSize int           `json:"batchSize,omitempty"`
	Binary    bool          `json:"binary,omitempty"`
	ID        string        `json:"id"`
	Pages     []int         `json:"pages,omitempty"`
	Action    string        `json:"action"`
	Width     int           `json:"width,omitempty"`
	Paths     []string      `json:"paths,omitempty"`
	Files     []renderFile  `json:"files"`
}
type renderedPages struct {
	Books        []*renderedPages `json:"books,omitempty"`
	pageWarnings [][]string
	reduced      []bool
	Truncated    bool           `json:"truncated,omitempty"`
	Resume       int            `json:"resume,omitempty"`
	Details      []sheetDetail  `json:"details,omitempty"`
	Outline      []pageBookmark `json:"outline,omitempty"`
	Count        int            `json:"count"`
	PDF          []byte         `json:"pdf"`
	Text         []string       `json:"text"`
	Images       [][]byte       `json:"images"`
	Warnings     []string       `json:"warnings"`
}

type renderOutput struct {
	bytes.Buffer
	limit int
}

func (out *renderOutput) Write(b []byte) (int, error) {
	if out.Len()+len(b) > max(5<<20, out.limit) {
		return 0, errRender
	}
	return out.Buffer.Write(b)
}

func (m *mcpService) writeSharedFile(ctx context.Context, s *sharedView, f wire.MCPFile, w io.Writer) error {
	if f.Size < 0 {
		return errDamaged
	}
	box, aad, err := wire.MCPFileBox(s.vault, s.grant.Connection, s.grant.capability, f.Hash)
	if err != nil {
		return err
	}
	sum := sha256.New()
	remaining := f.Size
	// Read and decrypt in place. A small scene only needs its own size,
	// and even the largest PDF needs a single chunk plus framing.
	buf := make([]byte, int(min(f.Size, 1<<20))+box.Overhead()+1)
	for _, id := range f.Chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := m.readPublishedMCPChunk(s, id, buf)
		if err != nil {
			return err
		}
		plain, err := box.Open(data[:0], nil, data, aad)
		if err != nil {
			clear(data)
			return err
		}
		if len(plain) != int(min(remaining, 1<<20)) {
			clear(plain)
			return errDamaged
		}
		sum.Write(plain)
		remaining -= int64(len(plain))
		n, err := w.Write(plain)
		clear(plain)
		if err != nil {
			return err
		}
		if n != len(plain) {
			return io.ErrShortWrite
		}
	}
	if remaining != 0 || hex.EncodeToString(sum.Sum(nil)) != f.Hash {
		return errDamaged
	}
	return nil
}

func rendererRoot() string {
	root := os.Getenv("RMCSV_MCP_RENDERER_DIR")
	if root == "" {
		root = "/opt/rmcsv-renderer"
	}
	return root
}

// Keys contain only shared file identities. New snapshots can reuse unchanged
// documents, and refreshing OCR alone cannot invalidate images or PDF exports.
func (s *sharedView) documentKey(d *chatDocument, kind string) cacheKey {
	k := cacheKey{vault: s.vault, connection: s.grant.Connection, kind: kind}
	withOCR := kind == "text"
	if item := s.byID[d.ID]; item != nil && item.doc == d {
		digest := &item.visual
		if withOCR {
			digest = &item.text
		}
		digest.once.Do(func() { digest.value = s.documentRevision(d, withOCR) })
		k.revision = digest.value
	} else {
		k.revision = s.documentRevision(d, withOCR)
	}
	return k
}

func (s *sharedView) documentRevision(d *chatDocument, withOCR bool) string {
	sum := sha256.New()
	sum.Write([]byte(d.ID))
	if !s.All {
		sum.Write([]byte(s.grant.SnapshotID))
	}
	// Preserve the existing digest order without two string-to-byte
	// allocations for each file in a large notebook.
	var record []byte
	for _, f := range d.Files {
		if !withOCR && f.Path == d.ID+".ocr" {
			continue
		}
		record = append(record[:0], 0)
		record = append(record, f.Path...)
		record = append(record, f.Hash...)
		sum.Write(record)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// Match the tablet's sheet order. Keep all paths in the worker manifest so
// legacy numbering and duplicate filename resolution never depend on which
// pages were selected. Only the file bodies needed by this action follow.
type renderSheet struct {
	scene, template string
	source          int64
}

func (m *mcpService) sceneOrder(ctx context.Context, s *sharedView, d *chatDocument, visual bool) []renderSheet {
	key := s.documentKey(d, "order")
	if !visual && sharedFile(d, ".pagedata") != nil {
		// Paper never determines page order. A damaged or oversized paper
		// list must not expand a narrow text read to every scene and PDF.
		if v, ok := m.cache.lookup(key); ok {
			return v.data.([]renderSheet)
		}
		key.kind = "orderWithoutPaper"
	}
	order, _ := cached(ctx, &m.cache, key, func(ctx context.Context) ([]renderSheet, int, error) {
		var raw, paper bytes.Buffer
		scenes := make(map[string]string)
		pdf := false
		for _, f := range d.Files {
			switch {
			case f.Path == d.ID+".content":
				if f.Size > 16<<20 || m.writeSharedFile(ctx, s, f, &raw) != nil {
					return nil, 0, errRender
				}
				defer clear(raw.Bytes())
			case visual && f.Path == d.ID+".pagedata":
				if f.Size > 2<<20 || m.writeSharedFile(ctx, s, f, &paper) != nil {
					return nil, 0, errRender
				}
				defer clear(paper.Bytes())
			case f.Path == d.ID+".pdf":
				pdf = true
			case strings.HasSuffix(f.Path, ".rm"):
				id := strings.TrimSuffix(path.Base(f.Path), ".rm")
				if scenes[id] != "" {
					return nil, 0, errRender
				}
				scenes[id] = f.Path
			}
		}
		templates := strings.SplitN(strings.TrimPrefix(paper.String(), "\ufeff"), "\n", maxDocumentPages+1)
		sheets, err := wire.MCPSheetOrder(raw.Bytes(), scenes, pdf, d.PageCount, templates, nil)
		if err != nil {
			return nil, 0, err
		}
		order := make([]renderSheet, len(sheets))
		size := 64 + 40*len(order)
		for i, sheet := range sheets {
			order[i] = renderSheet{scenes[sheet.ID], strings.Clone(wire.MCPTemplateStem(sheet.Template)), sheet.Source}
			size += len(order[i].scene) + len(order[i].template)
		}
		return order, size, nil
	})
	return order
}

func renderFiles(input *renderInput, files []wire.MCPFile, order []renderSheet) ([]wire.MCPFile, []wire.MCPFile, error) {
	visual := input.Action == "render" || input.Action == "pdf"
	// If native metadata is unavailable, leave validation to the worker.
	all := len(order) == 0
	scenes, paper := map[string]bool{}, map[string]bool{}
	needsPDF := all
	include := func(sheet renderSheet) {
		scenes[sheet.scene] = true
		paper[sheet.template] = true
		needsPDF = needsPDF || sheet.source != -1
	}
	if len(input.Pages) == 0 {
		for _, sheet := range order {
			include(sheet)
		}
	} else if !all {
		for _, n := range input.Pages {
			if n < 1 || n > len(order) {
				return nil, nil, errRender
			}
			include(order[n-1])
		}
	}
	var bodies, assets []wire.MCPFile
	for _, f := range files {
		keep := true
		switch path.Ext(f.Path) {
		case ".epub", ".ocr":
			continue
		case ".content":
		case ".pagedata":
			keep = visual
		case ".rm":
			keep = all || scenes[f.Path]
		case ".pdf":
			keep = needsPDF
		case ".template":
			keep = visual && (all || paper[strings.TrimSuffix(path.Base(f.Path), ".template")])
		default:
			if visual {
				assets = append(assets, f)
				continue
			}
			keep = false
		}
		if keep {
			bodies = append(bodies, f)
		} else {
			input.Paths = append(input.Paths, f.Path)
		}
	}
	return bodies, assets, nil
}

func (m *mcpService) renderDocument(ctx context.Context, s *sharedView, d *chatDocument, input renderInput) (*renderedPages, error) {
	if !s.All || !s.Ready {
		return nil, errUnauthorized
	}
	release, err := m.cache.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	input.ID = d.ID
	pages, action := input.Pages, input.Action
	var order []renderSheet
	if len(pages) > 0 && (d.PageCount == 0 || len(pages) < d.PageCount) || sharedFile(d, ".pdf") != nil {
		order = m.sceneOrder(ctx, s, d, action == "render" || action == "pdf")
	}
	files, assets, err := renderFiles(&input, d.Files, order)
	if err != nil {
		return nil, err
	}

	// Capture names occur verbatim in the scene, including cross-page
	// references. A negative byte search safely rules out an attachment.
	// Bound both prefetch memory and scanning work, falling back to streaming
	// all assets on very large selections. Never decrypt a scene twice.
	var sceneBytes int64
	for _, f := range files {
		if strings.HasSuffix(f.Path, ".rm") {
			sceneBytes += f.Size
		}
	}
	var scenes bytes.Buffer
	defer func() { clear(scenes.Bytes()) }()
	var preloaded map[string][]byte
	if len(assets) > 0 && sceneBytes <= 16<<20 && sceneBytes*int64(len(assets)) <= 512<<20 {
		scenes.Grow(int(sceneBytes))
		preloaded = map[string][]byte{}
		for _, f := range files {
			if strings.HasSuffix(f.Path, ".rm") {
				start := scenes.Len()
				if err := m.writeSharedFile(ctx, s, f, &scenes); err != nil {
					return nil, errRender
				}
				preloaded[f.Path] = scenes.Bytes()[start:]
			}
		}
	}
	for _, f := range assets {
		if preloaded != nil && !bytes.Contains(scenes.Bytes(), []byte(path.Base(f.Path))) {
			input.Paths = append(input.Paths, f.Path)
			continue
		}
		files = append(files, f)
	}
	var total int64
	for _, f := range files {
		total += f.Size
		if total > 256<<20 {
			return nil, errors.New("selected document data exceeds 256 MiB. Request a smaller range")
		}
		input.Files = append(input.Files, renderFile{f.Path, f.Size})
	}
	if len(files) == 0 {
		return nil, errRender
	}
	return m.runRenderer(ctx, input, func(ctx context.Context, w io.Writer) error {
		for _, f := range files {
			if data, ok := preloaded[f.Path]; ok {
				if _, err := w.Write(data); err != nil {
					return err
				}
			} else if err := m.writeSharedFile(ctx, s, f, w); err != nil {
				return err
			}
		}
		return nil
	})
}

// Negotiate raw PDF/JPEG output only on the private worker pipe. A worker
// from an earlier release ignores Binary and returns its usual JSON result.
func readRenderReply(src io.Reader, input renderInput, reply *renderedPages) error {
	r := bufio.NewReaderSize(src, 16<<10)
	magic, err := r.Peek(4)
	if err != nil {
		return errRender
	}
	if string(magic) != "RM1 " {
		out := &renderOutput{limit: 23 << 20}
		if input.Action == "pdf" {
			out.limit = 86 << 20
		}
		defer func() { clear(out.Bytes()) }()
		if _, err := io.Copy(struct{ io.Writer }{out}, r); err != nil {
			return errRender
		}
		return json.Unmarshal(out.Bytes(), reply)
	}
	header, err := r.ReadSlice('\n')
	if err != nil {
		return errRender
	}
	var meta struct {
		Count        int
		Warnings     []string
		PageWarnings [][]int
		Lengths      []int
		Reduced      []bool
	}
	if json.Unmarshal(header[4:], &meta) != nil || meta.Count < 1 || meta.Count > maxDocumentPages {
		return errRender
	}
	count, single, remaining := len(input.Pages), 1<<20, 16<<20
	switch input.Action {
	case "pdf":
		count, single, remaining = 1, 64<<20, 64<<20
	case "render":
		if count < 1 || count > 48 || (len(meta.Reduced) != 0 && len(meta.Reduced) != count) {
			return errRender
		}
	default:
		return errRender
	}
	if len(meta.Lengths) != count {
		return errRender
	}
	if meta.PageWarnings != nil {
		if input.Action != "render" || len(meta.PageWarnings) != count {
			return errRender
		}
		reply.pageWarnings = make([][]string, count)
		for i, row := range meta.PageWarnings {
			for _, index := range row {
				if index < 0 || index >= len(meta.Warnings) {
					return errRender
				}
				reply.pageWarnings[i] = append(reply.pageWarnings[i], meta.Warnings[index])
			}
		}
	}
	for _, n := range meta.Lengths {
		if n <= 0 || n > single || n > remaining {
			return errRender
		}
		remaining -= n
	}
	reply.Count, reply.Warnings, reply.reduced = meta.Count, meta.Warnings, meta.Reduced
	for _, n := range meta.Lengths {
		payload := make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return errRender
		}
		if input.Action == "pdf" {
			reply.PDF = payload
		} else {
			reply.Images = append(reply.Images, payload)
		}
	}
	if _, err := r.ReadByte(); err != io.EOF {
		return errRender
	}
	return nil
}

func (m *mcpService) invokeRenderer(ctx context.Context, input renderInput, send func(context.Context, io.Writer) error) (*renderedPages, error) {
	release, err := m.cache.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return m.runRenderer(ctx, input, send)
}

// The caller holds one worker slot, including any buffered scene data.
func (m *mcpService) runRenderer(ctx context.Context, input renderInput, send func(context.Context, io.Writer) error) (*renderedPages, error) {
	root := rendererRoot()
	if !filepath.IsAbs(root) {
		return nil, errRender
	}
	ctx, cancel := context.WithTimeout(ctx, 95*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--permission", "--allow-fs-read="+root, "--allow-addons", "--disallow-code-generation-from-strings", "--max-old-space-size=384", filepath.Join(root, "renderer-dist", "render.mjs"))
	cmd.Dir = root
	cmd.Env = []string{"DISABLE_SYSTEM_FONTS_LOAD=1", "NODE_ENV=production", "LANG=C.UTF-8"}
	input.Binary = input.Action == "pdf" || input.Action == "render"
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errRender
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, errRender
	}
	if err = cmd.Start(); err != nil {
		return nil, errors.New("the rmcsv page renderer is unavailable. Deploy the combined image with the renderer included")
	}
	if err = json.NewEncoder(stdin).Encode(input); err == nil {
		err = send(ctx, stdin)
	}
	stdin.Close()
	var r renderedPages
	if err == nil {
		err = readRenderReply(stdout, input, &r)
	}
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, errors.New("rendering timed out. Request a shorter page range or a smaller width")
	}
	if waitErr != nil || err != nil || r.Count < 1 || r.Count > maxDocumentPages {
		if input.Action == "pdf" {
			return nil, errors.New("PDF export failed. Check the page numbers and renderer, or try a smaller range (64 MiB output limit)")
		}
		return nil, errRender
	}
	switch input.Action {
	case "pdf":
		if len(r.PDF) > 64<<20 || !bytes.HasPrefix(r.PDF, []byte("%PDF-")) {
			return nil, errRender
		}
	case "inspect":
		if !r.validInspection(input.Pages) {
			return nil, errRender
		}
	case "notebooks":
		if r.Count != len(input.Books) || len(r.Books) != r.Count {
			return nil, errRender
		}
		for _, row := range r.Books {
			if row == nil || row.Truncated || row.Count < 1 || row.Count > maxDocumentPages || len(row.Text) != row.Count {
				return nil, errRender
			}
		}
	case "text":
		n := len(input.Pages)
		if n == 0 {
			n = r.Count
		}
		if len(r.Text) != n {
			return nil, errRender
		}
	case "render":
		if len(r.Images) != len(input.Pages) {
			return nil, errRender
		}
		for i, img := range r.Images {
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(img))
			if err != nil || len(img) > 1<<20 || cfg.Width < 1 || cfg.Height < 1 || cfg.Width*cfg.Height > 8000000 || input.Pages[i] > r.Count {
				return nil, errRender
			}
		}
	default:
		return nil, errRender
	}
	return &r, nil
}

type pageImage struct {
	n        int
	jpeg     []byte
	warnings []string
	// A compressed preview may have used lower quality or dimensions to
	// meet a batch limit. A larger allowance deserves a new render.
	reducedAt int
	// Older workers did not say whether they reduced a preview.
	legacyAt int
}

func (im pageImage) fits(limit int) bool {
	if im.legacyAt != 0 {
		return im.legacyAt == limit || (im.legacyAt > limit && len(im.jpeg) <= limit)
	}
	return len(im.jpeg) <= limit && (im.reducedAt == 0 || im.reducedAt >= limit)
}

func (r *renderedPages) previews(limit int) []cacheValue {
	items := make([]cacheValue, len(r.Images))
	for i, jpeg := range r.Images {
		im := pageImage{n: r.Count, jpeg: jpeg, warnings: r.Warnings}
		if len(r.reduced) == 0 {
			im.legacyAt = limit
		} else if r.reduced[i] {
			im.reducedAt = limit
		}
		size := len(jpeg) + 256
		if r.pageWarnings != nil {
			im.warnings = r.pageWarnings[i]
		}
		for _, warning := range im.warnings {
			size += len(warning) + 16
		}
		if r.pageWarnings == nil && len(r.Warnings) != 0 && len(r.Images) > 1 {
			// An older worker's batch warning may belong to a different page.
			size = 0
		}
		items[i] = cacheValue{im, size}
	}
	return items
}

// Choose keys before claiming misses so new pages and resized scans share
// one worker. A sized preview can outlive the original entry in the LRU.
func (c *shareCache) previewKeys(base cacheKey, pages []int, limit int, variant string) []cacheKey {
	keys := make([]cacheKey, len(pages))
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for i, page := range pages {
		base.page = page
		keys[i] = base
		sized := base
		sized.kind = variant
		if v, ok := c.lookupLocked(base, now); ok {
			if !v.data.(pageImage).fits(limit) {
				keys[i] = sized
			}
		} else if _, ok := c.lookupLocked(sized, now); ok || c.active[sized] != nil {
			keys[i] = sized
		}
	}
	return keys
}

func (m *mcpService) images(ctx context.Context, s *sharedView, d *chatDocument, pages []int, width int) ([]pageImage, error) {
	if len(pages) == 0 || len(pages) > 48 {
		return nil, errRender
	}
	limit := min(1<<20, (16<<20)/len(pages))
	k := s.documentKey(d, "jpeg")
	k.width = width
	variant := "jpeg:" + strconv.Itoa(limit)
	keys := m.cache.previewKeys(k, pages, limit, variant)
	load := func(keys []cacheKey) ([]cacheValue, error) {
		return m.cache.many(ctx, keys, func(ctx context.Context, missing []int) ([]cacheValue, error) {
			input := renderInput{Action: "render", Width: width, BatchSize: len(pages), Pages: make([]int, len(missing))}
			for j, i := range missing {
				input.Pages[j] = keys[i].page
			}
			r, err := m.renderDocument(ctx, s, d, input)
			if err != nil {
				return nil, err
			}
			return r.previews(limit), nil
		})
	}
	// Most handwriting fits at full quality in every batch. Share one
	// render across all selections, including concurrent overlapping reads.
	values, err := load(keys)
	if err != nil {
		return nil, err
	}
	results := make([]pageImage, len(values))
	var variants []cacheKey
	var positions []int
	for i, v := range values {
		im := v.data.(pageImage)
		if im.fits(limit) || keys[i].kind == variant {
			results[i] = im
			continue
		}
		// A concurrent request may have claimed this page with a different budget.
		k := keys[i]
		k.kind = variant
		variants = append(variants, k)
		positions = append(positions, i)
	}
	if len(variants) != 0 {
		sized, err := load(variants)
		if err != nil {
			return nil, err
		}
		for j, v := range sized {
			results[positions[j]] = v.data.(pageImage)
		}
	}
	// Older workers divide the allowance by the number of misses. A single
	// scan can exceed its share while the combined reply still fits.
	remaining := 16 << 20
	for _, im := range results {
		if len(im.jpeg) > 1<<20 || len(im.jpeg) > remaining {
			return nil, errors.New("images exceed 16 MiB. Reduce width or request fewer pages")
		}
		remaining -= len(im.jpeg)
	}
	return results, nil
}
