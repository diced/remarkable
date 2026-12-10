package nativesync

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"

	"github.com/google/uuid"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

func messageID() string {
	var id [12]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// Notify wakes the stock notification socket after a web change becomes a
// committed native root. Each event prompts a fresh root read. Tablet-origin
// commits are already known to the device and do not echo to its socket.
func (s *Service) Notify() {
	s.mu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
}

// Rechecks coalesce reconnects and interrupted transfers onto the relay watcher.
func (s *Service) Rechecks() <-chan struct{} { return s.recheck }

func (s *Service) requestRecheck() {
	select {
	case s.recheck <- struct{}{}:
	default:
	}
}

func (s *Service) nextChange() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// Each native socket has a separate queue so a reconnect cannot consume a
// signaling message intended for another socket. Sync notifications stay coalesced.
func (s *Service) SendScreenMessage(account, from string, payload map[string]any) bool {
	payload["sourceDeviceID"] = from
	data, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	id, stamp := uuid.NewString(), time.Now().UTC().Format(time.RFC3339Nano)
	event, err := json.Marshal(map[string]any{"message": map[string]any{
		"messageId": id, "messageid": id, "message_id": id,
		"publishTime": stamp, "publish_time": stamp, "data": data,
		"attributes": map[string]string{"event": "ScreenshareMessage", "auth0UserID": account, "sourceDeviceID": from},
	}})
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delivered := false
	for ch, user := range s.screenSockets {
		if user == account {
			select {
			case ch <- event:
				delivered = true
			default:
			}
		}
	}
	return delivered
}

func (s *Service) notifications(w http.ResponseWriter, r *http.Request) {
	up := websocket.Upgrader{HandshakeTimeout: 5 * time.Second}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	const interval = time.Minute
	conn.SetReadLimit(64 << 10)
	conn.SetReadDeadline(time.Now().Add(2 * interval))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(2 * interval)) })

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	ping := time.NewTicker(interval)
	defer ping.Stop()
	account, _ := r.Context().Value(socketAccountKey{}).(string)
	if account == "" {
		account = s.account
	}
	screen := make(chan []byte, 8)
	s.mu.Lock()
	if s.screenSockets == nil {
		s.screenSockets = make(map[chan []byte]string)
	}
	s.screenSockets[screen] = account
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.screenSockets, screen); s.mu.Unlock() }()
	changed := s.nextChange()
	// Subscribe before asking for a check so a fast relay reply cannot be missed.
	s.requestRecheck()
	for {
		select {
		case <-changed:
			if !s.authorize(r) {
				return
			}
			changed = s.nextChange()
			conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := conn.WriteJSON(map[string]any{"message": map[string]any{
				"messageid": messageID(),
				"attributes": map[string]string{
					"auth0UserID": account, "sourceDeviceID": "rmcsv-web", "sourceDeviceDesc": "rmcsv",
					"event": "SyncComplete",
				},
			}}); err != nil {
				return
			}
		case msg := <-screen:
			if !s.authorize(r) {
				return
			}
			conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if conn.WriteMessage(websocket.TextMessage, msg) != nil {
				return
			}
		case <-ping.C:
			if !s.authorize(r) || conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
				return
			}
		case <-done:
			return
		case <-r.Context().Done():
			return
		}
	}
}
