package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// PublishNative reuses verified ciphertext from the stock sync upload. A signed
// snapshot continues to contain tablet-private files and empty directories which
// are absent from xochitl's transfer graph.
func PublishNative(ctx context.Context, o *vault.Owner, state string, graph map[string]NativeObject, shared func(string) bool, beforeCommit func() error) error {
	if err := CheckPublishCheckpoint(ctx, o); err != nil {
		return err
	}
	previous, err := loadManifest(ctx, &o.Access, o.Checkpoint)
	if err != nil {
		return err
	}
	purged, err := nativePurges(ctx, o, previous, graph)
	if err != nil {
		return err
	}
	entries := map[string]entry{}
	for _, e := range previous.Entries {
		// Remove a purged document's private caches along with its transferable
		// files. The old signed revision retains both, including any ink.
		if purged[nativeDocumentOf(e.Path)] {
			continue
		}
		if !e.Dir && shared(e.Path) {
			if _, ok := graph[e.Path]; !ok {
				continue
			}
		}
		entries[e.Path] = e
	}
	changed := make(map[string]bool)
	for name, ref := range graph {
		if !shared(name) || !wire.ValidID(ref.Hash) || ref.Size < 0 {
			return errors.New("invalid native object mapping")
		}
		if old, ok := entries[name]; ok && old.Hash == ref.Hash && previous.Epoch == o.Epoch {
			continue
		}
		if ref.Epoch != o.Epoch {
			ref, err = reencryptNative(ctx, o, ref)
			if err != nil {
				return err
			}
		} else {
			if _, err := ref.file(&o.Access); err != nil {
				return err
			}
			changed[name] = true
		}
		entries[name] = entry{Path: name, Hash: ref.Hash, Size: ref.Size, Chunks: ref.Chunks}
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if e, ok := entries[dir]; ok && !e.Dir {
				return errors.New("native file conflicts with directory")
			}
			entries[dir] = entry{Path: dir, Dir: true}
		}
	}
	if previous.Epoch != o.Epoch {
		for _, e := range previous.Entries {
			if _, ok := graph[e.Path]; e.Dir || ok {
				continue
			}
			if _, retained := entries[e.Path]; !retained {
				continue
			}
			r, err := reencryptNative(ctx, o, NativeObject{e.Hash, e.Size, e.Chunks, previous.Epoch})
			if err != nil {
				return err
			}
			e.Chunks = r.Chunks
			entries[e.Path] = e
		}
	}
	next := manifest{Version: 2, Epoch: o.Epoch, Entries: make([]entry, 0, len(entries))}
	have := make(map[string]int64, len(entries))
	for _, e := range entries {
		next.Entries = append(next.Entries, e)
		if !e.Dir {
			have[e.Path] = e.Size
		}
	}
	slices.SortFunc(next.Entries, func(a, b entry) int { return strings.Compare(a.Path, b.Path) })
	if err = next.validate(); err != nil {
		return err
	}
	uploads := newEntryBatch(&o.Access, func(e entry, chunks map[string][]byte) error {
		return streamFileChunks(ctx, &o.Access, o.Key, e, io.Discard, chunks)
	})
	sharedBatch, err := nativeVerificationBatch(ctx, &uploads.objects, entries, changed)
	if err != nil {
		return err
	}
	if err = checkNativeDescriptors(have, func(names []string, content bool) ([]string, error) {
		batch := sharedBatch
		if batch == nil {
			files := make([]entry, len(names))
			for i, name := range names {
				files[i] = entries[name]
			}
			var err error
			if batch, err = uploads.objects.fetch(ctx, files); err != nil {
				return nil, err
			}
		}
		return descriptorTypes(names, content, func(name string, dst any) error {
			e := entries[name]
			if e.Size <= 0 || e.Size > 32<<20 {
				return errors.New("missing or oversized native descriptor")
			}
			var raw bytes.Buffer
			if err := streamFileChunks(ctx, &o.Access, o.Key, e, &raw, batch); err != nil {
				return err
			}
			// This descriptor just passed the same chunk and file hash checks
			// as a new upload. Do not download it a second time.
			delete(changed, name)
			defer clear(raw.Bytes())
			return json.Unmarshal(raw.Bytes(), dst)
		})
	}); err != nil {
		if !errors.Is(err, errNoNativeDocuments) {
			return err
		}
		// An empty Documents collection is valid after the final native
		// Trash purge. Do not turn still-present signed documents into folders.
		for _, e := range previous.Entries {
			id, ok := strings.CutSuffix(e.Path, ".metadata")
			if !ok || !nativeID.MatchString(id) || purged[id] {
				continue
			}
			m, raw, readErr := readMetadata(ctx, &o.Access, epochKey(&o.Access, previous.Epoch), e, nil)
			clear(raw)
			if readErr != nil {
				return readErr
			}
			if m.Type == "DocumentType" {
				return err
			}
		}
	}
	for name := range changed {
		if sharedBatch != nil {
			err = uploads.visit(entries[name], sharedBatch)
		} else {
			err = uploads.add(ctx, entries[name])
		}
		if err != nil {
			return err
		}
	}
	if err = uploads.flush(ctx); err != nil {
		return err
	}
	// Stage the native CAS journal after every input has validated but before
	// the first signed write. Invalid tablet requests cannot strand a journal.
	if beforeCommit != nil {
		if err = beforeCommit(); err != nil {
			return err
		}
	}
	if previous.Epoch == o.Epoch && slices.EqualFunc(previous.Entries, next.Entries, func(a, b entry) bool {
		return a.Path == b.Path && a.Dir == b.Dir && a.Hash == b.Hash && a.Size == b.Size && slices.Equal(a.Chunks, b.Chunks)
	}) {
		return nil
	}
	return storeManifest(ctx, o, state, &next, nil)
}

