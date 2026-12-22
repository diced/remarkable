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

type sizeScan struct {
	once sync.Once
	sum  totals
	err  error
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

// Concurrent readers share one cold scan. Publish its immutable totals only
// if the scan still owns this entry. A racing write may have evicted it.
func (s *Store) measure(dir string) (totals, error) {
	v, ok := s.sizes.Load(dir)
	if !ok {
		v, _ = s.sizes.LoadOrStore(dir, &sizeScan{})
	}
	if sum, ready := v.(totals); ready {
		return sum, nil
	}
	scan := v.(*sizeScan)
	scan.once.Do(func() {
		scan.sum, scan.err = countFiles(dir)
		if scan.err != nil {
			s.sizes.CompareAndDelete(dir, scan)
		} else {
			s.sizes.CompareAndSwap(dir, scan, scan.sum)
		}
	})
	return scan.sum, scan.err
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
	if err := s.measurePending(id, &u); err != nil {
		return u, err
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

func (s *Store) measurePending(id string, u *vaultUsage) error {
	mu := s.stripe(id)
	mu.Lock()
	defer mu.Unlock()
	pending, err := s.proposalIndexLocked(id, false)
	if err != nil {
		return err
	}
	infoDir := filepath.Join(s.vaultDir(id), "proposal-info")
	for _, p := range pending {
		_, size, err := proposalPreview(filepath.Join(infoDir, p.ID+".preview"), false)
		if err != nil {
			return err
		}
		u.Pending.Count++
		u.Pending.Bytes += p.size
		u.PreviewBytes += size
		if p.Conflict {
			u.Conflicts++
		}
	}
	return nil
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
