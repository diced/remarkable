package relay

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"syscall"

	"rmcsv/internal/wire"
)

func bearer(r *http.Request) string {
	auth := r.Header.Values("Authorization")
	if len(auth) != 1 {
		return ""
	}
	token, ok := strings.CutPrefix(auth[0], "Bearer ")
	if !ok || !validToken(token) {
		return ""
	}
	return token
}

func respondError(w http.ResponseWriter, err error) {
	code := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, errMailboxLimit):
		code = http.StatusTooManyRequests
	case errors.Is(err, errInvalid):
		code = http.StatusBadRequest
	case errors.Is(err, errTooLarge):
		code = http.StatusRequestEntityTooLarge
	case errors.Is(err, errConflict):
		code = http.StatusConflict
	case errors.Is(err, errUnauthorized):
		code = http.StatusUnauthorized
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, errNoHead):
		code = http.StatusNotFound
	case errors.Is(err, syscall.ENOSPC):
		code = http.StatusInsufficientStorage
	}
	http.Error(w, http.StatusText(code), code)
}

func (s *Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Route by exact path. Never redirect a credential-bearing request.
	parts := strings.Split(r.URL.EscapedPath(), "/")
	if len(parts) < 4 || len(parts) > 7 || parts[0] != "" || parts[1] != "v2" || !wire.ValidID(parts[3]) || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	if len(parts) == 4 && parts[2] == "accounts" {
		s.lookupAccount(w, r, parts[3])
		return
	}
	if parts[2] != "vaults" {
		http.NotFound(w, r)
		return
	}
	id := parts[3]
	token := bearer(r)
	if len(parts) >= 5 && parts[4] == "screen" {
		if len(parts) == 6 && parts[5] == "ice" && r.Method == http.MethodGet {
			s.screenICE(w, id, token)
			return
		}
		if len(parts) == 7 && parts[5] == "live" && wire.ValidID(parts[6]) && r.Method == http.MethodPost {
			s.answerScreen(w, r, viewerKey{id, parts[6]}, token)
			return
		}
		if len(parts) == 6 && parts[5] == "receivers" && r.Method == http.MethodGet {
			s.screenReceivers(w, r, id, token)
			return
		}
		if len(parts) == 7 && wire.ValidID(parts[6]) && r.Method == http.MethodGet {
			key := viewerKey{id, parts[6]}
			switch parts[5] {
			case "live":
				s.watchScreen(w, r, key, token)
				return
			case "publish":
				s.publishScreen(w, r, key, token)
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	if len(parts) >= 5 && parts[4] == "handwriting" {
		s.serveInk(w, r, id, token, parts[5:])
		return
	}
	if len(parts) >= 5 && parts[4] == "proposals" {
		if len(parts) == 7 && parts[5] == "watch" && wire.ValidID(parts[6]) {
			s.watchProposals(w, r, id, token, parts[6])
			return
		}
		key, action := "", ""
		switch {
		case len(parts) == 5:
		case len(parts) == 6 && parts[5] == "index":
			action = "index"
		case len(parts) == 6 && wire.ValidID(parts[5]):
			key = parts[5]
		case len(parts) == 7 && wire.ValidID(parts[5]) && parts[6] == "conflict":
			key, action = parts[5], "conflict"
		default:
			http.NotFound(w, r)
			return
		}
		s.serveProposals(w, r, id, key, action, token)
		return
	}
	if len(parts) == 5 && parts[4] == "account" {
		s.registerAccount(w, r, id, token)
		return
	}
	if len(parts) == 5 && parts[4] == "passphrase" {
		s.servePassphrase(w, r, id, token)
		return
	}
	if len(parts) == 6 && parts[4] == "readers" && wire.ValidID(parts[5]) {
		s.serveReaderGrant(w, r, id, parts[5], token)
		return
	}
	if len(parts) >= 6 && parts[4] == "links" && wire.ValidID(parts[5]) {
		if len(parts) == 7 && parts[6] != "request" && parts[6] != "grant" {
			http.NotFound(w, r)
			return
		}
		action := ""
		if len(parts) == 7 {
			action = parts[6]
		}
		s.serveLink(w, r, linkID{id, parts[5]}, action, token)
		return
	}
	if len(parts) > 6 {
		http.NotFound(w, r)
		return
	}
	if len(parts) == 4 {
		if r.Method != http.MethodPut {
			methodError(w, "PUT")
			return
		}
		digest := sha256.Sum256([]byte(token))
		if token == "" || subtle.ConstantTimeCompare(digest[:], s.provision[:]) != 1 {
			respondError(w, errUnauthorized)
			return
		}
		var c credentials
		if err := decodeRecord(r.Body, 1024, &c); err != nil {
			respondError(w, err)
			return
		}
		if err := s.register(id, c); err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	write := r.Method == http.MethodPut
	if !write && r.Method != http.MethodGet {
		methodError(w, "GET, PUT")
		return
	}
	if err := s.authorized(id, token, write); err != nil {
		respondError(w, err)
		return
	}
	switch {
	case len(parts) == 5 && parts[4] == "state":
		if write {
			methodError(w, "GET")
			return
		}
		s.desktopState(w, id)
	case len(parts) == 6 && parts[4] == "events" && wire.ValidID(parts[5]):
		if write {
			methodError(w, "GET")
			return
		}
		s.waitForEvent(w, r, id, parts[5])
	case len(parts) == 5 && parts[4] == "usage":
		if write {
			methodError(w, "GET")
			return
		}
		s.serveUsage(w, r, id)
	case len(parts) == 6 && parts[4] == "object-batch":
		if write {
			methodError(w, "GET")
			return
		}
		s.readBatch(w, r, id, parts[5])
	case len(parts) == 6 && parts[4] == "objects" && wire.ValidID(parts[5]):
		if write {
			s.upload(w, r, id, parts[5])
			return
		}
		f, size, err := s.openObject(id, parts[5], MaxObject)
		if err != nil {
			respondError(w, err)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		_, _ = io.Copy(w, f)
	case len(parts) == 5 && parts[4] == "head":
		if write {
			var h wire.Head
			if err := decodeRecord(r.Body, maxHead, &h); err != nil {
				respondError(w, err)
				return
			}
			if err := s.commit(id, h); err != nil {
				respondError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h, err := s.latest(id)
		writeHead(w, h, err)
	case len(parts) == 6 && parts[4] == "revisions":
		if write {
			methodError(w, "GET")
			return
		}
		if first, last, ok := revisionRange(parts[5]); ok {
			s.readRevisions(w, r, id, first, last)
			return
		}
		n, err := strconv.ParseUint(parts[5], 10, 64)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != parts[5] {
			http.NotFound(w, r)
			return
		}
		h, err := s.revision(id, n)
		writeHead(w, h, err)
	default:
		http.NotFound(w, r)
	}
}

func methodError(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
}

func writeHead(w http.ResponseWriter, h wire.Head, err error) {
	if err != nil {
		respondError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(h)
}

func (s *Store) upload(w http.ResponseWriter, r *http.Request, id, hash string) {
	if r.ContentLength > MaxObject {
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
	if err := s.putObject(id, hash, r.Body); err != nil {
		respondError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
