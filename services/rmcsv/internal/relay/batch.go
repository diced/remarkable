package relay

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"rmcsv/internal/wire"
)

func batchObjectIDs(path string) []string {
	if len(path) > wire.MaxBatchObjects*65-1 {
		return nil
	}
	ids := strings.Split(path, ",")
	if len(ids) < 2 {
		return nil
	}
	for _, id := range ids {
		if !wire.ValidID(id) {
			return nil
		}
	}
	return ids
}

// Validate the whole response before sending a successful status. Lookups
// stay scoped to the same authenticated vault as single-object GETs.
func (s *Store) readBatch(w http.ResponseWriter, r *http.Request, vault, path string) {
	ids := batchObjectIDs(path)
	if ids == nil {
		http.NotFound(w, r)
		return
	}
	// Reuse at most two full batch buffers. Concurrent requests can still
	// proceed independently when both are in use.
	var out *bytes.Buffer
	select {
	case out = <-s.batchBuffers:
	default:
		out = new(bytes.Buffer)
	}
	defer func() {
		if out.Cap() <= wire.MaxBatchObjects*wire.MaxBatchObjectBytes {
			out.Reset()
			select {
			case s.batchBuffers <- out:
			default:
			}
		}
	}()
	for _, id := range ids {
		if r.Context().Err() != nil {
			return
		}
		f, size, err := s.openObject(vault, id, wire.MaxBatchObjectBytes)
		if err != nil {
			respondError(w, err)
			return
		}
		// Each open file has a bounded, known size. Read directly into the
		// response, avoiding a streaming buffer per object.
		out.Grow(int(size))
		chunk := out.AvailableBuffer()[:size]
		_, err = io.ReadFull(f, chunk)
		f.Close()
		if err != nil {
			respondError(w, err)
			return
		}
		out.Write(chunk)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(out.Len()))
	_, _ = out.WriteTo(w)
}

func revisionRange(path string) (uint64, uint64, bool) {
	lo, hi, ok := strings.Cut(path, "-")
	if !ok {
		return 0, 0, false
	}
	first, err := strconv.ParseUint(lo, 10, 64)
	last, err2 := strconv.ParseUint(hi, 10, 64)
	return first, last, err == nil && err2 == nil && first > 0 && last > first &&
		last-first < wire.MaxBatchRevisions && strconv.FormatUint(first, 10) == lo && strconv.FormatUint(last, 10) == hi
}

func (s *Store) readRevisions(w http.ResponseWriter, r *http.Request, vault string, first, last uint64) {
	heads := make([]wire.Head, 0, last-first+1)
	for i := range last - first + 1 {
		if r.Context().Err() != nil {
			return
		}
		head, err := s.revision(vault, first+i)
		if err != nil {
			respondError(w, err)
			return
		}
		heads = append(heads, head)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(heads)
}
