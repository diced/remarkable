package relay

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"sync"
	"time"

	"rmcsv/internal/wire"
)

const linkLifetime = 5 * time.Minute
const maxLinks = 256
const maxVaultLinks = 8

var errMailboxLimit = errors.New("too many active browser invitations")

type linkID struct{ vault, room string }

type linkRequest struct {
	Reader    string `json:"reader"`
	Proof     string `json:"proof"`
	LoginHash string `json:"login_hash,omitempty"`
}
type linkOpen struct {
	TokenHash string `json:"token_hash"`
}

type mailbox struct {
	tokenHash string
	expires   time.Time
	timer     *time.Timer
	request   *linkRequest
	grant     *wire.Grant
}

type mailboxes struct {
	mu    sync.Mutex
	rooms map[linkID]*mailbox
}

func (m *mailboxes) open(id linkID, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	count := 0
	for key, r := range m.rooms {
		if !now.Before(r.expires) {
			r.timer.Stop()
			delete(m.rooms, key)
		} else if key.vault == id.vault {
			count++
		}
	}
	if r := m.rooms[id]; r != nil {
		if r.tokenHash == tokenHash {
			return nil
		}
		return errConflict
	}
	if len(m.rooms) >= maxLinks || count >= maxVaultLinks {
		return errMailboxLimit
	}
	if m.rooms == nil {
		m.rooms = make(map[linkID]*mailbox)
	}
	r := &mailbox{tokenHash: tokenHash, expires: now.Add(linkLifetime)}
	m.rooms[id] = r
	r.timer = time.AfterFunc(time.Until(r.expires), func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.rooms[id] == r {
			delete(m.rooms, id)
		}
	})
	return nil
}

// current is called under the mailbox lock. Expiry takes effect even if its
// cleanup callback is waiting to run.
func (m *mailboxes) current(id linkID) *mailbox {
	r := m.rooms[id]
	if r != nil && !time.Now().Before(r.expires) {
		delete(m.rooms, id)
		r.timer.Stop()
		return nil
	}
	return r
}

func (m *mailboxes) access(id linkID, browser bool, token string) (*mailbox, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.current(id)
	if r == nil {
		return nil, fs.ErrNotExist
	}
	if browser {
		h := sha256.Sum256([]byte(token))
		if token == "" || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(h[:])), []byte(r.tokenHash)) != 1 {
			return nil, errUnauthorized
		}
	}
	return r, nil
}

// update checks mailbox identity again after reading the HTTP body, so expiring
// or cancelling an invitation also cancels any in-flight mutations.
func (m *mailboxes) update(id linkID, r *mailbox, method, action string, req *linkRequest, grant *wire.Grant) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current(id) != r {
		return nil, fs.ErrNotExist
	}
	switch {
	case method == http.MethodDelete:
		r.timer.Stop()
		delete(m.rooms, id)
	case method == http.MethodGet && action == "request":
		if r.request == nil {
			return nil, fs.ErrNotExist
		}
		return r.request, nil
	case method == http.MethodGet && action == "grant":
		if r.grant == nil {
			return nil, fs.ErrNotExist
		}
		return r.grant, nil
	case req != nil:
		if r.request != nil && *req != *r.request {
			return nil, errConflict
		}
		r.request = req
	case grant != nil:
		if r.request == nil || r.request.Reader != grant.Recipient {
			return nil, errConflict
		}
		if r.grant != nil && !bytes.Equal(r.grant.Signature, grant.Signature) {
			return nil, errConflict
		}
		r.grant = grant
	}
	return nil, nil
}

func (s *Store) serveLink(w http.ResponseWriter, r *http.Request, id linkID, action, token string) {
	write := r.Method == http.MethodPut
	read := r.Method == http.MethodGet
	if action == "" && !write && r.Method != http.MethodDelete {
		methodError(w, "PUT, DELETE")
		return
	}
	if action != "" && !write && !read {
		methodError(w, "GET, PUT")
		return
	}
	browser := (write && action == "request") || (read && action == "grant")
	if !browser {
		if err := s.authorized(id.vault, token, true); err != nil {
			respondError(w, err)
			return
		}
	}
	if write && action == "" {
		var body linkOpen
		if err := decodeRecord(r.Body, 1024, &body); err != nil {
			respondError(w, err)
			return
		}
		if !wire.ValidID(body.TokenHash) {
			respondError(w, errInvalid)
			return
		}
		if err := s.links.open(id, body.TokenHash); err != nil {
			respondError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	room, err := s.links.access(id, browser, token)
	if err != nil {
		respondError(w, err)
		return
	}
	var req *linkRequest
	var grant *wire.Grant
	if write && action == "request" {
		req = new(linkRequest)
		if err = decodeRecord(r.Body, 1024, req); err != nil {
			respondError(w, err)
			return
		}
		if !wire.ValidID(req.Reader) || !wire.ValidID(req.Proof) || (req.LoginHash != "" && !wire.ValidID(req.LoginHash)) {
			respondError(w, errInvalid)
			return
		}
	}
	if write && action == "grant" {
		grant = new(wire.Grant)
		if err = decodeRecord(r.Body, 96<<10, grant); err != nil {
			respondError(w, err)
			return
		}
		if grant.Vault != id.vault || grant.Validate() != nil {
			respondError(w, errInvalid)
			return
		}
	}
	result, err := s.links.update(id, room, r.Method, action, req, grant)
	if err != nil {
		respondError(w, err)
		return
	}
	if result == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
