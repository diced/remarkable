package library

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// MCPPreview may return a JPEG only after checking the local artwork against
// the signed inputs. The tablet's thumbnail directory never selects sheets.
type MCPPreview func(docID, pageID string, files map[string]NativeObject) []byte

func mcpModified(raw any) *int64 {
	var stamp int64
	switch value := raw.(type) {
	case float64:
		stamp = int64(value)
	case string:
		n, err := strconv.ParseUint(value, 10, 63)
		if err == nil {
			stamp = int64(n)
		} else if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
			stamp = t.UnixMilli()
		} else if t, err := time.Parse(time.DateOnly, value); err == nil {
			stamp = t.UnixMilli()
		}
	}
	if stamp <= 0 || stamp > 8640000000000000 {
		return nil
	}
	return &stamp
}

// Only the authenticated selection is carried over. All catalog fields are
// rebuilt from the tablet's verified checkpoint, including inherited Trash.
func refreshMCPCatalog(ctx context.Context, o *vault.Owner, s *wire.MCPSnapshot, preview MCPPreview) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if err := CheckPublishCheckpoint(ctx, o); err != nil {
		return err
	}
	m, err := loadManifest(ctx, &o.Access, o.Checkpoint)
	if err != nil {
		return err
	}
	if m.Epoch != o.Epoch {
		return errors.New("ChatGPT refresh requires the current encryption period")
	}
	next := wire.MCPSnapshot{
		InkReset:  s.InkReset,
		All:       s.All,
		Ready:     s.All,
		Base:      base64.StdEncoding.EncodeToString(o.Checkpoint.Signature),
		Created:   time.Now().UnixMilli(),
		Documents: []wire.MCPDocument{},
	}
	// An OCR upload or clear can wake us between tablet revisions. The
	// authenticated All snapshot already contains the verified metadata and
	// live-page filter for this exact root. Rebuild the transfer plan using
	// the signed manifest without rereading every descriptor.
	if s.All && s.Ready && s.Base == next.Base {
		for _, prior := range s.Documents {
			d := prior
			d.Files = nil
			for _, f := range prior.Files {
				if f.Path == d.ID+".ocr" {
					continue
				}
				e, ok := m.find(f.Path)
				if !ok || e.Dir || e.Hash != f.Hash || e.Size != f.Size {
					return errFileChecksum
				}
				f.Chunks = slices.Clone(e.Chunks)
				d.Files = append(d.Files, f)
			}
			d.OCRVersion = m.mcpInkVersion(o.Key, &d)
			next.Documents = append(next.Documents, d)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		*s = next
		return nil
	}
	var details []wire.MCPDocument
	docs, err := m.readCatalog(ctx, &o.Access, func(meta nativeMetadata) {
		details = append(details, wire.MCPDocument{Modified: mcpModified(meta.Modified), Pinned: meta.Pinned == true})
	})
	if err != nil {
		return err
	}
	if s.All {
		if err := m.mcpFiles(ctx, o, docs, details); err != nil {
			return err
		}
	}
	selected := make(map[string]wire.MCPDocument)
	needsBase := false
	for _, d := range s.Documents {
		if len(d.Pages) > 0 {
			selected[d.ID] = d
			for _, p := range d.Pages {
				needsBase = needsBase || p.Version == ""
			}
		}
	}
	var previous *manifest
	if needsBase {
		previous = m
		if next.Base != s.Base {
			// After the initial refresh each authorized image carries its own
			// version. Never trust the relay to choose an unrelated old root.
			previous, err = proposalManifest(ctx, o, s.Base)
			if err != nil && !errors.Is(err, ErrInvalidProposal) {
				return err
			}
		}
	}

	// Count per-document JSON including base64 expansion without allocating
	// another copy of the whole snapshot on the tablet.
	envelope, _ := json.Marshal(next)
	size := len(envelope)
	for i, doc := range docs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if doc.Trash {
			continue
		}
		d := details[i]
		d.ID, d.Title, d.Kind, d.Parent, d.Folder = doc.ID, doc.Title, doc.Kind, doc.Parent, doc.Folder
		if s.All {
			d.OCRVersion = m.mcpInkVersion(o.Key, &d)
		}
		if old, ok := selected[d.ID]; ok && d.Kind == old.Kind && d.Kind != "folder" {
			if err := refreshMCPSheets(ctx, o, m, previous, &d, old, next.Created, s.Created, preview); err != nil {
				return err
			}
		}
		data, err := json.Marshal(d)
		if err != nil {
			return err
		}
		size += len(data)
		clear(data)
		if len(next.Documents) != 0 {
			size++
		}
		if size > wire.MaxMCPShareBytes || len(next.Documents) >= 10000 {
			return errors.New("updated ChatGPT catalog exceeds the sharing limit")
		}
		next.Documents = append(next.Documents, d)
	}
	if err := next.Validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	*s = next
	return nil
}

