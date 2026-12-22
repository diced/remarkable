package relay

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"rmcsv/internal/wire"
)

// Rebuildable reader data, never part of the tablet's revision chain. Both
// addresses and version tags are opaque, keyed identifiers made by the reader.
const (
	maxInkRecords = 16384
	maxInkBytes   = 1 << 30
	maxInkRecord  = 32 << 20
	inkTagSize    = 32
	minInkRecord  = inkTagSize + 60 + 4
)

type inkStore struct {
	mu         sync.Mutex
	dir        string
	records    map[string]string
	bytes      int64
	generation string
	// Guarded by the vault stripe alone. The desktop cursor above fences
	// clears, but intentionally stays valid through a batch of PUTs.
	autoInk, lastStamp string
	reset              string
	resetLoaded        bool
}

// This marker sits outside the record directory so a clear remains visible
// across a restart or a quick repopulation of the same document versions.
func (d *inkStore) resetPath() string { return d.dir + ".reset" }

func (d *inkStore) resetLocked() string {
	if !d.resetLoaded {
		raw, err := readSmall(d.resetPath(), 64)
		if err == nil && wire.ValidID(string(raw)) {
			d.reset = string(raw)
		} else if !errors.Is(err, fs.ErrNotExist) {
			// An unreadable marker cannot match an approved generation.
			return "invalid"
		}
		d.resetLoaded = true
	}
	return d.reset
}

// Caller holds the vault stripe. A mismatch with snapshot.InkReset means
// even an offline tablet's formerly shared OCR must no longer be served.
func (m *mcpService) inkReset(vault string) string {
	return m.store.inkFor(vault).resetLocked()
}

// A directory timestamp survives restarts. A changed file is atomically
// renamed into this directory, so individual packets need not be opened.
func (d *inkStore) stamp() string {
	reset := d.resetLocked()
	info, err := os.Stat(d.dir)
	if err != nil {
		return tokenHash("empty handwriting:" + reset)
	}
	return tokenHash("handwriting:" + reset + ":" + strconv.FormatInt(info.ModTime().UnixNano(), 10))
}

// Called with the vault stripe held. Never acquire inkStore.mu here:
// writers acquire it before the stripe to fence stale desktop uploads.
func (m *mcpService) inkGeneration(vault string) string {
	d := m.store.inkFor(vault)
	if d.autoInk == "" {
		d.autoInk = d.stamp()
		d.lastStamp = d.autoInk
	}
	return d.autoInk
}

func (s *Store) changedInkLocked(id string, d *inkStore) {
	stamp := d.stamp()
	if stamp == d.lastStamp {
		// Coarse filesystem clocks can give two renames the same time.
		d.autoInk = randomID()
	} else {
		d.autoInk = stamp
	}
	d.lastStamp = stamp
	s.wakeProposalWatcher(id)
}

func (s *Store) inkFor(id string) *inkStore {
	store, ok := s.ink.Load(id)
	if !ok {
		store, _ = s.ink.LoadOrStore(id, &inkStore{dir: filepath.Join(s.vaultDir(id), "handwriting")})
	}
	return store.(*inkStore)
}

func (d *inkStore) loadLocked() error {
	if d.records != nil {
		return nil
	}
	entries, err := os.ReadDir(d.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(entries) > maxInkRecords {
		return errDamaged
	}
	records := make(map[string]string, len(entries))
	var used int64
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !wire.ValidID(entry.Name()) {
			return errDamaged
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() < minInkRecord || info.Size() > maxInkRecord {
			return errDamaged
		}
		f, err := os.Open(filepath.Join(d.dir, entry.Name()))
		if err != nil {
			return err
		}
		var version [inkTagSize]byte
		_, err = io.ReadFull(f, version[:])
		f.Close()
		if err != nil {
			return err
		}
		records[entry.Name()] = hex.EncodeToString(version[:])
		used += info.Size()
	}
	d.records, d.bytes, d.generation = records, used, randomID()
	return nil
}

func (d *inkStore) usage() (totals, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return totals{}, err
	}
	return totals{int64(len(d.records)), d.bytes}, nil
}

// A clear or a new signed snapshot fences off late requests from older scans.
func (d *inkStore) cursor(head wire.Head) string {
	sum := sha256.Sum256([]byte(d.generation + head.ID()))
	return hex.EncodeToString(sum[:])
}

