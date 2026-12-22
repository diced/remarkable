package relay

import (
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
	"strings"
	"time"

	"rmcsv/internal/wire"
)

var errRender = errors.New("could not render those pages. Check the page numbers and the server's page renderer")

// Each process sees only the requested document, via stdin. Never pass
// OAuth credentials, object addresses or keys to the document parser.
type renderFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}
type renderInput struct {
	ID     string       `json:"id"`
	Pages  []int        `json:"pages,omitempty"`
	Action string       `json:"action"`
	Width  int          `json:"width,omitempty"`
	Paths  []string     `json:"paths,omitempty"`
	Files  []renderFile `json:"files"`
}
type renderedPages struct {
	Count    int      `json:"count"`
	PDF      []byte   `json:"pdf"`
	Text     []string `json:"text"`
	Images   [][]byte `json:"images"`
	Warnings []string `json:"warnings"`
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
	box, aad, err := wire.MCPFileBox(s.vault, s.grant.Connection, s.grant.capability, f.Hash)
	if err != nil {
		return err
	}
	sum := sha256.New()
	remaining := f.Size
	for _, id := range f.Chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := m.readMCPChunk(s.vault, s.grant.Connection, id)
		if err != nil {
			return err
		}
		plain, err := box.Open(nil, nil, data, aad)
		if err != nil {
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
	sum := sha256.New()
	sum.Write([]byte(d.ID))
	if !s.All {
		sum.Write([]byte(s.grant.SnapshotID))
	}
	for _, f := range d.Files {
		if kind != "text" && f.Path == d.ID+".ocr" {
			continue
		}
		sum.Write([]byte{0})
		sum.Write([]byte(f.Path))
		sum.Write([]byte(f.Hash))
	}
	return cacheKey{vault: s.vault, connection: s.grant.Connection, kind: kind, revision: hex.EncodeToString(sum.Sum(nil))}
}

// Match the tablet's sheet order. Send scene paths to the JS reader so it
// retains legacy numbering without decrypting every scene for one page.
func (m *mcpService) sceneOrder(ctx context.Context, s *sharedView, d *chatDocument) []string {
	order, _ := cached(ctx, &m.cache, s.documentKey(d, "order"), func() ([]string, int, error) {
		var raw bytes.Buffer
		scenes := make(map[string]string)
		pdf := false
		for _, f := range d.Files {
			switch {
			case f.Path == d.ID+".content":
				if f.Size > 16<<20 || m.writeSharedFile(ctx, s, f, &raw) != nil {
					return nil, 0, errRender
				}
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
		sheets, err := wire.MCPSheetOrder(raw.Bytes(), scenes, pdf, d.PageCount, nil, make(map[string]bool))
		if err != nil {
			return nil, 0, err
		}
		paths := make([]string, len(sheets))
		size := 64 + 16*len(paths)
		for i, sheet := range sheets {
			paths[i] = scenes[sheet.ID]
			size += len(paths[i])
		}
		return paths, size, nil
	})
	return order
}

func (m *mcpService) renderDocument(ctx context.Context, s *sharedView, d *chatDocument, action string, pages []int, width int) (*renderedPages, error) {
	if !s.All || !s.Ready {
		return nil, errUnauthorized
	}
	input := renderInput{ID: d.ID, Action: action, Pages: pages, Width: width}
	var selected map[string]bool
	if len(pages) > 0 && (d.PageCount == 0 || len(pages) < d.PageCount) {
		if order := m.sceneOrder(ctx, s, d); len(order) > 0 {
			selected = make(map[string]bool)
			for _, n := range pages {
				if n < 1 || n > len(order) {
					return nil, errRender
				}
				selected[order[n-1]] = true
			}
		}
	}
	var total int64
	var files []wire.MCPFile
	for _, f := range d.Files {
		if f.Path == d.ID+".epub" || f.Path == d.ID+".ocr" {
			continue
		}
		if selected != nil && strings.HasSuffix(f.Path, ".rm") && !selected[f.Path] {
			input.Paths = append(input.Paths, f.Path)
			continue
		}
		total += f.Size
		if total > 256<<20 {
			return nil, errors.New("selected document data exceeds 256 MiB. Request a smaller range")
		}
		input.Files = append(input.Files, renderFile{f.Path, f.Size})
		files = append(files, f)
	}
	if len(files) == 0 {
		return nil, errRender
	}
	return m.invokeRenderer(ctx, input, func(ctx context.Context, w io.Writer) error {
		for _, f := range files {
			if err := m.writeSharedFile(ctx, s, f, w); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m *mcpService) invokeRenderer(ctx context.Context, input renderInput, send func(context.Context, io.Writer) error) (*renderedPages, error) {
	root := rendererRoot()
	if !filepath.IsAbs(root) {
		return nil, errRender
	}
	ctx, cancel := context.WithTimeout(ctx, 95*time.Second)
	defer cancel()
	release, err := m.cache.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	cmd := exec.CommandContext(ctx, "node", "--permission", "--allow-fs-read="+root, "--allow-addons", "--disallow-code-generation-from-strings", "--max-old-space-size=384", filepath.Join(root, "renderer-dist", "render.mjs"))
	cmd.Dir = root
	cmd.Env = []string{"DISABLE_SYSTEM_FONTS_LOAD=1", "NODE_ENV=production", "LANG=C.UTF-8"}
	out := &renderOutput{limit: 23 << 20}
	if input.Action == "pdf" {
		out.limit = 86 << 20
	}
	cmd.Stdout = struct{ io.Writer }{out}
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
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	defer clear(out.Bytes())
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, errors.New("rendering timed out. Request a shorter page range or a smaller width")
	}
	var r renderedPages
	if waitErr != nil || err != nil || json.Unmarshal(out.Bytes(), &r) != nil || r.Count < 1 || r.Count > 20000 {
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
}

func (m *mcpService) images(ctx context.Context, s *sharedView, d *chatDocument, pages []int, width int) ([]pageImage, error) {
	k := s.documentKey(d, "jpeg")
	k.width = width
	keys := make([]cacheKey, len(pages))
	for i, p := range pages {
		k.page = p
		keys[i] = k
	}
	values, err := m.cache.many(ctx, keys, func(missing []int) ([]cacheValue, error) {
		numbers := make([]int, len(missing))
		for j, i := range missing {
			numbers[j] = pages[i]
		}
		r, err := m.renderDocument(ctx, s, d, "render", numbers, width)
		if err != nil {
			return nil, err
		}
		items := make([]cacheValue, len(numbers))
		for i, img := range r.Images {
			items[i] = cacheValue{pageImage{r.Count, img, r.Warnings}, len(img) + 256}
		}
		return items, nil
	})
	if err != nil {
		return nil, err
	}
	results := make([]pageImage, len(values))
	total := 0
	for i, v := range values {
		results[i] = v.data.(pageImage)
		total += len(results[i].jpeg)
		if total > 16<<20 {
			return nil, errors.New("images exceed 16 MiB. Reduce width or request fewer pages")
		}
	}
	return results, nil
}