// Build the tablet-private transfer plan, never a copy of the relay's last
// file list. The caller replaces every chunk reference with the separately
// sealed equivalent before sending this snapshot to the connector.
func (m *manifest) mcpFiles(ctx context.Context, o *vault.Owner, docs []Document, details []wire.MCPDocument) error {
	index := make(map[string]int)
	batch := newEntryBatch(&o.Access, func(e entry, chunks map[string][]byte) error {
		raw, err := readDescriptor(ctx, &o.Access, o.Key, e, chunks)
		if err != nil {
			return err
		}
		defer clear(raw)
		id := strings.TrimSuffix(e.Path, ".content")
		d := &details[index[id]]
		scenes := make(map[string]string)
		removed := make(map[string]bool)
		pdf := false
		for _, f := range d.Files {
			if strings.HasSuffix(f.Path, ".rm") {
				pageID := strings.TrimSuffix(path.Base(f.Path), ".rm")
				scenes[pageID] = f.Path
				removed[pageID] = true
			}
			pdf = pdf || f.Path == id+".pdf"
		}
		// For PDFs without an explicit native page list only the renderer
		// can determine an exact count. Zero means unknown.
		pages, err := wire.MCPSheetOrder(raw, scenes, pdf, 0, nil, removed)
		if err == nil {
			d.PageCount = len(pages)
			for _, page := range pages {
				delete(removed, page.ID)
			}
			if pdf && pages == nil {
				// An unindexed PDF may use numeric scene basenames for
				// annotations. The renderer checks them against the original.
				for id := range scenes {
					if n, err := strconv.Atoi(id); err == nil && n >= 0 && n < 20000 && strconv.Itoa(n) == id {
						delete(removed, id)
					}
				}
			}
		}
		// The tablet can retain scene files and page-local assets after the
		// native sheet has been tombstoned. Do not copy those stale bytes.
		d.Files = slices.DeleteFunc(d.Files, func(f wire.MCPFile) bool {
			member, nested := strings.CutPrefix(f.Path, id+"/")
			if !nested {
				return false
			}
			if err != nil {
				return true
			}
			for part := range strings.SplitSeq(member, "/") {
				if removed[part] {
					return true
				}
			}
			return strings.EqualFold(path.Ext(member), ".rm") &&
				removed[strings.TrimSuffix(path.Base(member), path.Ext(member))]
		})
		return nil
	})
	for i, doc := range docs {
		if doc.Trash || doc.Kind == "folder" {
			continue
		}
		index[doc.ID] = i
		content, ok := m.find(doc.ID + ".content")
		canRead := ok && !content.Dir && content.Size <= 16<<20
		for e := range m.packageMembers(doc.ID) {
			if !e.Dir && e.Path != doc.ID+".ocr" && wire.ValidMCPFile(doc.ID, e.Path) && (canRead || !strings.HasPrefix(e.Path, doc.ID+"/")) {
				details[i].Files = append(details[i].Files, wire.MCPFile{
					Path: e.Path, Size: e.Size, Hash: e.Hash, Chunks: slices.Clone(e.Chunks),
				})
			}
		}
		if canRead {
			if err := batch.add(ctx, *content); err != nil {
				return err
			}
		}
	}
	return batch.flush(ctx)
}

type mcpPageSet struct {
	pages    []wire.MCPSheet
	scenes   map[string]string
	manifest *manifest
	doc      string
}

func readMCPSheets(ctx context.Context, o *vault.Owner, m *manifest, d wire.MCPDocument) (*mcpPageSet, error) {
	set := &mcpPageSet{manifest: m, doc: d.ID, scenes: make(map[string]string)}
	for e := range m.packageMembers(d.ID) {
		if !e.Dir && strings.HasPrefix(e.Path, d.ID+"/") && strings.HasSuffix(e.Path, ".rm") {
			id := strings.TrimSuffix(path.Base(e.Path), ".rm")
			if set.scenes[id] != "" {
				return nil, wire.ErrMCPPages
			}
			set.scenes[id] = e.Path
		}
	}
	content, ok := m.find(d.ID + ".content")
	if !ok || content.Dir || content.Size > 16<<20 {
		return nil, wire.ErrMCPPages
	}
	raw, err := readDescriptor(ctx, &o.Access, o.Key, *content, nil)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	var templates []string
	if e, ok := m.find(d.ID + ".pagedata"); ok {
		if e.Dir || e.Size > 2<<20 {
			return nil, wire.ErrMCPPages
		}
		data, err := readDescriptor(ctx, &o.Access, o.Key, *e, nil)
		if err != nil {
			return nil, err
		}
		templates = strings.Split(string(data), "\n")
		clear(data)
	}
	_, pdf := m.find(d.ID + ".pdf")
	set.pages, err = wire.MCPSheetOrder(raw, set.scenes, pdf, d.PageCount, templates, nil)
	return set, err
}

