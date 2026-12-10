package relay

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"rmcsv/internal/wire"
)

// Only the latest signed, encrypted frame is kept. Both reader interest and
// unattended frames expire without relying on either side to disconnect cleanly.
type screenSlot struct {
	demand, expires, nativeUntil, snapshotUntil time.Time
	data                                        []byte
	timer                                       *time.Timer
}
type screenStreams struct {
	mu    sync.Mutex
	slots map[string]*screenSlot
}

func (ss *screenStreams) expiry(id string, s *screenSlot) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.slots[id] != s {
		return
	}
	now := time.Now()
	if !now.Before(s.expires) {
		s.data = nil
	}
	next := s.demand
	if s.nativeUntil.After(next) {
		next = s.nativeUntil
	}
	if s.snapshotUntil.After(next) {
		next = s.snapshotUntil
	}
	if s.data != nil && (next.Before(now) || s.expires.Before(next)) {
		next = s.expires
	}
	if !now.Before(next) {
		delete(ss.slots, id)
		return
	}
	s.timer.Reset(next.Sub(now))
}

// Caller holds ss.mu. Slots expire when both the viewer and tablet leases lapse.
func (ss *screenStreams) slot(id string) *screenSlot {
	if entry := ss.slots[id]; entry != nil {
		return entry
	}
	if len(ss.slots) >= 32 {
		return nil
	}
	if ss.slots == nil {
		ss.slots = make(map[string]*screenSlot)
	}
	entry := &screenSlot{}
	ss.slots[id] = entry
	entry.timer = time.AfterFunc(8*time.Second, func() { ss.expiry(id, entry) })
	return entry
}

func (s *Store) serveScreen(w http.ResponseWriter, r *http.Request, id, token string, after int64) {
	write := r.Method != http.MethodGet
	if err := s.authorized(id, token, write); err != nil {
		respondError(w, err)
		return
	}
	var data []byte
	if r.Method == http.MethodPut {
		if r.ContentLength > wire.MaxScreenPacket {
			respondError(w, errTooLarge)
			return
		}
		select {
		case s.uploads <- struct{}{}:
			defer func() { <-s.uploads }()
		default:
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var err error
		data, err = io.ReadAll(http.MaxBytesReader(w, r.Body, wire.MaxScreenPacket))
		if err != nil {
			var large *http.MaxBytesError
			if errors.As(err, &large) {
				respondError(w, errTooLarge)
			} else {
				respondError(w, errInvalid)
			}
			return
		}
		if !wire.ValidScreen(id, data, time.Now()) {
			respondError(w, errInvalid)
			return
		}
	}
	ss := &s.screens
	ss.mu.Lock()
	entry := ss.slots[id]
	now := time.Now()
	switch r.Method {
	case http.MethodGet:
		entry = ss.slot(id)
		if entry == nil {
			ss.mu.Unlock()
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		entry.demand = now.Add(8 * time.Second)
		if now.Before(entry.expires) {
			data = entry.data
		}
		ss.mu.Unlock()
		if data == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if wire.ScreenTime(data) <= after {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data)
	case http.MethodHead:
		// A snapshot-only publisher announces itself even before a reader arrives.
		// This keeps an idle modern viewer from requesting an expensive PNG.
		entry = ss.slot(id)
		if entry == nil {
			ss.mu.Unlock()
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		entry.snapshotUntil = now.Add(12 * time.Second)
		wanted := now.Before(entry.demand)
		ss.mu.Unlock()
		if !wanted {
			w.WriteHeader(http.StatusNoContent)
		} else {
			w.WriteHeader(http.StatusOK)
		}
	case http.MethodPut:
		if entry != nil && now.Before(entry.demand) && (entry.data == nil || wire.ScreenTime(data) > wire.ScreenTime(entry.data)) {
			entry.data = data
			entry.expires = time.UnixMilli(wire.ScreenTime(data)).Add(wire.ScreenLifetime)
			if limit := now.Add(wire.ScreenLifetime); entry.expires.After(limit) {
				entry.expires = limit
			}
		}
		ss.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		if entry != nil {
			entry.data = nil
			entry.expires = time.Time{}
		}
		ss.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		ss.mu.Unlock()
		methodError(w, "GET, HEAD, PUT, DELETE")
	}
}
