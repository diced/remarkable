package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"rmcsv/clipboard/internal/transport"
)

const pinFile = "peer.sha256"
const pairLifetime = 2 * time.Minute

func loadPin(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, pinFile))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	pin := string(data)
	if !transport.ValidPin(pin) {
		return "", errors.New("invalid desktop certificate pin")
	}
	return pin, nil
}

// The tablet opens one enrollment window for one TLS connection. Both UIs
// must confirm the code for that connection before the desktop is trusted.
type enrollment struct {
	expires             int64
	stopTimer           func()
	pin, code, address  string
	tabletOK, desktopOK bool
	done                chan struct{}
	paired              bool // immutable after done closes
}

func (h *hub) openEnrollmentLocked() {
	if w := h.enrollment; w != nil && w.expires <= time.Now().Unix() {
		h.endEnrollmentLocked(w)
	}
	if h.fingerprint != "" || h.enrollment != nil || h.peers[tablet] == nil {
		return
	}
	w := &enrollment{expires: time.Now().Add(pairLifetime).Unix(), done: make(chan struct{})}
	h.enrollment = w
	w.stopTimer = wallExpiry(w.expires, func() {
		h.Lock()
		defer h.Unlock()
		h.endEnrollmentLocked(w)
	})
	go h.followPairingAddresses(w)
	h.changed()
}

// Wi-Fi may still be coming up when Pair PC opens. Track changes only
// during this window, even when Bonjour advertising has been disabled.
func (h *hub) followPairingAddresses(w *enrollment) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes := systemChanges(ctx, watchNetwork, 10*time.Second)
	for {
		select {
		case <-w.done:
			return
		case <-changes:
		}
		addresses := pairingAddresses()
		h.Lock()
		if h.enrollment != w || w.pin != "" {
			h.Unlock()
			return
		}
		if w.address != addresses {
			w.address = addresses
			h.changed()
		}
		h.Unlock()
	}
}

func (h *hub) endEnrollmentLocked(w *enrollment) {
	if w == nil || w != h.enrollment {
		return
	}
	w.stopTimer()
	h.enrollment = nil
	close(w.done)
	h.changed()
}

func (h *hub) admission(pin string) bool {
	h.Lock()
	defer h.Unlock()
	if h.fingerprint != "" {
		return h.fingerprint == pin
	}
	w := h.enrollment
	return w != nil && w.pin == "" && w.expires > time.Now().Unix()
}

// Remember the physical pairing window at accept time. A connection opened
// for a cancelled window cannot claim the next one.
func (h *hub) connectionWindow() (*enrollment, bool) {
	h.Lock()
	defer h.Unlock()
	w := h.enrollment
	return w, h.fingerprint != "" || (w != nil && w.pin == "" && w.expires > time.Now().Unix())
}

func (h *hub) claimEnrollment(window *enrollment, pin, code string) *enrollment {
	h.Lock()
	defer h.Unlock()
	w := h.enrollment
	if h.fingerprint != "" || w == nil || w != window || w.pin != "" || w.expires <= time.Now().Unix() {
		return nil
	}
	w.pin, w.code = pin, code
	h.changed()
	return w
}

func (h *hub) confirmEnrollmentLocked(w *enrollment) {
	if w == nil || w != h.enrollment {
		return
	}
	if w.expires <= time.Now().Unix() {
		h.endEnrollmentLocked(w)
		return
	}
	if w.tabletOK && w.desktopOK {
		if atomicFile(h.dir, pinFile, []byte(w.pin), false) == nil {
			w.paired = true
			h.refreshPeerLocked(w.pin)
		}
		h.endEnrollmentLocked(w)
	} else {
		h.changed()
	}
}

func (h *hub) forgetPeerLocked() bool {
	if h.fingerprint == "" {
		return true
	}
	// Reset consent first. A failed or interrupted unlink must never allow a
	// later pairing of the same certificate to inherit automatic sharing.
	clean := policy{TTL: defaultTTL}
	settings, err := json.Marshal(clean)
	if err != nil || atomicFile(h.dir, "settings.json", settings, true) != nil {
		return false
	}
	err = os.Remove(filepath.Join(h.dir, pinFile))
	if err != nil && !os.IsNotExist(err) {
		return false
	}
	h.refreshPeerLocked("")
	return true
}

func (h *hub) revokeRemote(pin string) bool {
	h.Lock()
	defer h.Unlock()
	return h.fingerprint != "" && h.fingerprint == pin && h.forgetPeerLocked()
}