func (set *mcpPageSet) lookup(id string) (wire.MCPSheet, int) {
	var p wire.MCPSheet
	number := 0
	for i, sheet := range set.pages {
		if sheet.ID == id {
			if number != 0 {
				return wire.MCPSheet{}, 0 // Ambiguous legacy ID.
			}
			p, number = sheet, i+1
		}
	}
	return p, number
}

// The first hex digit distinguishes a synthetic offset, a native sheet and a
// sheet with ink. Bind the remaining digest to the rendered inputs only. A
// reorder or an unrelated edit in .content must not replace a sharp original.
func (set *mcpPageSet) inputs(key []byte, p wire.MCPSheet) (string, map[string]NativeObject) {
	files := make(map[string]NativeObject)
	tag := "0"
	if p.Stable {
		tag = "1"
		if set.scenes[p.ID] != "" {
			tag = "2"
		}
	}
	h := hmac.New(sha256.New, key)
	h.Write([]byte("rmcsv/v2/chatgpt/sheet\x00" + set.doc + "\x00" + p.ID + "\x00" + strconv.FormatInt(p.Source, 10) + "\x00" + p.Template))
	for e := range set.manifest.packageMembers(set.doc) {
		if e.Dir {
			continue
		}
		name := e.Path
		switch {
		case name == set.doc+".content", name == set.doc+".pagedata", name == set.doc+".pdf", name == set.doc+".epub":
		case name == set.scenes[p.ID], strings.HasPrefix(name, set.doc+"/"+p.ID+"/"):
		case strings.HasSuffix(name, ".template") && path.Base(name) == p.Template+".template":
		default:
			continue
		}
		files[name] = NativeObject{Hash: e.Hash, Size: e.Size, Chunks: e.Chunks, Epoch: set.manifest.Epoch}
		if p.Stable && (name == set.doc+".content" || name == set.doc+".pagedata") {
			continue // Already represented by the selected source and template.
		}
		h.Write([]byte("\x00" + name + "\x00" + e.Hash))
	}
	return tag + hex.EncodeToString(h.Sum(nil))[1:], files
}

func refreshMCPSheets(ctx context.Context, o *vault.Owner, m, previous *manifest, d *wire.MCPDocument, old wire.MCPDocument, now, created int64, preview MCPPreview) error {
	current, err := readMCPSheets(ctx, o, m, old)
	if err != nil {
		return err
	}
	var before *mcpPageSet
	if previous == m {
		before = current
	} else if previous != nil && slices.ContainsFunc(old.Pages, func(p wire.MCPPage) bool { return p.Version == "" }) {
		before, err = readMCPSheets(ctx, o, previous, old)
		if err != nil {
			return err
		}
	}
	seen := make(map[string]bool)
	for _, p := range old.Pages {
		if err := ctx.Err(); err != nil {
			return err
		}
		sheet, number := current.lookup(p.ID)
		if number == 0 || seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		if p.Version == "" && before != nil {
			prior, position := before.lookup(p.ID)
			if position != p.Number {
				continue
			}
			p.Version, _ = before.inputs(o.Key, prior)
		}
		version, files := current.inputs(o.Key, sheet)
		if p.Captured == 0 {
			p.Captured = created
		}
		p.Number = number
		switch {
		case p.Version == "":
			// The old revision is outside recent history. A numeric ID may
			// have been a fallback position in the old document.
			if _, err := strconv.Atoi(p.ID); err == nil || !sheet.Stable {
				continue
			}
		case p.Version == version:
		case !sheet.Stable || p.Version[0] == '0' || (p.Version[0] == '2' && current.scenes[p.ID] == ""):
			continue // Never follow a synthetic position or a deleted scene.
		case preview != nil && sheet.Source != -2:
			if jpeg := preview(d.ID, p.ID, files); len(jpeg) > 0 && len(jpeg) <= 1<<20 {
				p.JPEG, p.Captured, p.Preview, p.Version = jpeg, now, true, version
			}
			// Keep the old timestamp and version when no verified preview is
			// ready. A later sync can then retry the very same sheet.
		}
		d.Pages = append(d.Pages, p)
	}
	if len(d.Pages) > 0 {
		d.PageCount = len(current.pages)
		slices.SortFunc(d.Pages, func(a, b wire.MCPPage) int { return a.Number - b.Number })
	}
	return nil
}
