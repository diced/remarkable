package library

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"

	"rmcsv/internal/vault"
)

var nativeID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Document struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Parent string `json:"parent"`
	Folder string `json:"folder"`
	Kind   string `json:"kind"`
	Trash  bool   `json:"trash"`
}

type nativeMetadata struct {
	Title   string `json:"visibleName"`
	Type    string `json:"type"`
	Parent  string `json:"parent"`
	Deleted bool   `json:"deleted"`
}

func readMetadata(ctx context.Context, a *vault.Access, key []byte, e entry) (nativeMetadata, []byte, error) {
	var meta nativeMetadata
	if e.Dir || e.Size > chunkSize {
		return meta, nil, errors.New("invalid native metadata size")
	}
	var buf bytes.Buffer
	if err := streamFile(ctx, a, key, e, &buf); err != nil {
		return meta, nil, err
	}
	raw := buf.Bytes()
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, nil, errors.New("invalid native metadata JSON")
	}
	return meta, raw, nil
}

func (m *manifest) lowerBound(name string) int {
	return sort.Search(len(m.Entries), func(i int) bool { return m.Entries[i].Path >= name })
}

func (m *manifest) find(name string) (*entry, bool) {
	i := m.lowerBound(name)
	if i < len(m.Entries) && m.Entries[i].Path == name {
		return &m.Entries[i], true
	}
	return nil, false
}

// Catalog reads native metadata on the reader. Roots that aren't native libraries can still be listed or restored.
func Catalog(ctx context.Context, a *vault.Access) ([]Document, *vault.Head, error) {
	return CatalogSince(ctx, a, "")
}

// CatalogSince returns nil documents when the authenticated tip matches the
// caller's previously verified catalog. A newly read empty catalog is non-nil.
func CatalogSince(ctx context.Context, a *vault.Access, previousHeadID string) ([]Document, *vault.Head, error) {
	h, err := verifiedTip(ctx, a)
	if err != nil {
		return nil, nil, err
	}
	if previousHeadID != "" && h.ID() == previousHeadID {
		return nil, h, nil
	}
	m, err := loadManifest(ctx, a, h)
	if err != nil {
		return nil, nil, err
	}
	docs := []Document{}
	indices := map[string]int{}
	key := epochKey(a, m.Epoch)
	for _, e := range m.Entries {
		id, ok := strings.CutSuffix(e.Path, ".metadata")
		if !ok || !nativeID.MatchString(id) {
			continue
		}
		meta, raw, err := readMetadata(ctx, a, key, e)
		clear(raw)
		if err != nil {
			return nil, nil, err
		}
		doc := Document{ID: id, Title: meta.Title, Parent: meta.Parent, Trash: meta.Deleted || meta.Parent == "trash", Kind: "document"}
		if doc.Title == "" {
			doc.Title = id
		}
		switch meta.Type {
		case "CollectionType":
			doc.Kind = "folder"
		case "DocumentType":
			if _, ok := m.find(id + ".epub"); ok {
				doc.Kind = "epub"
			} else if _, ok = m.find(id + ".pdf"); ok {
				doc.Kind = "pdf"
			} else {
				doc.Kind = "notebook"
			}
		}
		indices[id] = len(docs)
		docs = append(docs, doc)
	}
	for i := range docs {
		d := &docs[i]
		parent := d.Parent
		var names []string
		for parent != "" && parent != "trash" {
			idx, ok := indices[parent]
			if !ok {
				names = append(names, parent)
				break
			}
			folder := docs[idx]
			if len(names) >= 128 {
				return nil, nil, errors.New("invalid native folder hierarchy")
			}
			names = append(names, folder.Title)
			d.Trash = d.Trash || folder.Trash
			parent = folder.Parent
		}
		if parent == "trash" {
			d.Trash = true
		}
		slices.Reverse(names)
		d.Folder = strings.Join(names, "/")
	}
	return docs, h, nil
}

