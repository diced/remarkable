package nativescreen

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"rmcsv/internal/wire"

	"github.com/google/uuid"
)

type browserPeer struct {
	id      string
	signals chan signal
	cancel  context.CancelFunc
	done    chan struct{}
}

// Each viewer has a stock room peer and a separately authenticated relay session.
func (s *Server) updateLive(room *room, ids []string) {
	for viewer, p := range room.live {
		if slices.Contains(ids, viewer) {
			// A failed publisher handshake leaves the viewer waiting on the
			// same challenge. Retry on this poll instead of waiting for a new ID.
			select {
			case <-p.done:
			default:
				continue
			}
		}
		s.mu.Lock()
		delete(room.live, viewer)
		s.mu.Unlock()
		p.cancel()
		<-p.done
	}
	for _, viewer := range ids {
		if room.live[viewer] != nil || room.ctx.Err() != nil {
			continue
		}
		ctx, cancel := context.WithCancel(room.ctx)
		p := &browserPeer{id: uuid.NewString(), signals: make(chan signal, 64), cancel: cancel, done: make(chan struct{})}
		s.mu.Lock()
		room.live[viewer] = p
		s.mu.Unlock()
		go func() { defer close(p.done); defer cancel(); s.signalBrowser(ctx, room, viewer, p) }()
	}
}

func (s *Server) signalBrowser(ctx context.Context, room *room, viewer string, p *browserPeer) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	directID := p.id
	relay := make(chan struct{})
	outgoing := make(chan []byte, 8)
	ready, _ := json.Marshal(map[string]any{"type": "ready", "peer": directID, "iceServers": room.ice, "nativeRelay": true})
	outgoing <- ready
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer cancel()
		_ = s.publisher.Signal(ctx, viewer, directID, outgoing, func(sdp string) {
			if ctx.Err() == nil {
				sendAnswer(func(payload map[string]any) bool { return s.notify(room.account, directID, payload) }, sdp)
			}
		}, func() { close(relay) })
	}()
	defer func() { cancel(); <-ended }()
	request := func() { s.notify(room.account, p.id, map[string]any{"type": "request-offer", "clientId": p.id}) }
	request()
	retry := time.NewTicker(4 * time.Second)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-relay:
			s.relayNative(ctx, room, p, outgoing)
			return
		case <-retry.C:
			request()
		case msg := <-p.signals:
			if msg.Type == "offer" {
				retry.Stop()
			}
			data, err := json.Marshal(msg)
			if err != nil {
				return
			}
			select {
			case outgoing <- data:
			case <-ctx.Done():
				return
			}
		}
	}
}

// Use a fresh native receiver so the browser starts with a complete display.
// xochitl supplies the compressed rectangles and cursor events. The proxy only
// splits large messages to fit the existing signed, encrypted record format.
func (s *Server) relayNative(ctx context.Context, room *room, p *browserPeer, outgoing chan<- []byte) {
	v := newReceiver(ctx)
	s.mu.Lock()
	p.id, p.signals = v.id, v.signals
	s.mu.Unlock()
	v.connect(func(payload map[string]any) bool { return s.notify(room.account, v.id, payload) }, func(msg []byte) error {
		for len(msg) > 0 {
			n := min(len(msg), wire.MaxSignalData-40-1)
			record := make([]byte, n+1) // zero tag distinguishes display bytes from signaling JSON
			copy(record[1:], msg[:n])
			select {
			case outgoing <- record:
			case <-v.ctx.Done():
				return v.ctx.Err()
			}
			msg = msg[n:]
		}
		return nil
	})
}
