package nativescreen

import (
	"context"
	"log"
	"time"
)

func (s *Server) stream(room *room) {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	ctx := room.ctx
	if ctx.Err() != nil {
		return
	}
	var v *receiver
	var sentVersion uint64
	var sent time.Time
	var published bool
	var nextAttempt time.Time
	backoff := 3 * time.Second
	disconnect := func() {
		if v != nil {
			s.mu.Lock()
			room.viewer = nil
			s.mu.Unlock()
			v.close()
			v = nil
		}
		if published {
			s.publisher.Clear()
			published = false
		}
		sentVersion = 0
	}
	defer disconnect()
	defer s.updateLive(room, nil)
	liveAPI := true
	timer := time.NewTicker(1500 * time.Millisecond)
	defer timer.Stop()
	for ctx.Err() == nil {
		op, cancel := context.WithTimeout(ctx, 5*time.Second)
		var wanted bool
		var ids []string
		var err error
		if liveAPI {
			wanted, ids, liveAPI, err = s.publisher.Viewers(op)
		}
		if !liveAPI {
			wanted, err = s.publisher.Wanted(op)
		}
		cancel()
		account, device := s.identity()
		if room.account != account || room.device != device {
			return
		}
		if err == nil {
			s.updateLive(room, ids)
		}
		if !wanted || err != nil {
			disconnect()
			nextAttempt = time.Time{}
			backoff = 3 * time.Second
		} else {
			if v != nil && v.ctx.Err() != nil {
				disconnect()
				nextAttempt = time.Now().Add(backoff)
				backoff = min(30*time.Second, 2*backoff)
			}
			if v == nil && !time.Now().Before(nextAttempt) {
				v = newReceiver(ctx)
				s.mu.Lock()
				room.viewer = v
				s.mu.Unlock()
				id := v.id
				go v.connect(func(payload map[string]any) bool {
					return s.notify(room.account, id, payload)
				})
			}
			if v != nil {
				data, version := v.display.snapshot(sentVersion, time.Since(sent) >= 8*time.Second)
				if len(data) > 0 && ctx.Err() == nil {
					op, cancel := context.WithTimeout(ctx, 8*time.Second)
					published = true // A canceled upload can already have reached the relay.
					err = s.publisher.Publish(op, data)
					cancel()
					if err == nil {
						if sentVersion == 0 {
							log.Print("Screen Share: first encrypted frame delivered")
						}
						sentVersion, sent = version, time.Now()
						backoff = 3 * time.Second
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}
