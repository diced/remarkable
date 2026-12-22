package library

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"

	"rmcsv/internal/vault"
)

var nativeID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Both the hosted and native readers accept one chunk of document metadata.
const MaxMetadataSize = chunkSize

type Document struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Parent string `json:"parent"`
	Folder string `json:"folder"`
	Kind   string `json:"kind"`
	Trash  bool   `json:"trash"`
}

type nativeMetadata struct {
	Title    string `json:"visibleName"`
	Type     string `json:"type"`
	Parent   string `json:"parent"`
	Deleted  bool   `json:"deleted"`
	Modified any    `json:"lastModified"`
	Pinned   any    `json:"pinned"`
}

// CheckNativeMetadata validates the final serialized form of an edited or
// imported descriptor, including fields preserved from the original archive.
func CheckNativeMetadata(raw []byte) error {
	if len(raw) > MaxMetadataSize {
		return errors.New("document metadata exceeds the reader limit")
	}
	var meta nativeMetadata
	if json.Unmarshal(raw, &meta) != nil || (meta.Type != "DocumentType" && meta.Type != "CollectionType") {
		return errors.New("invalid native document metadata")
	}
	return nil
}

func readMetadata(ctx context.Context, a *vault.Access, key []byte, e entry, batch map[string][]byte) (nativeMetadata, []byte, error) {
	var meta nativeMetadata
	if e.Dir || e.Size > MaxMetadataSize {
		return meta, nil, errors.New("invalid native metadata size")
	}
	raw, err := readDescriptor(ctx, a, key, e, batch)
	if err != nil {
		return meta, nil, err
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		clear(raw)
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
	docs, err := m.catalog(ctx, a)
	if err != nil {
		return nil, nil, err
	}
	return docs, h, nil
}

func (m *manifest) catalog(ctx context.Context, a *vault.Access) ([]Document, error) {
	return m.readCatalog(ctx, a, nil)
}

// Collect the website's extra display fields during the same verified batch
// read without adding them to the native catalog's exported representation.
func (m *manifest) readCatalog(ctx context.Context, a *vault.Access, web func(nativeMetadata)) ([]Document, error) {
	var metadata []entry
	for _, e := range m.Entries {
		if id, ok := strings.CutSuffix(e.Path, ".metadata"); ok && nativeID.MatchString(id) {
			metadata = append(metadata, e)
		}
	}
	docs := make([]Document, 0, len(metadata))
	indices := make(map[string]int, len(metadata))
	key := epochKey(a, m.Epoch)
	err := visitEntryBatches(ctx, a, slices.Values(metadata), func(e entry, chunks map[string][]byte) error {
		meta, raw, err := readMetadata(ctx, a, key, e, chunks)
		clear(raw)
		if err != nil {
			return err
		}
		id := strings.TrimSuffix(e.Path, ".metadata")
		indices[id] = len(docs)
		docs = append(docs, m.catalogDocument(id, meta))
		if web != nil {
			web(meta)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := assignFolders(docs, indices, web != nil); err != nil {
		return nil, err
	}
	return docs, nil
}

func assignFolders(docs []Document, indices map[string]int, web bool) error {
	type location struct {
		path  string
		trash bool
	}
	locations := make(map[string]location)
	for i := range docs {
		doc := &docs[i]
		folder, known := locations[doc.Parent]
		if !known {
			var names []string
			parent := doc.Parent
			for parent != "" && parent != "trash" {
				idx, ok := indices[parent]
				if !ok {
					// The web reader stops at an unknown parent.
					if !web {
						names = append(names, parent)
					}
					break
				}
				if len(names) >= 128 || (web && docs[idx].Kind != "folder") {
					return errors.New("invalid native folder hierarchy")
				}
				ancestor := &docs[idx]
				names = append(names, ancestor.Title)
				folder.trash = folder.trash || ancestor.Trash
				parent = ancestor.Parent
			}
			slices.Reverse(names)
			folder.path = strings.Join(names, "/")
			folder.trash = folder.trash || parent == "trash"
			locations[doc.Parent] = folder
		}
		doc.Folder = folder.path
		doc.Trash = doc.Trash || folder.trash
	}
	return nil
}

func (m *manifest) catalogDocument(id string, meta nativeMetadata) Document {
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
	return doc
}
