package relay

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type totals struct {
	Count int64 `json:"count"`
	Bytes int64 `json:"bytes"`
}

type vaultUsage struct {
	TotalBytes       int64  `json:"totalBytes"`
	Objects          totals `json:"objects"`
	Revisions        totals `json:"revisions"`
	Pending          totals `json:"pending"`
	PendingLimit     totals `json:"pendingLimit"`
	Conflicts        int    `json:"conflicts"`
	PreviewBytes     int64  `json:"previewBytes"`
	Handwriting      totals `json:"handwriting"`
	HandwritingLimit totals `json:"handwritingLimit"`
}

// The relay exclusively owns these directories. A completed write evicts
// just its shard. Concurrent readers share the same cold scan, and a scan
// racing a write cannot put an obsolete result back into the cache.
func (s *Store) measure(dir string) (totals, error) {
	v, ok := s.sizes.Load(dir)
	if !ok {
		v, _ = s.sizes.LoadOrStore(dir, sync.OnceValues(func() (totals, error) { return countFiles(dir) }))
	}
	result, err := v.(func() (totals, error))()
	if err != nil {
		s.sizes.Delete(dir)
	}
	return result, err
}

func countFiles(path string) (totals, error) {
	var sum totals
	d, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer d.Close()
	for {
		batch, err := d.ReadDir(256)
		if err != nil && err != io.EOF {
			return totals{}, err
		}
		for _, entry := range batch {
			if strings.HasPrefix(entry.Name(), ".writing-") {
				continue
			}
			info, e := entry.Info()
			if e != nil {
				return totals{}, e
			}
			if !info.Mode().IsRegular() {
				return totals{}, errDamaged
			}
			sum.Count++
			sum.Bytes += info.Size()
		}
		if err == io.EOF {
			return sum, nil
		}
	}
}

func (s *Store) usage(ctx context.Context, id string) (vaultUsage, error) {
	var u vaultUsage
	dir := filepath.Join(s.vaultDir(id), "objects")
	shards, err := os.ReadDir(dir)
	if err != nil {
		return u, err
	}
	for _, e := range shards {
		if err := ctx.Err(); err != nil {
			return u, err
		}
		if _, err := hex.DecodeString(e.Name()); err != nil || len(e.Name()) != 2 || !e.IsDir() {
			return u, errDamaged
		}
		shard, err := s.measure(filepath.Join(dir, e.Name()))
		if err != nil {
			return u, err
		}
		u.Objects.Count += shard.Count
		u.Objects.Bytes += shard.Bytes
	}
	u.Revisions, err = s.measure(s.revisions(id))
	if err != nil {
		return u, err
	}
	mu := s.stripe(id)
	mu.Lock()
	pending, err := s.proposalIndexLocked(id, true)
	mu.Unlock()
	if err != nil {
		return u, err
	}
	for _, p := range pending {
		u.Pending.Count++
		u.Pending.Bytes += p.size
		u.PreviewBytes += int64(len(p.Preview))
		if p.Conflict {
			u.Conflicts++
		}
	}
	u.Handwriting, err = s.inkFor(id).usage()
	if err != nil {
		return u, err
	}
	u.HandwritingLimit = totals{maxInkRecords, maxInkBytes}
	u.PendingLimit = totals{maxPendingProposals, proposalSpace}
	u.TotalBytes = u.Objects.Bytes + u.Revisions.Bytes + u.Pending.Bytes + u.PreviewBytes + u.Handwriting.Bytes
	return u, nil
}

func (s *Store) serveUsage(w http.ResponseWriter, r *http.Request, id string) {
	u, err := s.usage(r.Context(), id)
	if err != nil {
		respondError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(u)
}
