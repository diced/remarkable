// Package nativescreen receives the local tablet's Quick Settings Screen Share.
// Browsers join xochitl directly over WebRTC using authenticated relay signaling.
package nativescreen

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

type publisher interface {
	Wanted(context.Context) (bool, error)
	Viewers(context.Context) (bool, []string, bool, error)
	Signal(context.Context, string, string, <-chan []byte, func(string)) error
	ICEServers(context.Context) json.RawMessage
	Publish(context.Context, []byte) error
	Clear()
}

type Server struct {
	ctx       context.Context
	cancel    context.CancelFunc
	identity  func() (string, string)
	notify    func(string, string, map[string]any) bool
	publisher publisher
	mux       *http.ServeMux
	mu        sync.Mutex
	room      *room
	workers   sync.WaitGroup
	publishMu sync.Mutex // Finish clearing the previous room before publishing its replacement.
}
type room struct {
	id, account, device string
	created, expires    time.Time
	ctx                 context.Context
	cancel              context.CancelFunc
	timer               *time.Timer
	viewer              *receiver
	live                map[string]*browserPeer
	ice                 json.RawMessage
}

const lifetime = 90 * time.Second

func New(ctx context.Context, identity func() (string, string), notify func(string, string, map[string]any) bool, p publisher) *Server {
	ctx, cancel := context.WithCancel(ctx)
	s := &Server{ctx: ctx, cancel: cancel, identity: identity, notify: notify, publisher: p, mux: http.NewServeMux()}
	for _, route := range []string{
		"POST /screenshare/v1/rooms",
		"POST /screenshare/v1/rooms/join-active",
		"GET /screenshare/v1/rooms/{room}",
		"DELETE /screenshare/v1/rooms/{room}",
		"POST /screenshare/v1/rooms/{room}/keepalive",
		"POST /screenshare/v1/rooms/{room}/messages/{method}",
	} {
		s.mux.HandleFunc(route, s.handle)
	}
	return s
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

func (s *Server) stopLocked() {
	if room := s.room; room != nil {
		room.cancel()
		room.timer.Stop()
		s.room = nil
	}
}
func (s *Server) Close() {
	s.mu.Lock()
	s.cancel()
	s.stopLocked()
	s.mu.Unlock()
	s.workers.Wait()
}
func (s *Server) newRoom(account, device string, ice json.RawMessage) *room {
	s.stopLocked()
	ctx, cancel := context.WithCancel(s.ctx)
	now := time.Now().UTC()
	room := &room{ice: ice, live: make(map[string]*browserPeer), id: uuid.NewString(), account: account, device: device, created: now, expires: now.Add(lifetime), ctx: ctx, cancel: cancel}
	s.room = room
	room.timer = time.AfterFunc(lifetime, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.room != room {
			return
		}
		if delay := time.Until(room.expires); delay > 0 {
			room.timer.Reset(delay)
			return
		}
		s.stopLocked()
	})
	s.workers.Add(1)
	go func() { defer s.workers.Done(); s.stream(room) }()
	return room
}

type signal struct {
	Type        string `json:"type"`
	Description string `json:"description"`
	SDP         string `json:"sdp"`
	Candidate   string `json:"candidate"`
	Mid         string `json:"mid"`
}

func readSignal(w http.ResponseWriter, r *http.Request) (signal, string, bool) {
	var msg struct {
		signal
		Target  string          `json:"targetClientId"`
		Payload json.RawMessage `json:"payload"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	if dec.Decode(&msg) != nil {
		return signal{}, "", false
	}
	data := msg.Payload
	inner := msg.signal
	for i := 0; len(data) > 0 && i < 2; i++ {
		var nested struct {
			signal
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(data, &nested) != nil {
			return signal{}, "", false
		}
		inner, data = nested.signal, nested.Payload
	}
	return inner, msg.Target, true
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	account, device := s.identity()
	if account == "" || device == "" {
		http.Error(w, "unauthorized", 401)
		return
	}
	method := r.PathValue("method")
	var msg signal
	var target string
	if method != "" {
		if method != "broadcast" && method != "direct" {
			http.NotFound(w, r)
			return
		}
		var ok bool
		msg, target, ok = readSignal(w, r)
		if !ok || method == "direct" && target == "" {
			http.Error(w, "invalid signal", 400)
			return
		}
	}
	creating := r.URL.Path == "/screenshare/v1/rooms"
	var ice json.RawMessage
	if creating {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		ice = s.publisher.ICEServers(ctx)
		cancel()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		http.Error(w, "stopping", 503)
		return
	}
	room := s.room
	status := http.StatusOK
	if creating {
		room = s.newRoom(account, device, ice)
		status = http.StatusCreated
	} else {
		if room == nil || time.Now().After(room.expires) || room.account != account || room.device != device || (r.PathValue("room") != "" && r.PathValue("room") != room.id) {
			http.NotFound(w, r)
			return
		}
		switch {
		case r.Method == http.MethodDelete:
			s.stopLocked()
			w.WriteHeader(http.StatusNoContent)
			return
		case method != "":
			var signals chan<- signal
			if v := room.viewer; v != nil && (target == v.id || target == "" && len(room.live) == 0) {
				signals = v.signals
			}
			for _, p := range room.live {
				if target == p.id || target == "" && room.viewer == nil && len(room.live) == 1 {
					signals = p.signals
					break
				}
			}
			if target != "" && signals == nil {
				http.NotFound(w, r)
				return
			}
			if signals != nil && (msg.Type == "offer" || msg.Type == "candidate") {
				select {
				case signals <- msg:
				default:
					http.Error(w, "receiver busy", 429)
					return
				}
			}
			room.expires = time.Now().Add(lifetime)
			return
		case r.PathValue("room") != "" && r.Method == http.MethodPost:
			room.expires = time.Now().Add(lifetime)
			return
		}
	}
	type client struct {
		ID    string `json:"clientId"`
		User  string `json:"userId"`
		Owner bool   `json:"isOwner"`
	}
	clients := []client{{room.device, room.account, true}}
	if room.viewer != nil {
		clients = append(clients, client{room.viewer.id, room.account, false})
	}
	for _, p := range room.live {
		clients = append(clients, client{p.id, room.account, false})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"roomId": room.id, "createdAt": room.created, "iceServers": room.ice, "clients": clients})
}
