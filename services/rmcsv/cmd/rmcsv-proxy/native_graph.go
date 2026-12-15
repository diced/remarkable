package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"rmcsv/internal/library"
	"rmcsv/internal/nativesync"
	"rmcsv/internal/vault"
)

// Native synchronization has a document list above a per-document file list.
// Tablet-local state and thumbnails stay in the encrypted archive, outside
// the transfer graph xochitl reconciles with the cloud.
func nativePath(name string) (doc string, shared bool) {
	if !fs.ValidPath(name) || name == "." || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".tombstone") || strings.ContainsAny(name, "\\:\r\n") {
		return "", false
	}
	top, _, nested := strings.Cut(name, "/")
	prefix, suffix, _ := strings.Cut(top, ".")
	if documentUUID.MatchString(prefix) {
		switch suffix {
		case "thumbnails", "cache", "local":
			return "", false
		}
		if top == prefix && !nested {
			return "", false
		}
		return prefix, true
	}
	return "", !nested
}

func (b *nativeBackend) encodeGraph(ctx context.Context, files map[string]library.NativeObject) (string, error) {
	groups := map[string][]nativeEntry{}
	var root []nativeEntry
	for name, ref := range files {
		doc, shared := nativePath(name)
		if !shared {
			continue
		}
		if err := b.remember(ref.Hash, ref); err != nil {
			return "", err
		}
		e := nativeEntry{Name: name, Hash: ref.Hash, Size: ref.Size}
		if doc == "" {
			root = append(root, e)
		} else {
			groups[doc] = append(groups[doc], e)
		}
	}
	if len(groups) == 0 {
		return "", nativesync.ErrNotReady
	}
	for doc, group := range groups {
		if _, ok := files[doc+".metadata"]; !ok {
			return "", nativesync.ErrNotReady
		}
		e, err := b.writeIndex(ctx, group, false)
		if err != nil {
			return "", err
		}
		e.Name = doc
		root = append(root, e)
	}
	e, err := b.writeIndex(ctx, root, true)
	return e.Hash, err
}

func (b *nativeBackend) decodeGraph(ctx context.Context, hash string) (map[string]library.NativeObject, error) {
	return b.readGraph(ctx, hash, false)
}

func (b *nativeBackend) readGraph(ctx context.Context, hash string, verifyRemote bool) (map[string]library.NativeObject, error) {
	index := b.index
	if verifyRemote {
		index = b.fetchIndex
	}
	root, err := index(ctx, hash)
	if err != nil {
		return nil, err
	}
	leaves := map[string]library.NativeObject{}
	add := func(e nativeEntry, owner string) error {
		doc, shared := nativePath(e.Name)
		if !shared || doc != owner || e.Group || len(leaves) >= 200000 {
			return nativesync.ErrInvalid
		}
		if _, exists := leaves[e.Name]; exists {
			return nativesync.ErrInvalid
		}
		ref, err := b.reference(e.Hash)
		if err != nil {
			return err
		}
		if ref.Hash != e.Hash || ref.Size != e.Size {
			return nativesync.ErrInvalid
		}
		leaves[e.Name] = ref
		return nil
	}
	for _, e := range root {
		if !e.Group {
			if err := add(e, ""); err != nil {
				return nil, err
			}
			continue
		}
		if !documentUUID.MatchString(e.Name) {
			return nil, nativesync.ErrInvalid
		}
	}
	err = b.visitGroupIndexes(ctx, root, verifyRemote, func(group nativeEntry, files []nativeEntry) error {
		if int64(len(files)) != group.Children {
			return nativesync.ErrInvalid
		}
		for _, f := range files {
			if err := add(f, group.Name); err != nil {
				return err
			}
		}
		if leaves[group.Name+".metadata"].Size <= 0 || leaves[group.Name+".content"].Size <= 0 {
			return nativesync.ErrInvalid
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return leaves, nil
}

// Build immutable references for files changed by an encrypted web action.
// The input contains only data staged under the proxy's own private directory.
func (b *nativeBackend) stageRefs(ctx context.Context, owner *vault.Owner, dir string) (map[string]library.NativeObject, error) {
	out := map[string]library.NativeObject{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, e error) error {
		if e != nil || d.IsDir() {
			return e
		}
		name, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if _, ok := nativePath(name); !ok {
			return nil // A native archive may include tablet-private cache files.
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		ref, err := library.StoreNativeObject(ctx, owner, io.NewSectionReader(f, 0, info.Size()))
		err = errors.Join(err, f.Close())
		if err != nil {
			return err
		}
		out[name] = ref
		return b.remember(ref.Hash, ref)
	})
	return out, err
}

func (b *nativeBackend) Missing(ctx context.Context, ids []string) ([]string, error) {
	missing := []string{}
	if ids == nil {
		// Only advertise a complete root. This also detects a lost relay
		// manifest or local object index instead of returning a false success.
		h, err := b.Head(ctx)
		if err != nil {
			return nil, err
		}
		_, err = b.readGraph(ctx, h.Hash, true)
		return missing, err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, err := b.reference(id); errors.Is(err, os.ErrNotExist) {
			missing = append(missing, id)
		} else if err != nil {
			return nil, err
		}
	}
	return missing, nil
}
