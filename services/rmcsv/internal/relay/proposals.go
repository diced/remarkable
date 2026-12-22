package relay

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"rmcsv/internal/wire"
)

const maxPendingProposals = 32
const proposalSpace = 512 << 20

type proposalEntry struct {
	ID       string `json:"id"`
	Preview  []byte `json:"preview,omitempty"`
	Conflict bool   `json:"conflict,omitempty"`
	mtime    time.Time
	size     int64
}

func (s *Store) serveProposals(w http.ResponseWriter, r *http.Request, vaultID, proposalID, action, token string) {
	writeOnly := (proposalID == "" && action != "index") || action == "conflict"
	if err := s.authorized(vaultID, token, writeOnly); err != nil {
		respondError(w, err)
		return
	}
	list := proposalID == ""
	upload := !list && action == "" && r.Method == http.MethodPut
	if (list && r.Method != http.MethodGet) || (action == "conflict" && r.Method != http.MethodPut) || (!list && action == "" && !upload && r.Method != http.MethodDelete && r.Method != http.MethodGet) {
		switch {
		case list:
			methodError(w, "GET")
		case action == "conflict":
			methodError(w, "PUT")
		default:
			methodError(w, "GET, PUT, DELETE")
		}
		return
	}
	dir := filepath.Join(s.vaultDir(vaultID), "proposals")
	if upload {
		if r.ContentLength > wire.MaxProposalSize {
			respondError(w, errTooLarge)
			return
		}
		select {
		case s.uploads <- struct{}{}:
			defer func() { <-s.uploads }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Busy", http.StatusServiceUnavailable)
			return
		}
		var preview []byte
		if values := r.Header.Values("X-Rmcsv-Change-Preview"); len(values) > 0 {
			const max = wire.MaxProposalHeader + wire.MinProposalSize
			if len(values) != 1 || len(values[0]) > base64.StdEncoding.EncodedLen(max) {
				respondError(w, errInvalid)
				return
			}
			b, err := base64.StdEncoding.Strict().DecodeString(values[0])
			if err != nil || len(b) < wire.MinProposalSize || len(b) > max {
				respondError(w, errInvalid)
				return
			}
			preview = b
		}
		if err := s.deposit(vaultID, dir, proposalID, r.Body, preview, nil); err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	infoDir := filepath.Join(s.vaultDir(vaultID), "proposal-info")
	if list {
		mu := s.stripe(vaultID)
		mu.Lock()
		index, err := s.proposalIndexLocked(vaultID, action == "index")
		mu.Unlock()
		if err != nil {
			respondError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if action == "index" {
			_ = json.NewEncoder(w).Encode(index)
		} else {
			names := make([]string, 0, len(index))
			for _, entry := range index {
				names = append(names, entry.ID)
			}
			_ = json.NewEncoder(w).Encode(names)
		}
		return
	}
	name := filepath.Join(dir, proposalID)
	marker := filepath.Join(infoDir, proposalID+".conflict")
	if action == "conflict" || r.Method == http.MethodDelete {
		mu := s.stripe(vaultID)
		mu.Lock()
		defer mu.Unlock()
		if action == "conflict" {
			if _, err := os.Stat(name); err != nil {
				respondError(w, err)
				return
			}
			if err := os.MkdirAll(infoDir, 0700); err != nil {
				respondError(w, err)
				return
			}
			if err := writeAtomic(marker, nil); err != nil {
				respondError(w, err)
				return
			}
			if err := syncDir(filepath.Dir(infoDir)); err != nil {
				respondError(w, err)
				return
			}
		} else {
			if err := s.authorized(vaultID, token, true); err != nil {
				if !errors.Is(err, errUnauthorized) {
					respondError(w, err)
					return
				}
				if _, err := os.Stat(marker); err != nil {
					respondError(w, errUnauthorized)
					return
				}
			}
			if err := removeOptional(name); err != nil {
				respondError(w, err)
				return
			}
			if err := syncDir(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
				respondError(w, err)
				return
			}
			for _, suffix := range []string{".preview", ".conflict"} {
				if err := removeOptional(filepath.Join(infoDir, proposalID+suffix)); err != nil {
					respondError(w, err)
					return
				}
			}
			if err := syncDir(infoDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
				respondError(w, err)
				return
			}
		}
		s.wakeTablet(vaultID)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f, err := os.Open(name)
	if err != nil {
		respondError(w, err)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < wire.MinProposalSize || info.Size() > wire.MaxProposalSize {
		respondError(w, errDamaged)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	_, _ = io.Copy(w, f)
}

func (s *Store) deposit(id, dir, name string, body io.Reader, preview []byte, authorize func() error) error {
	f, err := os.CreateTemp(s.staging(), ".writing-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, wire.MaxProposalSize+1))
	if err == nil && n > wire.MaxProposalSize {
		err = errTooLarge
	}
	if err == nil && n < wire.MinProposalSize {
		err = errInvalid
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		return err
	}
	mu := s.stripe(id)
	mu.Lock()
	defer mu.Unlock()
	if authorize != nil {
		if err := authorize(); err != nil {
			return err
		}
	}
	if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err = syncDir(filepath.Dir(dir)); err != nil {
		return err
	}
	dest := filepath.Join(dir, name)
	existing, err := os.Open(dest)
	if err == nil {
		defer existing.Close()
		other := sha256.New()
		length, err := io.Copy(other, io.LimitReader(existing, wire.MaxProposalSize+1))
		if err != nil {
			return err
		}
		if length != n || !bytes.Equal(other.Sum(nil), h.Sum(nil)) {
			return errConflict
		}
		return syncDir(dir)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) >= maxPendingProposals {
		return errMailboxLimit
	}
	total := n
	mtime := time.Now()
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || !wire.ValidID(e.Name()) {
			return errDamaged
		}
		total += info.Size()
		if !mtime.After(info.ModTime()) {
			mtime = info.ModTime().Add(time.Millisecond)
		}
	}
	if total > proposalSpace {
		return errMailboxLimit
	}
	infoDir := filepath.Join(filepath.Dir(dir), "proposal-info")
	if err := os.MkdirAll(infoDir, 0700); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(dir)); err != nil {
		return err
	}
	previewPath := filepath.Join(infoDir, name+".preview")
	if len(preview) > 0 {
		if err := writeAtomic(previewPath, preview); err != nil {
			return err
		}
	} else if err := removeOptional(previewPath); err != nil {
		return err
	}
	if err := removeOptional(filepath.Join(infoDir, name+".conflict")); err != nil {
		return err
	}
	if err := syncDir(infoDir); err != nil {
		return err
	}
	if err := os.Chtimes(f.Name(), mtime, mtime); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = os.Link(f.Name(), dest); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	s.wakeTablet(id)
	return nil
}

func removeOptional(name string) error {
	err := os.Remove(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Both reads and storage accounting open the optional preview so an
// unreadable file cannot be mistaken for an absent one. The vault stripe
// keeps the file stable between Stat and ReadFull.
func proposalPreview(path string, readBody bool) ([]byte, int64, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	n := info.Size()
	if !info.Mode().IsRegular() || n < wire.MinProposalSize || n > wire.MaxProposalHeader+wire.MinProposalSize {
		return nil, 0, errDamaged
	}
	if !readBody {
		return nil, n, nil
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(f, body); err != nil {
		return nil, 0, err
	}
	return body, n, nil
}

// The tablet's list and long poll only need IDs and conflict flags.
func (s *Store) proposalIndexLocked(id string, includePreviews bool) ([]proposalEntry, error) {
	dir := s.vaultDir(id)
	infoDir := filepath.Join(dir, "proposal-info")
	files, err := os.ReadDir(filepath.Join(dir, "proposals"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	result := make([]proposalEntry, 0, len(files))
	for _, file := range files {
		info, err := file.Info()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || !wire.ValidID(file.Name()) {
			return nil, errDamaged
		}
		prefix := filepath.Join(infoDir, file.Name())
		var preview []byte
		if includePreviews {
			preview, _, err = proposalPreview(prefix+".preview", true)
			if err != nil {
				return nil, err
			}
		}
		_, err = os.Stat(prefix + ".conflict")
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		result = append(result, proposalEntry{ID: file.Name(), Preview: preview, Conflict: err == nil, mtime: info.ModTime(), size: info.Size()})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].mtime.Equal(result[j].mtime) {
			return result[i].ID < result[j].ID
		}
		return result[i].mtime.Before(result[j].mtime)
	})
	return result, nil
}

// The writer holds the vault stripe while checking the cursor and subscribing,
// so an upload racing a reconnect cannot fall between the two.
func (s *Store) watchProposals(w http.ResponseWriter, r *http.Request, id, token, cursor string) {
	if r.Method != http.MethodGet {
		methodError(w, "GET")
		return
	}
	if err := s.authorized(id, token, true); err != nil {
		respondError(w, err)
		return
	}
	timer := time.NewTimer(50 * time.Second)
	defer timer.Stop()
	mu := s.stripe(id)
	expired := false
	details := r.Header.Get("X-Rmcsv-Watch-Details") == "1"
	for {
		mu.Lock()
		index, err := s.proposalIndexLocked(id, false)
		if err != nil {
			mu.Unlock()
			respondError(w, err)
			return
		}
		h := sha256.New()
		for _, entry := range index {
			io.WriteString(h, entry.ID)
			if entry.Conflict {
				h.Write([]byte{1})
			} else {
				h.Write([]byte{0})
			}
		}
		// A changed sharing selection wakes the tablet even with an empty
		// proposal queue. Its own automatic snapshot PUT keeps this cursor.
		var selection string
		if m, ok := r.Context().Value(mcpWatchKey{}).(*mcpService); ok {
			if g, err := m.loadGrant(id); err == nil && g.autoRefresh() {
				io.WriteString(h, "chatgpt:"+g.Connection+":"+g.AutoSelection)
				if g.All {
					io.WriteString(h, ":projection:"+strconv.Itoa(wire.MCPProjectionVersion))
					if details && len(index) == 0 {
						selection = hex.EncodeToString(h.Sum(nil))
					}
					io.WriteString(h, ":ink:"+m.inkGeneration(id))
				}
			}
		}
		current := hex.EncodeToString(h.Sum(nil))
		if expired || current != cursor {
			// Keep the long-poll cursor identical for all clients. Only an
			// empty queue can carry the optional selection and checkpoint
			// hint. A native commit alone must never wake this poll.
			if selection != "" {
				if head, err := s.latestLocked(id); err == nil {
					current += ":" + selection + ":" + head.ID()
				}
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, current)
			return
		}
		wait := make(chan struct{})
		if _, loaded := s.proposalWake.LoadOrStore(id, wait); loaded {
			mu.Unlock()
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		mu.Unlock()
		select {
		case <-r.Context().Done():
		case <-timer.C:
			expired = true
		case <-wait:
		}
		s.proposalWake.CompareAndDelete(id, wait)
		if r.Context().Err() != nil {
			return
		}
	}
}

func (s *Store) wakeTablet(id string) {
	s.changedLocked(id, "proposals")
	s.wakeProposalWatcher(id)
}

// Handwriting only invalidates the All share. It must not feed back into
// desktop library notifications or create a new signed tablet revision.
func (s *Store) wakeProposalWatcher(id string) {
	if wait, ok := s.proposalWake.LoadAndDelete(id); ok {
		close(wait.(chan struct{}))
	}
}
