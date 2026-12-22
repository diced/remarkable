package relay

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"rmcsv/internal/wire"

	"github.com/gorilla/websocket"
)

// A browser chooses a fresh challenge for each connection. The tablet binds
// each encrypted signaling or display record to that challenge and its sequence.
type viewerKey struct{ vault, viewer string }
type liveViewer struct {
	packets   chan []byte
	done      chan struct{}
	publisher *websocket.Conn
	answer    sync.Mutex
}
type liveViewers struct {
	mu          sync.Mutex
	peers       map[viewerKey]*liveViewer
	activeUntil map[string]time.Time
}

func (l *liveViewers) ids(vault string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var ids []string
	for k := range l.peers {
		if k.vault == vault {
			ids = append(ids, k.viewer)
		}
	}
	return ids
}
func (l *liveViewers) add(key viewerKey) (*liveViewer, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.peers) >= 32 || l.peers[key] != nil {
		return nil, false
	}
	n := 0
	for k := range l.peers {
		if k.vault == key.vault {
			n++
		}
	}
	if n >= 4 {
		return nil, false
	}
	v := &liveViewer{packets: make(chan []byte, 16), done: make(chan struct{})}
	if l.peers == nil {
		l.peers = make(map[viewerKey]*liveViewer)
	}
	l.peers[key] = v
	return v, true
}
func (l *liveViewers) remove(key viewerKey, v *liveViewer) {
	l.mu.Lock()
	if l.peers[key] != v {
		l.mu.Unlock()
		return
	}
	delete(l.peers, key)
	close(v.done)
	conn := v.publisher
	l.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
}
func (l *liveViewers) active(vault string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Now().Before(l.activeUntil[vault])
}

func (l *liveViewers) announce(vault string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.activeUntil == nil {
		l.activeUntil = make(map[string]time.Time)
	}
	if len(l.activeUntil) >= 32 && !now.Before(l.activeUntil[vault]) {
		for id, expires := range l.activeUntil {
			if !now.Before(expires) {
				delete(l.activeUntil, id)
			}
		}
		if len(l.activeUntil) >= 32 {
			return false
		}
	}
	l.activeUntil[vault] = now.Add(12 * time.Second)
	return true
}

func (s *Store) screenReceivers(w http.ResponseWriter, r *http.Request, id, token string) {
	if err := s.authorized(id, token, true); err != nil {
		respondError(w, err)
		return
	}
	if !s.live.announce(id) {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		Viewers []string `json:"viewers"`
	}{s.live.ids(id)})
}

