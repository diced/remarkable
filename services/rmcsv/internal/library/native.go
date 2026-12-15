package library

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// NativeObject is a tablet-private mapping between an immutable native file and
// its authenticated encrypted chunks. Its hashes and filenames stay on the endpoint.
type NativeObject struct {
	Hash   string
	Size   int64
	Chunks []string
	Epoch  uint64
}

func NativeFiles(ctx context.Context, o *vault.Owner) (map[string]NativeObject, error) {
	draft, err := NativeDraft(ctx, o)
	if err != nil {
		return nil, err
	}
	return draft.Files, nil
}

// NativeChanges tracks the current snapshot plus accepted website edits.
// Charge each proposal before merging it so one oversized upload cannot
// prevent unrelated edits from reaching the tablet.
type NativeChanges struct {
	Files        map[string]NativeObject
	count, bytes int
}

func NativeDraft(ctx context.Context, o *vault.Owner) (*NativeChanges, error) {
	if err := CheckPublishCheckpoint(ctx, o); err != nil {
		return nil, err
	}
	m, err := loadManifest(ctx, &o.Access, o.Checkpoint)
	if err != nil {
		return nil, err
	}
	result := make(map[string]NativeObject)
	for _, e := range m.Entries {
		if !e.Dir {
			result[e.Path] = NativeObject{e.Hash, e.Size, e.Chunks, m.Epoch}
		}
	}
	return &NativeChanges{Files: result, count: len(m.Entries), bytes: m.encodedSize}, nil
}

func (d *NativeChanges) Merge(refs map[string]NativeObject) error {
	count, size := d.count, d.bytes
	dirs := make(map[string]bool)
	for name, ref := range refs {
		if old, ok := d.Files[name]; ok {
			count--
			size -= encodedEntrySize(name, old)
		}
		count++
		size += encodedEntrySize(name, ref)
		// Website edits replace top-level metadata or create a fresh UUID.
		// All directories under a new UUID are new to this snapshot.
		for dir := path.Dir(name); dir != "." && !dirs[dir]; dir = path.Dir(dir) {
			dirs[dir] = true
			count++
			size += encodedEntrySize(dir, NativeObject{})
		}
		if count > maxSnapshotEntries || size > vault.MaxPlaintext {
			return ErrInvalidProposal
		}
	}
	for name, ref := range refs {
		d.Files[name] = ref
	}
	d.count, d.bytes = count, size
	return nil
}

func encodedEntrySize(name string, ref NativeObject) int {
	raw, _ := json.Marshal(entry{Path: name, Dir: ref.Hash == "", Hash: ref.Hash, Size: ref.Size, Chunks: ref.Chunks})
	return len(raw) + 1 // include the comma between entries
}

// Native PUT completes only after each chunk has been uploaded and read back.
func StoreNativeObject(ctx context.Context, o *vault.Owner, r io.Reader) (NativeObject, error) {
	out := NativeObject{Epoch: o.Epoch}
	size := int64(chunkSize)
	if section, ok := r.(*io.SectionReader); ok {
		size = max(1, min(size, section.Size()))
	}
	buf := make([]byte, size)
	defer clear(buf)
	sum := sha256.New()
	for {
		n, err := io.ReadFull(r, buf)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return out, err
		}
		if n > 0 {
			id, e := putVerified(ctx, o, "chunk", buf[:n])
			if e != nil {
				return out, e
			}
			sum.Write(buf[:n])
			out.Chunks = append(out.Chunks, id)
			out.Size += int64(n)
		}
		if err != nil {
			break
		}
	}
	out.Hash = hex.EncodeToString(sum.Sum(nil))
	return out, nil
}

func (ref NativeObject) file(a *vault.Access) (entry, error) {
	if !wire.ValidID(ref.Hash) || len(epochKey(a, ref.Epoch)) != 32 || ref.Size < 0 || int64(len(ref.Chunks)) != (ref.Size+chunkSize-1)/chunkSize {
		return entry{}, errors.New("invalid tablet object reference")
	}
	return entry{Hash: ref.Hash, Size: ref.Size, Chunks: ref.Chunks}, nil
}

func FetchNativeObject(ctx context.Context, o *vault.Owner, ref NativeObject, dst io.Writer) error {
	e, err := ref.file(&o.Access)
	if err != nil {
		return err
	}
	return streamFile(ctx, &o.Access, epochKey(&o.Access, ref.Epoch), e, dst)
}

// NativeBatchReader retrieves small immutable native objects for one graph walk.
// A legacy relay is probed just once. Larger files use FetchNativeObject.
type NativeBatchReader struct{ batches objectBatches }

func NewNativeBatchReader(o *vault.Owner) *NativeBatchReader {
	return &NativeBatchReader{objectBatches{access: &o.Access}}
}

// Visit passes each verified file to visit and clears its plaintext after the callback.
func (r *NativeBatchReader) Visit(ctx context.Context, refs []NativeObject, visit func(int, []byte) error) error {
	if len(refs) > wire.MaxBatchObjects {
		return errors.New("too many native objects in batch")
	}
	a := r.batches.access
	entries := make([]entry, len(refs))
	for i, ref := range refs {
		e, err := ref.file(a)
		if err != nil {
			return err
		}
		if e.Size > wire.MaxBatchObjectBytes {
			return errors.New("native object exceeds batch limit")
		}
		entries[i] = e
	}
	chunks, err := r.batches.fetch(ctx, entries)
	if err != nil {
		return err
	}
	for i, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		var plain bytes.Buffer
		plain.Grow(int(e.Size))
		err := streamFileChunks(ctx, a, epochKey(a, refs[i].Epoch), e, &plain, chunks)
		if err == nil {
			err = visit(i, plain.Bytes())
		}
		clear(plain.Bytes())
		if err != nil {
			return err
		}
	}
	return nil
}
