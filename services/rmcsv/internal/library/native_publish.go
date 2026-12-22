package library

import (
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
	for _, e := range entries {
		next.Entries = append(next.Entries, e)
	}
	slices.SortFunc(next.Entries, func(a, b entry) int { return strings.Compare(a.Path, b.Path) })
	if err = next.validate(); err != nil {
		return err
	}
	if err = verifyNativeFiles(ctx, o, entries, changed); err != nil {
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
	// Stage the native CAS journal after every input has validated but before
	// the first signed write. Invalid tablet requests cannot strand a journal.
	if err := ctx.Err(); err != nil {
		return err
	}
	if beforeCommit != nil {
		if err = beforeCommit(); err != nil {
			return err
		}
	}
	if next.sameFiles(previous) {
		return nil
	}
	return storeManifest(ctx, o, state, &next, nil)
}

// A batch may contain metadata, content and strokes. Queue metadata first
// so the visitor knows which content files describe documents, even when the
// last metadata and the first content share one request.
func verifyNativeFiles(ctx context.Context, o *vault.Owner, entries map[string]entry, changed map[string]bool) error {
	present := func(name string) bool { return entries[name].Size > 0 }
	documents := make(map[string]bool)
	batch := newEntryBatch(&o.Access, func(e entry, chunks map[string][]byte) error {
		read := func(name string, dst any) error {
			descriptor := entries[name]
			if descriptor.Size <= 0 || descriptor.Size > 32<<20 {
				return errors.New("missing or oversized native descriptor")
			}
			raw, err := readDescriptor(ctx, &o.Access, o.Key, descriptor, chunks)
			if err != nil {
				return err
			}
			defer clear(raw)
			return json.Unmarshal(raw, dst)
		}
		switch {
		case isMetadata(e.Path):
			content, err := documentContent(e.Path, present, read)
			if content != "" {
				documents[content] = true
			}
			return err
		case documents[e.Path]:
			return checkContent(e.Path, present, read)
		case changed[e.Path]:
			return streamFileChunks(ctx, &o.Access, o.Key, e, io.Discard, chunks)
		default:
			return nil
		}
	})
	for name, e := range entries {
		if !e.Dir && isMetadata(name) {
			if err := batch.add(ctx, e); err != nil {
				return err
			}
		}
	}
	for name, e := range entries {
		if e.Dir || isMetadata(name) {
			continue
		}
		if !changed[name] {
			stem, ok := strings.CutSuffix(name, ".content")
			if !ok || strings.Contains(stem, "/") || !present(stem+".metadata") {
				continue
			}
		}
		if err := batch.add(ctx, e); err != nil {
			return err
		}
	}
	if err := batch.flush(ctx); err != nil {
		return err
	}
	if len(documents) == 0 {
		return errNoNativeDocuments
	}
	return nil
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
	check := func(e entry, chunks map[string][]byte) error {
		id := strings.TrimSuffix(e.Path, ".metadata")
		cursor := id
		for depth := 0; ; depth++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			if cursor == "" || !nativeID.MatchString(cursor) || depth >= 128 {
				return errors.New("native root omits an active document or folder")
			}
			meta, known := ancestry[cursor]
			if !known {
				src, ok := previous.find(cursor + ".metadata")
				if !ok || src.Dir {
					return errors.New("missing signed native parent")
				}
				var err error
				var raw []byte
				meta, raw, err = readMetadata(ctx, &o.Access, epochKey(&o.Access, previous.Epoch), *src, chunks)
				clear(raw)
				if err != nil {
					return err
				}
				ancestry[cursor] = meta
			}
			if cursor != id && meta.Type != "CollectionType" {
				return errors.New("invalid signed folder hierarchy")
			}
			if meta.Deleted || meta.Parent == "trash" {
				purged[id] = true
				return nil
			}
			cursor = meta.Parent
		}
	}
	// Emptying Trash may omit many documents at once. Batch only exact
	// omissions; read retained ancestors on demand from the same signed root.
	var batch *entryBatch
	for _, e := range previous.Entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id, ok := strings.CutSuffix(e.Path, ".metadata")
		if e.Dir || !ok || !nativeID.MatchString(id) {
			continue
		}
		if _, exists := graph[e.Path]; exists {
			continue
		}
		if batch == nil {
			batch = newEntryBatch(&o.Access, check)
		}
		if err := batch.add(ctx, e); err != nil {
			return nil, err
		}
	}
	if batch != nil {
		if err := batch.flush(ctx); err != nil {
			return nil, err
		}
	}
	return purged, nil
}

func reencryptNative(ctx context.Context, o *vault.Owner, ref NativeObject) (NativeObject, error) {
	if err := ctx.Err(); err != nil {
		return NativeObject{}, err
	}
	// A descriptor or small scene already fits in one authenticated read.
	// Avoid a second 1 MiB buffer and pipe for every file during rotation.
	if ref.Size <= chunkSize {
		e, err := ref.file(&o.Access)
		if err != nil {
			return NativeObject{}, err
		}
		plain, err := readDescriptor(ctx, &o.Access, epochKey(&o.Access, ref.Epoch), e, nil)
		if err != nil {
			return NativeObject{}, err
		}
		defer clear(plain)
		next := NativeObject{Hash: ref.Hash, Size: ref.Size, Epoch: o.Epoch}
		if len(plain) != 0 {
			id, err := putVerified(ctx, o, "chunk", plain)
			if err != nil {
				return NativeObject{}, err
			}
			next.Chunks = []string{id}
		}
		if err := ctx.Err(); err != nil {
			return NativeObject{}, err
		}
		return next, nil
	}
	r, w := io.Pipe()
	readCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		err := FetchNativeObject(readCtx, o, ref, w)
		w.CloseWithError(err)
		done <- err
	}()
	result, err := StoreNativeObject(ctx, o, r)
	// A failed upload can leave the producer blocked on its next GET or
	// pipe write. Stop both before returning control of the owner.
	cancel()
	r.CloseWithError(err)
	readErr := <-done
	if err != nil {
		return NativeObject{}, err
	}
	// StoreNativeObject treats EOF and unexpected EOF as a normal last
	// chunk. An interrupted GET can report either before the file is whole.
	if readErr != nil {
		return NativeObject{}, readErr
	}
	if err := ctx.Err(); err != nil {
		return NativeObject{}, err
	}
	return result, nil
}