func (s *Store) watchScreen(w http.ResponseWriter, r *http.Request, key viewerKey, token string) {
	if err := s.authorized(key.vault, token, false); err != nil {
		respondError(w, err)
		return
	}
	if !s.live.active(key.vault) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	v, ok := s.live.add(key)
	if !ok {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	defer s.live.remove(key, v)
	w.Header().Set("Content-Type", "application/vnd.rmcsv.screen-signaling")
	w.Header().Set("X-Accel-Buffering", "no")
	control := http.NewResponseController(w)
	if err := control.Flush(); err != nil {
		return
	}
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	streaming := false
	for {
		var packet []byte
		select {
		case <-r.Context().Done():
			return
		case <-v.done:
			return
		case packet = <-v.packets:
			streaming = true
		case <-tick.C:
			// Once the publisher is sending signed packets, its socket owns the stream's
			// lifetime. A delayed roster poll should only affect viewer discovery.
			if (!streaming && !s.live.active(key.vault)) || s.authorized(key.vault, token, false) != nil {
				return
			}
		}
		_ = control.SetWriteDeadline(time.Now().Add(8 * time.Second))
		var length [4]byte
		binary.BigEndian.PutUint32(length[:], uint32(len(packet)))
		if _, err := w.Write(length[:]); err != nil {
			return
		}
		if len(packet) > 0 {
			if _, err := w.Write(packet); err != nil {
				return
			}
		}
		if err := control.Flush(); err != nil {
			return
		}
	}
}

func (s *Store) publishScreen(w http.ResponseWriter, r *http.Request, key viewerKey, token string) {
	if err := s.authorized(key.vault, token, true); err != nil {
		respondError(w, err)
		return
	}
	if !websocket.IsWebSocketUpgrade(r) {
		http.Error(w, "WebSocket required", http.StatusBadRequest)
		return
	}
	s.live.mu.Lock()
	v := s.live.peers[key]
	s.live.mu.Unlock()
	if v == nil {
		http.NotFound(w, r)
		return
	}
	up := websocket.Upgrader{HandshakeTimeout: 5 * time.Second}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	s.live.mu.Lock()
	if s.live.peers[key] != v || v.publisher != nil {
		s.live.mu.Unlock()
		return
	}
	v.publisher = conn
	s.live.mu.Unlock()
	defer s.live.remove(key, v)
	conn.SetReadLimit(wire.MaxSignalPacket)
	// Reuse the read buffer only on this connection. The WebSocket message
	// limit bounds its growth even for fragmented screen frames.
	var scratch bytes.Buffer
	recheck := time.Now().Add(8 * time.Second)
	for {
		conn.SetReadDeadline(time.Now().Add(24 * time.Second))
		kind, reader, err := conn.NextReader()
		if err != nil || kind != websocket.BinaryMessage {
			return
		}
		scratch.Reset()
		if _, err := scratch.ReadFrom(reader); err != nil || !wire.ValidScreen(key.vault, scratch.Bytes(), time.Now()) {
			return
		}
		if time.Now().After(recheck) {
			if s.authorized(key.vault, token, true) != nil {
				return
			}
			recheck = time.Now().Add(8 * time.Second)
		}
		// The next read must not overwrite a packet still queued for a viewer.
		packet := bytes.Clone(scratch.Bytes())
		// Most packets fit immediately. Start a timer only for a slow viewer.
		select {
		case v.packets <- packet:
			continue
		default:
		}
		select {
		case v.packets <- packet:
		case <-v.done:
			return
		case <-time.After(3 * time.Second):
			return
		}
	}
}

func (s *Store) answerScreen(w http.ResponseWriter, r *http.Request, key viewerKey, token string) {
	if err := s.authorized(key.vault, token, false); err != nil {
		respondError(w, err)
		return
	}
	s.live.mu.Lock()
	v := s.live.peers[key]
	var publisher *websocket.Conn
	if v != nil {
		publisher = v.publisher
	}
	s.live.mu.Unlock()
	if publisher == nil {
		http.NotFound(w, r)
		return
	}
	packet, err := io.ReadAll(http.MaxBytesReader(w, r.Body, wire.MaxSignalPacket))
	if err != nil || len(packet) < 60 {
		http.Error(w, "invalid encrypted answer", 400)
		return
	}
	v.answer.Lock()
	defer v.answer.Unlock()
	publisher.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if publisher.WriteMessage(websocket.BinaryMessage, packet) != nil {
		http.Error(w, "publisher unavailable", 503)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ICE configuration is optional. Only paired endpoints receive the deployment's
// STUN/TURN settings. TURN forwards DTLS-encrypted WebRTC traffic.
func (s *Store) SetScreenICE(raw string) error {
	if strings.TrimSpace(raw) == "" {
		s.ice = json.RawMessage("[]")
		return nil
	}
	var servers []struct {
		URLs                 json.RawMessage
		Username, Credential string
	}
	if len(raw) > 8192 || json.Unmarshal([]byte(raw), &servers) != nil || servers == nil || len(servers) > 16 {
		return errors.New("invalid ICE_SERVERS configuration")
	}
	for _, server := range servers {
		var urls []string
		var one string
		if json.Unmarshal(server.URLs, &one) == nil {
			urls = []string{one}
		} else if json.Unmarshal(server.URLs, &urls) != nil {
			return errors.New("invalid ICE server URLs")
		}
		if len(urls) == 0 {
			return errors.New("missing ICE server URL")
		}
		for _, value := range urls {
			u, err := url.Parse(value)
			if err != nil || u.Opaque == "" || !(u.Scheme == "stun" || u.Scheme == "stuns" || u.Scheme == "turn" || u.Scheme == "turns") {
				return errors.New("invalid STUN or TURN URL")
			}
		}
	}
	s.ice = json.RawMessage(raw)
	return nil
}
func (s *Store) screenICE(w http.ResponseWriter, id, token string) {
	if err := s.authorized(id, token, true); err != nil {
		respondError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if len(s.ice) == 0 {
		io.WriteString(w, "[]")
		return
	}
	w.Write(s.ice)
}
