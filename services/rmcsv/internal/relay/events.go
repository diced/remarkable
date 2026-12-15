package relay

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path/filepath"
	"time"

	"rmcsv/internal/wire"
)

// The cursor is only a wake-up hint. New processes issue fresh cursors, so
// reconnecting clients always reread the signed state after a restart.
type desktopFeed struct {
	cursor  string
	kind    string
	wake    chan struct{}
	readers int
}

func randomID() string {
	var id [32]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func (s *Store) feedLocked(id string) *desktopFeed {
	if v, ok := s.feeds.Load(id); ok {
		return v.(*desktopFeed)
	}
	f := &desktopFeed{cursor: randomID(), wake: make(chan struct{})}
	s.feeds.Store(id, f)
	return f
}

func (s *Store) changedLocked(id, kind string) {
	if v, ok := s.feeds.Load(id); ok {
		f := v.(*desktopFeed)
		f.kind = kind
		f.cursor = randomID()
		close(f.wake)
		f.wake = make(chan struct{})
	}
}

func (s *Store) queue(id string) ([]proposalEntry, error) {
	dir := s.vaultDir(id)
	return proposalIndex(filepath.Join(dir, "proposals"), filepath.Join(dir, "proposal-info"))
}

func (s *Store) desktopState(w http.ResponseWriter, id string) {
	var state struct {
		Cursor    string          `json:"cursor"`
		Head      wire.Head       `json:"head"`
		Proposals []proposalEntry `json:"proposals"`
	}
	// A commit or proposal retirement cannot split this snapshot. Never
	// hold the stripe while waiting for a slow client to read the response.
	mu := s.stripe(id)
	mu.Lock()
	head, err := s.latestLocked(id)
	if err == nil {
		state.Head = head
		state.Proposals, err = s.queue(id)
		state.Cursor = s.feedLocked(id).cursor
	}
	mu.Unlock()
	if err != nil {
		respondError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(state)
}

func (s *Store) waitForEvent(w http.ResponseWriter, r *http.Request, id, cursor string) {
	mu := s.stripe(id)
	mu.Lock()
	f := s.feedLocked(id)
	if f.cursor != cursor {
		mu.Unlock()
		writeEvent(w, "resync")
		return
	}
	// Read the cursor and subscribe under the same lock as publication.
	// All waiting desktops share one channel, separate from the tablet.
	if f.readers >= 16 {
		mu.Unlock()
		busyFeed(w)
		return
	}
	select {
	case s.observers <- struct{}{}:
	default:
		mu.Unlock()
		busyFeed(w)
		return
	}
	f.readers++
	wake := f.wake
	mu.Unlock()
	timeout := time.NewTimer(50 * time.Second)
	defer timeout.Stop()
	select {
	case <-r.Context().Done():
	case <-timeout.C:
	case <-wake:
	}
	mu.Lock()
	f.readers--
	kind, changed := f.kind, f.cursor != cursor
	mu.Unlock()
	<-s.observers
	if r.Context().Err() != nil {
		return
	}
	if changed {
		writeEvent(w, kind)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func busyFeed(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	w.WriteHeader(http.StatusTooManyRequests)
}

func writeEvent(w http.ResponseWriter, kind string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"kind": kind})
}
