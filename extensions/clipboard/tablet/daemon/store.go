package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
	"unicode/utf8"
)

const maxBytes = 8 << 20
const maxFrame = (maxBytes+2)/3*4 + 2048
const maxPixels = 8_000_000
const defaultTTL = 120

var uuidPattern = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

type policy struct {
	TransparentSelection bool   `json:"transparentSelection,omitempty"`
	Peer                 string `json:"peer,omitempty"`
	Auto                 bool   `json:"auto"`
	Paused               bool   `json:"paused"`
	TTL                  int    `json:"ttl"`
}

type packet struct {
	TransparentSelection *bool  `json:"transparentSelection,omitempty"`
	Op                   string `json:"op"`
	Code                 string `json:"code,omitempty"`
	ID                   string `json:"id,omitempty"`
	Kind                 string `json:"kind,omitempty"`
	Data                 []byte `json:"data,omitempty"`
	Hash                 string `json:"hash,omitempty"`
	Expires              int64  `json:"expires,omitempty"`
	Manual               bool   `json:"manual,omitempty"`
	Auto                 *bool  `json:"auto,omitempty"`
	Paused               *bool  `json:"paused,omitempty"`
	TTL                  *int   `json:"ttl,omitempty"`
}

func digest(kind string, data []byte) string {
	h := sha256.New()
	h.Write([]byte(kind))
	h.Write([]byte{0})
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func validItem(p packet, now int64) bool {
	if !uuidPattern.MatchString(p.ID) || len(p.Data) == 0 || len(p.Data) > maxBytes ||
		p.Expires <= now || p.Expires > now+3660 || p.Hash != digest(p.Kind, p.Data) {
		return false
	}
	switch p.Kind {
	case "text", "url":
		if !utf8.Valid(p.Data) || bytes.IndexByte(p.Data, 0) >= 0 {
			return false
		}
		if p.Kind == "url" {
			u, err := url.Parse(string(p.Data))
			return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
		}
		return true
	case "png":
		cfg, err := png.DecodeConfig(bytes.NewReader(p.Data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxPixels {
			return false
		}
		_, err = png.Decode(bytes.NewReader(p.Data))
		return err == nil
	}
	return false
}

type side int

const (
	mac side = iota
	tablet
)

type subscriber struct {
	wake   chan struct{}
	stop   func()
	writer *frameWriter
	// The hub lock guards both in-flight frames.
	writing  string
	reading  uint64
	draining bool
}

func newSubscriber(stop func()) *subscriber {
	return &subscriber{wake: make(chan struct{}, 1), stop: stop}
}

func (s *subscriber) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

type delivery struct {
	packet
	confirmed bool
}

type hub struct {
	sync.Mutex
	dir         string
	policy      policy
	fingerprint string
	enrollment  *enrollment
	peers       [2]*subscriber
	latest      *delivery
	origin      side
	// A slower image must not overwrite a newer copy from the other side.
	// A peer or consent change also invalidates every outstanding frame.
	started, lastCopy, resetAt uint64
	// IDs alone survive replacement of the payload. A replay cannot displace a newer copy.
	seen       map[string]int64
	expiry     func()
	nextExpiry int64
}

func newHub(dir, key string) (*hub, error) {
	h := &hub{dir: dir, policy: policy{TTL: defaultTTL, Peer: key}, fingerprint: key, seen: make(map[string]int64)}
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err == nil {
		saved := policy{TTL: defaultTTL}
		if json.Unmarshal(b, &saved) != nil || saved.TTL < 15 || saved.TTL > 3600 {
			return nil, errors.New("invalid settings")
		}
		if saved.Peer == key {
			h.policy = saved
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return h, nil
}

func (h *hub) changed() {
	for _, s := range h.peers {
		if s == nil {
			continue
		}
		// A partial line ends this stream. Keep the read side just long
		// enough to finish a newer frame already arriving from this peer.
		if !s.draining && (s.writing == "" || h.latest != nil && h.latest.ID == s.writing) {
			s.notify()
			continue
		}
		if s.reading <= max(h.resetAt, h.lastCopy) || !s.draining && (s.writer == nil || !s.writer.interrupt()) {
			s.stop()
		}
		s.draining = true
	}
}

func (h *hub) beginRead(s *subscriber) uint64 {
	h.Lock()
	defer h.Unlock()
	if s.draining {
		return 0
	}
	h.started++
	s.reading = h.started
	return h.started
}

func (h *hub) finishRead(s *subscriber) bool {
	h.Lock()
	defer h.Unlock()
	s.reading = 0
	return !s.draining
}

func (h *hub) acceptsItemLocked(p packet, started uint64, now int64) bool {
	return started > h.resetAt && p.Expires > now && h.fingerprint != "" &&
		!h.policy.Paused && (h.policy.Auto || p.Manual) && h.seen[p.ID] <= now
}

func (h *hub) receiveFrame(who side, s *subscriber, p packet, started uint64) bool {
	if p.Op == "item" {
		// Discard expired, unapproved or replayed items before decoding pixels.
		// Validation runs without the lock. Check admission again at commit.
		now := time.Now().Unix()
		h.Lock()
		current := h.peers[who] == s
		accept := h.acceptsItemLocked(p, started, now)
		h.Unlock()
		if !current {
			return false
		}
		if !accept {
			return true
		}
		if !validItem(p, now) {
			return false
		}
	}
	h.Lock()
	defer h.Unlock()
	if h.peers[who] != s {
		return false
	}
	now := time.Now().Unix()
	if h.nextExpiry != 0 && now >= h.nextExpiry {
		h.expireLocked(now)
	}
	switch p.Op {
	case "openPairing", "cancelPairing", "approvePairing", "forgetPeer":
		if who != tablet {
			return false
		}
		switch p.Op {
		case "openPairing":
			h.openEnrollmentLocked()
		case "cancelPairing":
			h.endEnrollmentLocked(h.enrollment)
		case "approvePairing":
			if w := h.enrollment; w != nil && w.pin != "" && w.code == p.Code {
				w.tabletOK = true
				h.confirmEnrollmentLocked(w)
			}
		case "forgetPeer":
			return h.forgetPeerLocked()
		}
	case "item":
		if !h.acceptsItemLocked(p, started, now) {
			return true
		}
		if len(h.seen) >= 8192 {
			return false
		}
		// Remember every valid, complete copy through its sender's deadline.
		// Retrying a displaced ID must not count as a new copy.
		h.seen[p.ID] = p.Expires
		displaced := started <= h.lastCopy
		h.lastCopy = max(h.lastCopy, started)
		if displaced || (h.latest != nil && h.latest.Hash == p.Hash && !p.Manual) {
			h.scheduleExpiry(p.Expires)
			return true
		}
		p.Expires = min(p.Expires, now+int64(h.policy.TTL))
		h.scheduleExpiry(p.Expires)
		h.latest = &delivery{packet: p}
		h.origin = who
		h.changed()
	case "settings":
		next := h.policy
		if p.TTL != nil {
			if *p.TTL < 15 || *p.TTL > 3600 {
				return false
			}
			next.TTL = *p.TTL
		}
		if p.Auto != nil {
			next.Auto = *p.Auto
		}
		if p.Paused != nil {
			next.Paused = *p.Paused
		}
		if p.TransparentSelection != nil {
			if who != tablet {
				return false
			}
			next.TransparentSelection = *p.TransparentSelection
		}
		if next == h.policy {
			return true
		}
		b, _ := json.Marshal(next)
		if atomicFile(h.dir, "settings.json", b, true) != nil {
			return false
		}
		if next.Auto != h.policy.Auto || next.Paused != h.policy.Paused || next.TTL != h.policy.TTL {
			h.latest = nil
			h.resetAt = h.started
		}
		h.policy = next
		h.changed()
	case "ack":
		if who == mac && h.latest != nil && h.origin == tablet && p.ID == h.latest.ID && !h.latest.confirmed {
			// The desktop consumed the delimiter. Its receipt can reach us
			// before the writer returns, even when a new copy follows it.
			if s.writing == p.ID {
				s.writing = ""
			}
			// Writers may still hold the original snapshot. Keep immutable
			// metadata for expiry and confirmation, and retire the payload.
			receipt := *h.latest
			receipt.Data = nil
			receipt.confirmed = true
			h.latest = &receipt
			h.changed()
		}
	case "clear":
		if h.latest != nil && h.latest.ID == p.ID {
			h.latest = nil
			h.changed()
		}
	default:
		return false
	}
	return true
}

func (h *hub) refreshPeer(key string) {
	h.Lock()
	defer h.Unlock()
	h.refreshPeerLocked(key)
}

func (h *hub) refreshPeerLocked(key string) {
	if key == h.fingerprint {
		return
	}
	h.fingerprint = key
	h.policy = policy{TTL: defaultTTL, Peer: key}
	h.latest = nil
	h.resetAt = h.started
	clear(h.seen)
	if h.expiry != nil {
		h.expiry()
		h.expiry = nil
	}
	h.nextExpiry = 0
	if p := h.peers[mac]; p != nil {
		p.stop()
		h.peers[mac] = nil
	}
	h.changed()
}

// All expiry scheduling is protected by the hub lock. One timer serves both the
// current payload and the retained replay IDs, including items with different TTLs.
func (h *hub) scheduleExpiry(at int64) {
	if h.nextExpiry != 0 && h.nextExpiry <= at {
		return
	}
	h.nextExpiry = at
	if h.expiry != nil {
		h.expiry()
	}
	h.expiry = wallExpiry(at, func() {
		h.Lock()
		defer h.Unlock()
		h.expireLocked(time.Now().Unix())
	})
}

func (h *hub) expireLocked(now int64) {
	if h.expiry != nil {
		h.expiry()
		h.expiry = nil
	}
	h.nextExpiry = 0
	var next int64
	if h.latest != nil {
		if h.latest.Expires <= now {
			h.latest = nil
			h.changed()
		} else {
			next = h.latest.Expires
		}
	}
	for id, deadline := range h.seen {
		if deadline <= now {
			delete(h.seen, id)
		} else if next == 0 || deadline < next {
			next = deadline
		}
	}
	if next != 0 {
		h.scheduleExpiry(next)
	}
}

func (h *hub) attach(who side, s *subscriber, key string) bool {
	h.Lock()
	defer h.Unlock()
	if who == mac && (key == "" || h.fingerprint != key) {
		return false
	}
	if old := h.peers[who]; old != nil {
		if who == tablet {
			h.endEnrollmentLocked(h.enrollment)
		}
		old.stop()
	}
	h.peers[who] = s
	h.changed()
	return true
}

func (h *hub) detach(who side, s *subscriber) {
	h.Lock()
	defer h.Unlock()
	if h.peers[who] == s {
		if who == tablet {
			h.endEnrollmentLocked(h.enrollment)
		}
		h.peers[who] = nil
		h.changed()
	}
}

func (h *hub) snapshot(who side) (map[string]any, *delivery) {
	h.Lock()
	defer h.Unlock()
	now := time.Now().Unix()
	if h.nextExpiry != 0 && now >= h.nextExpiry {
		h.expireLocked(now)
	}
	status := map[string]any{"op": "state", "auto": h.policy.Auto, "paused": h.policy.Paused, "ttl": h.policy.TTL,
		"paired": h.fingerprint != "", "mac": h.peers[mac] != nil, "tablet": h.peers[tablet] != nil}
	if who == tablet {
		status["transparentSelection"] = h.policy.TransparentSelection
		status["pairingOpen"] = false
		if w := h.enrollment; w != nil && w.expires > now {
			status["pairingOpen"] = true
			status["pairingAddress"] = w.address
			status["pairingCode"] = w.code
			status["pairingApproved"] = w.tabletOK
		}
	}
	if who == tablet && h.latest != nil && h.latest.confirmed && h.origin == tablet {
		status["ack"] = h.latest.ID
	}
	if h.latest != nil && h.origin != who && h.latest.Expires > now && !h.policy.Paused {
		return status, h.latest
	}
	return status, nil
}

// The state write before an item can block while the item is superseded.
func (h *hub) beginDelivery(who side, s *subscriber, item *delivery) bool {
	h.Lock()
	defer h.Unlock()
	if h.peers[who] != s || h.latest != item || item.Expires <= time.Now().Unix() {
		return false
	}
	s.writing = item.ID
	return true
}

func (h *hub) finishDelivery(s *subscriber) bool {
	h.Lock()
	defer h.Unlock()
	s.writing = ""
	return s.draining
}
