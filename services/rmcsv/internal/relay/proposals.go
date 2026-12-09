package relay

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"rmcsv/internal/wire"
)

const maxPendingProposals = 32
const proposalSpace = 512 << 20

// A reader can only deposit opaque proposals. Only the tablet writer can inspect
// or retire them; publishing a signed head uses the independent writer API.
func (s *Store) serveProposals(w http.ResponseWriter, r *http.Request, vaultID, proposalID, token string) {
	upload := r.Method == http.MethodPut && proposalID != ""
	if r.Method != http.MethodGet && !upload && !(r.Method == http.MethodDelete && proposalID != "") {
		if proposalID == "" {
			methodError(w, "GET")
		} else {
			methodError(w, "GET, PUT, DELETE")
		}
		return
	}
	if err := s.authorized(vaultID, token, !upload); err != nil {
		respondError(w, err)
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
		if err := s.deposit(vaultID, dir, proposalID, r.Body); err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if proposalID == "" {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			respondError(w, err)
			return
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if !e.Type().IsRegular() || !validHexID(e.Name()) {
				respondError(w, errDamaged)
				return
			}
			names = append(names, e.Name())
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(names)
		return
	}
	name := filepath.Join(dir, proposalID)
	if r.Method == http.MethodDelete {
		mu := s.stripe(vaultID)
		mu.Lock()
		defer mu.Unlock()
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			respondError(w, err)
			return
		}
		if err := syncDir(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			respondError(w, err)
			return
		}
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

func (s *Store) deposit(id, dir, name string, body io.Reader) error {
	f, err := os.CreateTemp(s.staging(), ".writing-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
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
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	mu := s.stripe(id)
	mu.Lock()
	defer mu.Unlock()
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
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || !validHexID(e.Name()) {
			return errDamaged
		}
		total += info.Size()
	}
	if total > proposalSpace {
		return errMailboxLimit
	}
	if err = os.Link(f.Name(), dest); err != nil {
		return err
	}
	return syncDir(dir)
}
