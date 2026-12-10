package nativescreen

import (
	"context"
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
	timer := time.NewTicker(1500 * time.Millisecond)
	defer timer.Stop()
	for ctx.Err() == nil {
		op, cancel := context.WithTimeout(ctx, 5*time.Second)
		wanted, err := s.publisher.Wanted(op)
		cancel()
		account, device := s.identity()
		if room.account != account || room.device != device {
			return
		}
		if !wanted || err != nil {
			disconnect()
		} else {
			if v != nil && v.ctx.Err() != nil {
				disconnect()
			}
			if v == nil {
				v = newReceiver(ctx)
				s.mu.Lock()
				room.viewer = v
				s.mu.Unlock()
				id := v.id
				go v.connect(func(payload map[string]any) bool {
					return s.notify(room.account, id, payload)
				})
			}
			data, version := v.display.snapshot(sentVersion, time.Since(sent) >= 8*time.Second)
			if len(data) > 0 && ctx.Err() == nil {
				op, cancel := context.WithTimeout(ctx, 8*time.Second)
				published = true // A canceled upload can already have reached the relay.
				err = s.publisher.Publish(op, data)
				cancel()
				if err == nil {
					sentVersion, sent = version, time.Now()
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
