package nativescreen

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
)

type browserPeer struct {
	id      string
	signals chan signal
	cancel  context.CancelFunc
	done    chan struct{}
}

// A browser joins the stock room as a native receiver. Only SDP and ICE
// candidates pass through the proxy; xochitl owns the WebRTC data channel.
func (s *Server) updateLive(room *room, ids []string) {
	for viewer, p := range room.live {
		if !slices.Contains(ids, viewer) {
			s.mu.Lock()
			delete(room.live, viewer)
			s.mu.Unlock()
			p.cancel()
			<-p.done
		}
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
	outgoing := make(chan []byte, 8)
	ready, _ := json.Marshal(map[string]any{"type": "ready", "peer": p.id, "iceServers": room.ice})
	outgoing <- ready
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer cancel()
		_ = s.publisher.Signal(ctx, viewer, p.id, outgoing, func(sdp string) {
			if ctx.Err() == nil {
				sendAnswer(func(payload map[string]any) bool { return s.notify(room.account, p.id, payload) }, sdp)
			}
		})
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
