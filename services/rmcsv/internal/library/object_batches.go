package library

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"strings"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

// Keep the single-object fallback scoped to one snapshot operation.
type objectBatches struct {
	access     *vault.Access
	singleOnly bool
}

func (b *objectBatches) fetch(ctx context.Context, entries []entry) (map[string][]byte, error) {
	if b.singleOnly {
		return nil, nil
	}
	sizes := make(map[string]int)
	var ids []string
	total := 0
	repeated := false
	for _, e := range entries {
		if len(e.Chunks) != 1 || e.Size <= 0 || e.Size > wire.MaxBatchObjectBytes {
			continue
		}
		id, size := e.Chunks[0], vault.CiphertextSize(int(e.Size))
		if !wire.ValidID(id) {
			return nil, errors.New("invalid encrypted object address")
		}
		if size > wire.MaxBatchObjectBytes {
			continue
		}
		if sizes[id] != 0 {
			repeated = true
			continue
		}
		ids = append(ids, id)
		sizes[id] = size
		total += size
	}
	if len(ids) == 1 && repeated {
		// Identical uploads may be referenced by several page or attachment names.
		id := ids[0]
		raw, err := getObject(ctx, b.access, id, sizes[id])
		if err != nil {
			return nil, err
		}
		return map[string][]byte{id: raw}, nil
	}
	if len(ids) < 2 {
		return nil, nil
	}
	if len(ids) > wire.MaxBatchObjects {
		return nil, errors.New("too many objects in batch")
	}
	raw, status, err := request(ctx, b.access, b.access.ReadToken, "GET", "/object-batch/"+strings.Join(ids, ","), nil, int64(total))
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		b.singleOnly = true
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) != total {
		return nil, errors.New("incorrect ciphertext batch length")
	}
	result := make(map[string][]byte, len(ids))
	for _, id := range ids {
		n := sizes[id]
		b := raw[:n:n]
		if digest(b) != id {
			return nil, errors.New("encrypted object checksum mismatch")
		}
		result[id], raw = b, raw[n:]
	}
	return result, nil
}

// An entryBatch accepts files as a caller discovers them, retaining at most one
// response. Files are always consumed in order through the ordinary verifier.
type entryBatch struct {
	objects objectBatches
	pending []entry
	visit   func(entry, map[string][]byte) error
}

func newEntryBatch(a *vault.Access, visit func(entry, map[string][]byte) error) *entryBatch {
	return &entryBatch{objects: objectBatches{access: a}, pending: make([]entry, 0, wire.MaxBatchObjects), visit: visit}
}

func (b *entryBatch) add(ctx context.Context, e entry) error {
	b.pending = append(b.pending, e)
	if len(b.pending) == wire.MaxBatchObjects {
		return b.flush(ctx)
	}
	return nil
}

func (b *entryBatch) flush(ctx context.Context) error {
	if err := ctx.Err(); err != nil || len(b.pending) == 0 {
		return err
	}
	chunks, err := b.objects.fetch(ctx, b.pending)
	if err != nil {
		return err
	}
	for _, e := range b.pending {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := b.visit(e, chunks); err != nil {
			return err
		}
	}
	b.pending = b.pending[:0]
	return nil
}

func visitEntryBatches(ctx context.Context, a *vault.Access, entries iter.Seq[entry], visit func(entry, map[string][]byte) error) error {
	batch := newEntryBatch(a, visit)
	for e := range entries {
		if err := batch.add(ctx, e); err != nil {
			return err
		}
	}
	return batch.flush(ctx)
}
