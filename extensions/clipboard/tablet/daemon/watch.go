package main

import (
	"context"
	"os"
	"time"
)

func monotonicExpiry(at int64, fire func()) func() {
	timer := time.AfterFunc(time.Until(time.Unix(at, 0)), fire)
	return func() { timer.Stop() }
}

// Arm the kernel watch before requesting a fresh snapshot. A change between
// closing the previous watch and opening the next is included in that snapshot.
func systemChanges(ctx context.Context, open func() (*os.File, error), fallback time.Duration) <-chan struct{} {
	changes := make(chan struct{}, 1)
	notify := func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	}
	go func() {
		var buf [16 * 1024]byte
		for ctx.Err() == nil {
			f, err := open()
			notify()
			if err == nil {
				onCancel := context.AfterFunc(ctx, func() { f.Close() })
				n, readErr := f.Read(buf[:])
				onCancel()
				f.Close()
				if n > 0 {
					continue
				}
				if readErr != nil {
					notify()
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(fallback):
			}
		}
	}()
	return changes
}
