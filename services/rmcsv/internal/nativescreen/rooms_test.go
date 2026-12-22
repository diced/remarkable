package nativescreen

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

type delayedICE struct {
	block   atomic.Bool
	started chan struct{}
}

func (p *delayedICE) ICEServers(ctx context.Context) json.RawMessage {
	if p.block.Swap(false) {
		close(p.started)
		<-ctx.Done()
	}
	return json.RawMessage("[]")
}

func (*delayedICE) Viewers(context.Context) ([]string, error) { return nil, nil }
func (*delayedICE) Signal(context.Context, string, string, <-chan []byte, func(string), func()) error {
	panic("no viewers")
}

func TestRoomWhileWaitingForICE(t *testing.T) {
	const path = "/screenshare/v1/rooms"
	for _, action := range []string{"cancel", "restart", "restart-then-cancel", "stop", "timeout"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &delayedICE{started: make(chan struct{})}
				s := New(t.Context(), func() (string, string) { return "user", "device" }, nil, p)
				defer s.Close()
				call := func(ctx context.Context, method, url string) int {
					w := httptest.NewRecorder()
					s.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, url, nil))
					return w.Code
				}
				if call(t.Context(), "POST", path) != http.StatusCreated {
					t.Fatal("could not start initial room")
				}
				active := s.room
				p.block.Store(true)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan int, 1)
				go func() { done <- call(ctx, "POST", path) }()
				<-p.started
				switch action {
				case "cancel":
					cancel()
				case "restart", "restart-then-cancel":
					if call(t.Context(), "POST", path) != http.StatusCreated {
						t.Fatal("could not start newer room")
					}
					active = s.room
					if action == "restart-then-cancel" {
						cancel()
					}
				case "stop":
					if call(t.Context(), "DELETE", path+"/"+active.id) != http.StatusNoContent {
						t.Fatal("could not stop room")
					}
					active = nil
				}
				status := <-done
				if action == "timeout" {
					if status != http.StatusCreated || s.room == nil || s.room == active {
						t.Fatal("ICE timeout prevented a requested start")
					}
				} else if status == http.StatusCreated || s.room != active || active != nil && active.ctx.Err() != nil {
					t.Fatal("stale request changed the active room")
				}
			})
		})
	}
}