// Small libraries can verify the descriptors and a new stroke in one round
// trip. Larger sets keep the normal streaming batches and memory bound.
func nativeVerificationBatch(ctx context.Context, batches *objectBatches, entries map[string]entry, changed map[string]bool) (map[string][]byte, error) {
	var files []entry
	for name, e := range entries {
		if len(e.Chunks) != 1 || e.Size > wire.MaxBatchObjectBytes {
			continue
		}
		descriptor := !strings.Contains(name, "/") && (strings.HasSuffix(name, ".metadata") || strings.HasSuffix(name, ".content"))
		if !descriptor && !changed[name] {
			continue
		}
		if len(files) == wire.MaxBatchObjects {
			return nil, nil
		}
		files = append(files, e)
	}
	return batches.fetch(ctx, files)
}

func nativeDocumentOf(name string) string {
	top, _, _ := strings.Cut(name, "/")
	id, _, _ := strings.Cut(top, ".")
	if nativeID.MatchString(id) {
		return id
	}
	return ""
}

// A missing item is a native purge only when the *previous signed snapshot*
// already placed it in Trash. A client cannot trash and erase an active item
// by omitting its metadata in a single checkout.
func nativePurges(ctx context.Context, o *vault.Owner, previous *manifest, graph map[string]NativeObject) (map[string]bool, error) {
	purged := map[string]bool{}
	ancestry := map[string]nativeMetadata{}
	for _, e := range previous.Entries {
		id, ok := strings.CutSuffix(e.Path, ".metadata")
		if e.Dir || !ok || !nativeID.MatchString(id) {
			continue
		}
		if _, exists := graph[e.Path]; exists {
			continue
		}
		cursor := id
		for depth := 0; ; depth++ {
			if cursor == "" || !nativeID.MatchString(cursor) || depth >= 128 {
				return nil, errors.New("native root omits an active document or folder")
			}
			meta, known := ancestry[cursor]
			if !known {
				src, ok := previous.find(cursor + ".metadata")
				if !ok || src.Dir {
					return nil, errors.New("missing signed native parent")
				}
				var err error
				var raw []byte
				meta, raw, err = readMetadata(ctx, &o.Access, epochKey(&o.Access, previous.Epoch), *src, nil)
				clear(raw)
				if err != nil {
					return nil, err
				}
				ancestry[cursor] = meta
			}
			if cursor != id && meta.Type != "CollectionType" {
				return nil, errors.New("invalid signed folder hierarchy")
			}
			if meta.Deleted || meta.Parent == "trash" {
				purged[id] = true
				break
			}
			cursor = meta.Parent
		}
	}
	return purged, nil
}

func reencryptNative(ctx context.Context, o *vault.Owner, ref NativeObject) (NativeObject, error) {
	r, w := io.Pipe()
	go func() { w.CloseWithError(FetchNativeObject(ctx, o, ref, w)) }()
	result, err := StoreNativeObject(ctx, o, r)
	r.CloseWithError(err)
	return result, err
}
