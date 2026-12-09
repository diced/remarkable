package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"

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
	return result, nil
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

func FetchNativeObject(ctx context.Context, o *vault.Owner, e NativeObject, dst io.Writer) error {
	if !wire.ValidID(e.Hash) || len(epochKey(&o.Access, e.Epoch)) != 32 || e.Size < 0 || int64(len(e.Chunks)) != (e.Size+chunkSize-1)/chunkSize {
		return errors.New("invalid tablet object reference")
	}
	return streamFile(ctx, &o.Access, epochKey(&o.Access, e.Epoch), entry{Hash: e.Hash, Size: e.Size, Chunks: e.Chunks}, dst)
}