// A native package contains originals, document metadata, and page assets (including ink).
// Tablet-only thumbnails and the device's per-document local state are excluded from exports.
func packageMember(name, id string) bool {
	top, _, _ := strings.Cut(name, "/")
	if top == id {
		return true
	}
	suffix, ok := strings.CutPrefix(top, id+".")
	return ok && suffix != "local" && suffix != "thumbnails" && suffix != "cache"
}

func ExportDocument(ctx context.Context, a *vault.Access, id, dest string) (*vault.Head, error) {
	dest, err := outputPath(dest)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(filepath.Ext(dest), ".rmdoc") {
		return nil, errors.New("destination must end in .rmdoc")
	}
	if _, err = os.Lstat(dest); err == nil {
		return nil, os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	parent := filepath.Dir(dest)
	staged, err := os.CreateTemp(parent, ".rmcsv-export-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(staged.Name())
	defer staged.Close()
	h, err := WriteDocument(ctx, a, id, staged)
	if err != nil {
		return nil, err
	}
	if err = staged.Sync(); err != nil {
		return nil, err
	}
	if err = staged.Close(); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = os.Link(staged.Name(), dest); err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		d, err := os.Open(parent)
		if err != nil {
			return nil, err
		}
		defer d.Close()
		if err = d.Sync(); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// WriteDocument writes verified native members as a ZIP. Publish the output only after this returns successfully.
func WriteDocument(ctx context.Context, a *vault.Access, id string, output io.Writer) (*vault.Head, error) {
	if !nativeID.MatchString(id) {
		return nil, errors.New("export requires a native document UUID from catalog")
	}
	h, err := verifiedTip(ctx, a)
	if err != nil {
		return nil, err
	}
	m, err := loadManifest(ctx, a, h)
	if err != nil {
		return nil, err
	}
	metadata, ok := m.find(id + ".metadata")
	if !ok {
		return nil, errors.New("document not found in this snapshot")
	}
	key := epochKey(a, m.Epoch)
	meta, raw, err := readMetadata(ctx, a, key, *metadata)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	if meta.Type != "DocumentType" {
		return nil, errors.New("only native documents can be exported")
	}
	if content, ok := m.find(id + ".content"); !ok || content.Dir {
		return nil, errors.New("document content missing")
	}
	archive := zip.NewWriter(output)
	for _, e := range m.Entries[m.lowerBound(id):] {
		if !strings.HasPrefix(e.Path, id) {
			break
		}
		if !packageMember(e.Path, id) {
			continue
		}
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		header := &zip.FileHeader{Name: e.Path, Method: zip.Store}
		if e.Dir {
			header.Name += "/"
			header.SetMode(os.ModeDir | 0700)
			if _, err = archive.CreateHeader(header); err != nil {
				return nil, err
			}
			continue
		}
		w, err := archive.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if e.Path == metadata.Path {
			_, err = io.Copy(w, bytes.NewReader(raw))
		} else {
			err = streamFile(ctx, a, key, e, w)
		}
		if err != nil {
			return nil, err
		}
	}
	if err = archive.Close(); err != nil {
		return nil, err
	}
	return h, nil
}

// OriginalPDF writes the tablet's original PDF. Callers stage it privately until its full digest is verified.
func OriginalPDF(ctx context.Context, a *vault.Access, id string, out io.Writer) (*vault.Head, error) {
	if !nativeID.MatchString(id) {
		return nil, errors.New("invalid native document UUID")
	}
	h, err := verifiedTip(ctx, a)
	if err != nil {
		return nil, err
	}
	m, err := loadManifest(ctx, a, h)
	if err != nil {
		return nil, err
	}
	pdf, ok := m.find(id + ".pdf")
	if !ok || pdf.Dir {
		return nil, errors.New("document has no original PDF")
	}
	if err = streamFile(ctx, a, epochKey(a, m.Epoch), *pdf, out); err != nil {
		return nil, err
	}
	return h, nil
}
