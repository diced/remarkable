package main

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"rmcsv/internal/library"
	"rmcsv/internal/vault"
)

// Native commits and the existing proposal watch (also woken by consent)
// coalesce into a single background job. No extra long poll or wake timer.
func (b *nativeBackend) requestMCPRefresh() {
	select {
	case b.shareWake <- struct{}{}:
	default:
	}
}

func (b *nativeBackend) watchMCP(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.shareWake:
		}
		for attempt := 0; ; attempt++ {
			task, cancel := context.WithTimeout(ctx, 30*time.Minute)
			err := b.refreshMCP(task)
			cancel()
			if err == nil || ctx.Err() != nil {
				break
			}
			if !library.RelayUnavailable(err) || attempt >= 4 {
				fmt.Println("ChatGPT refresh deferred until the next sync.")
				break
			}
			delay := max(5*time.Second<<attempt, time.Until(library.RelayRetryAt(err)))
			select {
			case <-ctx.Done():
				return
			case <-b.shareWake:
			case <-time.After(delay):
			}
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
