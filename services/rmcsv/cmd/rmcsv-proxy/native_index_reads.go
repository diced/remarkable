package main

import (
	"bytes"
	"context"
	"io"
	"slices"

	"rmcsv/internal/library"
	"rmcsv/internal/nativesync"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

func (b *nativeBackend) index(ctx context.Context, id string) ([]nativeEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ref, err := b.reference(id)
	if err != nil {
		return nil, err
	}
	if entries, ok := b.indexes.get(id, ref.Hash); ok {
		return entries, nil
	}
	return b.fetchIndex(ctx, id)
}

func (b *nativeBackend) fetchIndex(ctx context.Context, id string) ([]nativeEntry, error) {
	blob, err := b.Open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer blob.File.Close()
	info, err := blob.File.Stat()
	if err != nil {
		return nil, err
	}
	return b.parseIndex(id, blob.SHA, blob.File, info.Size())
}

func (b *nativeBackend) parseIndex(id, sha string, data io.Reader, size int64) ([]nativeEntry, error) {
	entries, err := parseNativeIndex(data, size)
	if err != nil {
		return nil, err
	}
	if sha != id && nativeLogical(entries) != id {
		return nil, nativesync.ErrInvalid
	}
	b.indexes.save(id, sha, entries)
	return entries, nil
}

// A missing-object check authenticates even warm indexes. Large indexes keep
// their file-backed reader. Small document indexes share a request.
func (b *nativeBackend) visitGroupIndexes(ctx context.Context, root []nativeEntry, verifyRemote bool, visit func(nativeEntry, []nativeEntry) error) error {
	var owner vault.Owner
	if err := vault.Load(b.state, &owner); err != nil {
		return err
	}
	reader := library.NewNativeBatchReader(&owner)
	for window := range slices.Chunk(root, wire.MaxBatchObjects) {
		var pending []nativeEntry
		var refs []library.NativeObject
		for _, group := range window {
			if !group.Group {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			ref, err := b.reference(group.Hash)
			if err != nil {
				return err
			}
			if ref.Size > nativeIndexLimit {
				return nativesync.ErrLimit
			}
			var files []nativeEntry
			var cached bool
			if !verifyRemote {
				files, cached = b.indexes.get(group.Hash, ref.Hash)
			}
			if !cached && ref.Size <= wire.MaxBatchObjectBytes {
				pending = append(pending, group)
				refs = append(refs, ref)
				continue
			}
			if !cached {
				files, err = b.fetchIndex(ctx, group.Hash)
				if err != nil {
					return err
				}
			}
			if err := visit(group, files); err != nil {
				return err
			}
		}
		if err := reader.Visit(ctx, refs, func(i int, raw []byte) error {
			group := pending[i]
			files, err := b.parseIndex(group.Hash, refs[i].Hash, bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				return err
			}
			return visit(group, files)
		}); err != nil {
			return err
		}
	}
	return nil
}
