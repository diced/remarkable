package main

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"rmcsv/internal/library"
	"rmcsv/internal/vault"
)

// Native commits, proposals, consent changes and reconnects take priority
// over a burst of handwriting updates. Both wake the same background job.
func (b *nativeBackend) requestMCPRefresh() {
	select {
	case b.shareWake <- struct{}{}:
	default:
	}
}

func (b *nativeBackend) requestMCPInkRefresh() {
	select {
	case b.inkWake <- struct{}{}:
	default:
	}
}

const (
	inkQuietPeriod = 750 * time.Millisecond
	inkMaxWait     = 4 * time.Second
)

// Each OCR upload changes the generation required for publication. Let a
// short sync batch settle before preparing its snapshot, but keep making
// progress during long indexing runs. No timer is active while idle.
func (b *nativeBackend) waitMCPWake(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-b.shareWake:
		return true
	case <-b.inkWake:
	}
	deadline := time.Now().Add(inkMaxWait)
	timer := time.NewTimer(inkQuietPeriod)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-b.shareWake:
			return true
		case <-timer.C:
			return true
		case <-b.inkWake:
			left := time.Until(deadline)
			if left <= 0 {
				return true
			}
			timer.Reset(min(inkQuietPeriod, left))
		}
	}
}

// A fresh sync can interrupt our own backoff, but cannot shorten Retry-After.
// A relay hold can outlast the last attempt of the previous sync.
func (b *nativeBackend) waitMCPRetry(ctx context.Context, delay time.Duration, retryAt time.Time) bool {
	if delay > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-b.shareWake:
		case <-time.After(max(delay, time.Until(retryAt))):
		}
	}
	if hold := time.Until(retryAt); hold > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(hold):
		}
	}
	return ctx.Err() == nil
}

func (b *nativeBackend) watchMCP(ctx context.Context) {
	var retryAt time.Time
	for b.waitMCPWake(ctx) {
		var delay time.Duration
		for attempt := 0; ; attempt++ {
			if !b.waitMCPRetry(ctx, delay, retryAt) {
				return
			}
			// The upcoming read covers every change queued before it,
			// including ink received during an existing retry delay.
			select {
			case <-b.inkWake:
			default:
			}
			select {
			case <-b.shareWake:
			default:
			}
			task, cancel := context.WithTimeout(ctx, 30*time.Minute)
			err := b.refreshMCP(task)
			cancel()
			retryAt = library.RelayRetryAt(err)
			if err == nil || ctx.Err() != nil {
				break
			}
			if !library.RelayUnavailable(err) || attempt >= 4 {
				fmt.Println("ChatGPT refresh deferred until the next sync.")
				break
			}
			delay = 5 * time.Second << attempt
		}
	}
}

func (b *nativeBackend) refreshMCP(ctx context.Context) error {
	// Checkpoints are atomically replaced. Never hold the native writer lock
	// during a transfer, and leave the published copy alone on a mismatched pin.
	var o vault.Owner
	if err := vault.Load(b.state, &o); err != nil {
		return err
	}
	var st nativeState
	if err := vault.Load(filepath.Join(b.dir, "root.json"), &st); err != nil {
		return err
	}
	if o.Checkpoint == nil || st.Pin != o.Checkpoint.ID() || st.Epoch != o.Epoch {
		return errBaseline
	}
	return library.RefreshMCP(ctx, &o, tabletPreview(ctx, b.source))
}