func (s *Store) serveInk(w http.ResponseWriter, r *http.Request, id, token string, path []string) {
	if len(path) > 1 || (len(path) == 1 && !wire.ValidID(path[0])) {
		http.NotFound(w, r)
		return
	}
	if err := s.authorized(id, token, false); err != nil {
		respondError(w, err)
		return
	}
	d := s.inkFor(id)
	if len(path) == 0 {
		switch r.Method {
		case http.MethodGet:
			d.mu.Lock()
			err := d.loadLocked()
			if err != nil {
				d.mu.Unlock()
				respondError(w, err)
				return
			}
			head, err := s.latest(id)
			if err != nil {
				d.mu.Unlock()
				respondError(w, err)
				return
			}
			index := struct {
				Revision uint64            `json:"revision"`
				Cursor   string            `json:"cursor"`
				Records  map[string]string `json:"records"`
			}{head.Sequence, d.cursor(head), maps.Clone(d.records)}
			d.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(index)
		case http.MethodDelete:
			if err := s.clearInk(id, d, r.Header.Get("X-Rmcsv-Index")); err != nil {
				respondError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			methodError(w, "GET, DELETE")
		}
		return
	}
	switch r.Method {
	case http.MethodGet:
		file, err := os.Open(filepath.Join(d.dir, path[0]))
		if err != nil {
			respondError(w, err)
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() < minInkRecord || info.Size() > maxInkRecord {
			respondError(w, errDamaged)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		_, _ = io.Copy(w, file)
	case http.MethodPut:
		if r.ContentLength > maxInkRecord {
			respondError(w, errTooLarge)
			return
		}
		select {
		case s.uploads <- struct{}{}:
			defer func() { <-s.uploads }()
		default:
			busyFeed(w)
			return
		}
		if err := s.putInk(r, id, d, path[0]); err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		methodError(w, "GET, PUT")
	}
}

func (s *Store) putInk(r *http.Request, id string, d *inkStore, name string) error {
	cursor := r.Header.Get("X-Rmcsv-Index")
	if !wire.ValidID(cursor) {
		return errInvalid
	}
	f, err := os.CreateTemp(s.staging(), ".writing-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	n, err := io.Copy(f, io.LimitReader(r.Body, maxInkRecord+1))
	if err != nil {
		return err
	}
	if n > maxInkRecord {
		return errTooLarge
	}
	if n < minInkRecord {
		return errInvalid
	}
	var tag [inkTagSize]byte
	if _, err = f.ReadAt(tag[:], 0); err != nil {
		return err
	}
	version := hex.EncodeToString(tag[:])
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if err = d.loadLocked(); err != nil {
		return err
	}
	dest := filepath.Join(d.dir, name)
	var old int64
	if _, ok := d.records[name]; ok {
		prior, err := os.Stat(dest)
		if err != nil {
			return err
		}
		old = prior.Size()
	} else if len(d.records) >= maxInkRecords {
		return errMailboxLimit
	}
	if d.bytes-old+n > maxInkBytes {
		return errMailboxLimit
	}
	if err = os.Mkdir(d.dir, 0700); err == nil {
		if err = syncDir(s.vaultDir(id)); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	mu := s.stripe(id)
	mu.Lock()
	defer mu.Unlock()
	tip, err := s.latestLocked(id)
	if err != nil {
		return err
	}
	if d.cursor(tip) != cursor {
		return errConflict
	}
	if d.records[name] == version {
		return syncDir(d.dir)
	}
	if err = os.Rename(f.Name(), dest); err != nil {
		return err
	}
	d.records[name] = version
	d.bytes += n - old
	s.changedInkLocked(id, d)
	return syncDir(d.dir)
}

func (s *Store) clearInk(id string, d *inkStore, cursor string) error {
	// Only the rename needs to be serialized. Old files can be unlinked
	// without blocking searches or new uploads, even for a large index.
	old := filepath.Join(s.staging(), ".creating-"+randomID())
	if err := s.detachInk(id, d, cursor, old); err != nil {
		return err
	}
	return os.RemoveAll(old)
}

func (s *Store) detachInk(id string, d *inkStore, cursor, old string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return err
	}
	// Match putInk's lock order. A commit must not fit between checking
	// the signed revision and moving its index out of service.
	mu := s.stripe(id)
	mu.Lock()
	defer mu.Unlock()
	head, err := s.latestLocked(id)
	if err != nil {
		return err
	}
	if d.cursor(head) != cursor {
		return errConflict
	}
	reset := randomID()
	if err = writeAtomic(d.resetPath(), []byte(reset)); err != nil {
		return err
	}
	d.reset, d.resetLoaded = reset, true
	if err = os.Rename(d.dir, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.changedInkLocked(id, d)
		return err
	}
	s.changedInkLocked(id, d)
	d.records = nil
	return syncDir(s.vaultDir(id))
}
