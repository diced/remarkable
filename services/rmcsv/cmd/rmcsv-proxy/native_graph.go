package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// A second annotated copy may have a different UUID and the same original.
// Only consider originals in the verified draft. The normal graph commit
// still authenticates every referenced chunk before signing the new path.
func matchingOriginal(ctx context.Context, files map[string]library.NativeObject, epoch uint64, name string, size int64, src io.Reader) (library.NativeObject, error) {
	var none library.NativeObject
	doc, ext, _ := strings.Cut(name, ".")
	if size < 1<<20 || (ext != "pdf" && ext != "epub") || !documentUUID.MatchString(doc) {
		return none, nil
	}
	var hash string
	for path, ref := range files {
		if ref.Epoch != epoch || ref.Size != size {
			continue
		}
		id, suffix, _ := strings.Cut(path, ".")
		if suffix != ext || !documentUUID.MatchString(id) {
			continue
		}
		// Read at most once, and only if there is a same-size candidate.
		if hash == "" {
			var err error
			hash, err = stagedDigest(ctx, src, size)
			if err != nil {
				return none, err
			}
		}
		if ref.Hash == hash {
			return ref, nil
		}
	}
	return none, nil
}

func stagedDigest(ctx context.Context, src io.Reader, size int64) (string, error) {
	sum := sha256.New()
	n, err := copyStaged(ctx, sum, src, size)
	if err != nil {
		return "", err
	}
	if n < size {
		return "", io.ErrUnexpectedEOF
	}
	if n > size {
		return "", errors.New("staged original grew during read")
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// Build immutable references for files changed by an encrypted web action.
// The input contains only data staged under the proxy's own private directory.
func (b *nativeBackend) stageRefs(ctx context.Context, owner *vault.Owner, dir string, files map[string]library.NativeObject) (map[string]library.NativeObject, error) {
	out := map[string]library.NativeObject{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, e error) error {
		if e != nil || d.IsDir() {
			return e
		}
		if err := ctx.Err(); err != nil {
			return err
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
		ref, err := matchingOriginal(ctx, files, owner.Epoch, name, info.Size(), f)
		if err == nil && ref.Hash == "" {
			// A same-size mismatch may have consumed f. Upload from byte zero.
			ref, err = library.StoreNativeObject(ctx, owner, io.NewSectionReader(f, 0, info.Size()))
		}
		err = errors.Join(err, f.Close(), ctx.Err())
		if err != nil {
			return err
		}
		if ref.Size != info.Size() {
			return io.ErrUnexpectedEOF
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
	// Identical pages can share the same object. Preserve the request order
	// and duplicate misses, but read each local reference only once per call.
	absent := make(map[string]bool)
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		miss, seen := absent[id]
		if !seen {
			_, err := b.reference(id)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			miss = err != nil
			absent[id] = miss
		}
		if miss {
			missing = append(missing, id)
		}
	}
	return missing, nil
}
