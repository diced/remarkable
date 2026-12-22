package relay

import (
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
	const maxBatchBytes = wire.MaxBatchObjects * wire.MaxBatchObjectBytes
	var out []byte
	select {
	case out = <-s.batchBuffers:
	default:
	}
	defer func() {
		if cap(out) > 0 {
			select {
			case s.batchBuffers <- out[:0]:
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
		// Bound growth as well as length. Doubling a mixed-size batch
		// can otherwise exceed the pool limit on the last few objects.
		start := len(out)
		end := start + int(size)
		if end > cap(out) {
			buf := make([]byte, end, min(maxBatchBytes, max(end, 2*cap(out))))
			copy(buf, out)
			out = buf
		} else {
			out = out[:end]
		}
		_, err = io.ReadFull(f, out[start:])
		f.Close()
		if err != nil {
			respondError(w, err)
			return
		}
	}
	if r.Context().Err() != nil {
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	_, _ = w.Write(out)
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
