package nativescreen

import (
	"context"
	"time"
)

func (s *Server) stream(room *room) {
	defer s.updateLive(room, nil)
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()
	for room.ctx.Err() == nil {
		op, cancel := context.WithTimeout(room.ctx, 5*time.Second)
		ids, err := s.publisher.Viewers(op)
		cancel()
		account, device := s.identity()
		if room.account != account || room.device != device {
			return
		}
		if err == nil {
			s.updateLive(room, ids)
		}
		select {
		case <-room.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
