//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"rmcsv/internal/library"
	"rmcsv/internal/nativesync"
	"rmcsv/internal/relay"
	"rmcsv/internal/vault"
)

type queueFixture struct {
	backend *nativeBackend
	owner   *vault.Owner
	calls   atomic.Int64
	notify  func()
	notices int
	starts  chan struct{}
}

func newQueueFixture(t testing.TB) *queueFixture {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	f := &queueFixture{starts: make(chan struct{}, 1)}
	token := strings.Repeat("a", 64)
	store, err := relay.Open(t.TempDir(), token)
	check(err)
	t.Cleanup(func() { store.Close() })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/chatgpt") {
			select {
			case f.starts <- struct{}{}:
			default:
			}
		}
		store.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	ctx := t.Context()
	f.owner, err = vault.NewOwner(server.URL)
	check(err)
	check(library.Register(ctx, f.owner, token))
	state, source := filepath.Join(t.TempDir(), "owner"), t.TempDir()
	check(os.Chmod(filepath.Dir(state), 0700))
	check(vault.Create(state, f.owner))
	book := filepath.Join(source, "10000000-0000-4000-8000-000000000001")
	check(os.WriteFile(book+".metadata", []byte(`{"visibleName":"Test book","type":"DocumentType"}`), 0600))
	check(os.WriteFile(book+".content", []byte(`{"pageCount":1,"fileType":"notebook"}`), 0600))
	check(library.Publish(ctx, f.owner, state, source))
	f.backend, err = openNativeBackend(state, source)
	check(err)
	f.backend.shareWake = make(chan struct{}, 1)
	f.backend.inkWake = make(chan struct{}, 1)
	_, err = f.backend.Head(ctx)
	check(err)
	f.calls.Store(0)
	service := nativesync.New(f.backend, nil, "test")
	f.notify = func() {
		f.notices++
		service.Notify()
	}
	return f
}

// Measure dispatch after an OCR wake, excluding the long poll and the
// independent MCP background transfer. Each iteration drains one worker wake.
func BenchmarkNativeQueueWake(b *testing.B) {
	for _, mode := range []string{"Legacy", "InkOnly"} {
		b.Run(mode, func(b *testing.B) {
			f := newQueueFixture(b)
			ctx := b.Context()
			prev, next := f.inkWake()
			wake := f.backend.inkWake
			if mode == "Legacy" {
				wake = f.backend.shareWake
				prev, next = library.NativeQueue{Cursor: prev.Cursor}, library.NativeQueue{Cursor: next.Cursor}
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := f.backend.dispatchNativeWake(ctx, prev, next, f.notify); err != nil {
					b.Fatal(err)
				}
				select {
				case <-wake:
				default:
					b.Fatal("missing share refresh")
				}
			}
			b.ReportMetric(float64(f.calls.Load())/float64(b.N), "requests/op")
			b.ReportMetric(float64(f.notices)/float64(b.N), "notifications/op")
		})
	}
}

func (f *queueFixture) inkWake() (library.NativeQueue, library.NativeQueue) {
	prev := library.NativeQueue{Cursor: strings.Repeat("1", 64), Selection: strings.Repeat("a", 64), Head: f.owner.Checkpoint.ID()}
	next := prev
	next.Cursor = strings.Repeat("2", 64)
	return prev, next
}

func TestNativeQueueWake(t *testing.T) {
	f := newQueueFixture(t)
	for _, mode := range []string{"InkOnly", "Reconnect", "Legacy", "Selection", "Proposal", "ChangedHead"} {
		t.Run(mode, func(t *testing.T) {
			prev, next := f.inkWake()
			switch mode {
			case "Reconnect":
				prev = library.NativeQueue{}
			case "Legacy":
				prev = library.NativeQueue{Cursor: prev.Cursor}
			case "Selection":
				next.Selection = strings.Repeat("b", 64)
			case "Proposal":
				next = library.NativeQueue{Cursor: next.Cursor}
			case "ChangedHead":
				prev.Head = strings.Repeat("b", 64)
			}
			f.calls.Store(0)
			f.notices = 0
			if err := f.backend.dispatchNativeWake(t.Context(), prev, next, f.notify); err != nil {
				t.Fatal(err)
			}
			if mode == "InkOnly" {
				if f.calls.Load() != 0 || f.notices != 0 || len(f.backend.shareWake) != 0 || len(f.backend.inkWake) != 1 {
					t.Fatal("expected only a deferred ink refresh")
				}
				<-f.backend.inkWake
			} else {
				if f.calls.Load() != 2 || f.notices != 1 || len(f.backend.shareWake) != 1 || len(f.backend.inkWake) != 0 {
					t.Fatal("skipped checkpoint, proposals or immediate refresh")
				}
				<-f.backend.shareWake
			}
		})
	}
}

func TestNativeQueueHold(t *testing.T) {
	for _, mode := range []string{"Journal", "Pending", "Tree", "AdvancedRelay"} {
		t.Run(mode, func(t *testing.T) {
			f := newQueueFixture(t)
			prev, next := f.inkWake()
			b := f.backend
			var path string
			switch mode {
			case "Journal":
				path = filepath.Join(b.dir, "commit.json")
			case "Pending":
				path = b.state + ".pending"
			case "Tree":
				path = filepath.Join(b.source, ".tree")
			case "AdvancedRelay":
				// A valid but unexpected signed revision, even if the
				// previous poll has already observed the same remote ID.
				if err := os.WriteFile(filepath.Join(b.source, "extra"), []byte("changed"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := library.Publish(t.Context(), f.owner, filepath.Join(t.TempDir(), "other"), b.source); err != nil {
					t.Fatal(err)
				}
				prev.Head, next.Head = f.owner.Checkpoint.ID(), f.owner.Checkpoint.ID()
			}
			if path != "" {
				if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.dispatchNativeWake(t.Context(), prev, next, f.notify); err == nil {
				t.Fatal("expected a native hold")
			}
			if f.notices != 0 || len(b.shareWake) != 0 || len(b.inkWake) != 0 {
				t.Fatal("issued wake while held")
			}
		})
	}
}

func TestMCPInkWakeTiming(t *testing.T) {
	for _, mode := range []string{"Quiet", "Continuous", "Immediate", "Cancel"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := nativeBackend{shareWake: make(chan struct{}, 1), inkWake: make(chan struct{}, 1)}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan time.Time, 1)
				go func() {
					defer close(done)
					if b.waitMCPWake(ctx) {
						done <- time.Now()
					}
				}()
				time.Sleep(time.Hour) // No periodic timer while idle.
				start := time.Now()
				b.requestMCPInkRefresh()
				time.Sleep(inkQuietPeriod / 2)
				var want time.Time
				switch mode {
				case "Quiet":
					b.requestMCPInkRefresh()
					want = time.Now().Add(inkQuietPeriod)
				case "Continuous":
					for time.Since(start) < inkMaxWait {
						b.requestMCPInkRefresh()
						time.Sleep(inkQuietPeriod / 2)
					}
					want = start.Add(inkMaxWait)
				case "Immediate":
					b.requestMCPRefresh()
					want = time.Now()
				case "Cancel":
					cancel()
				}
				if got := <-done; !got.Equal(want) {
					t.Fatalf("refresh started at %v, want %v", got, want)
				}
			})
		})
	}
}

func TestMCPRetryTiming(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		delay, hold, wake, want int // seconds, negative want means cancellation
	}{
		{"Backoff", 5, 0, 0, 5},
		{"SyncInterruptsBackoff", 5, 0, 1, 1},
		{"InkWaits", 5, 45, 0, 45},
		{"SyncDuringHold", 5, 45, 1, 45},
		{"SyncAfterHold", 40, 5, 9, 9},
		{"NextSyncAfterLastAttempt", 0, 45, 0, 45},
		{"CancelDuringHold", 5, 45, 1, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := nativeBackend{shareWake: make(chan struct{}, 1), inkWake: make(chan struct{}, 1)}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				go func() {
					b.requestMCPInkRefresh()
					if tc.wake > 0 {
						time.Sleep(time.Duration(tc.wake) * time.Second)
						b.requestMCPRefresh()
					}
					if tc.want < 0 {
						time.Sleep(time.Second)
						cancel()
					}
				}()
				ok := b.waitMCPRetry(ctx, time.Duration(tc.delay)*time.Second, start.Add(time.Duration(tc.hold)*time.Second))
				if tc.want < 0 {
					if ok || time.Since(start) != 2*time.Second {
						t.Fatal("did not cancel during relay hold")
					}
				} else if !ok || time.Since(start) != time.Duration(tc.want)*time.Second {
					t.Fatalf("retry allowed=%v after %v, want %ds", ok, time.Since(start), tc.want)
				}
			})
		})
	}
}

func TestMCPInkBurstBackground(t *testing.T) {
	f := newQueueFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.backend.watchMCP(ctx)
	}()
	defer func() { cancel(); <-done }()
	prev, next := f.inkWake()
	for range 12 {
		if err := f.backend.dispatchNativeWake(ctx, prev, next, f.notify); err != nil {
			t.Fatal(err)
		}
		prev, next = next, prev
		time.Sleep(20 * time.Millisecond)
	}
	// A GET of the permission record is the first request of a real
	// refresh. This disposable relay has no grant, so it is also the last.
	select {
	case <-f.starts:
	case <-time.After(5 * time.Second):
		t.Fatal("no background refresh after handwriting burst")
	}
	if f.calls.Load() != 1 || f.notices != 0 || len(f.backend.inkWake) != 0 || len(f.backend.shareWake) != 0 {
		t.Fatalf("12 ink wakes produced %d requests and %d native notifications", f.calls.Load(), f.notices)
	}
}

func TestNativeQueueInitialTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recheck := make(chan struct{}, 1)
		recheck <- struct{}{}
		start := time.Now()
		_, err := pollQueue(t.Context(), "", recheck, func(ctx context.Context, cursor string) (library.NativeQueue, error) {
			if cursor != strings.Repeat("0", 64) || len(recheck) != 0 {
				t.Fatal("initial check did not coalesce pending reconnect")
			}
			recheck <- struct{}{}
			<-ctx.Done()
			return library.NativeQueue{}, ctx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 24*time.Second || len(recheck) != 1 {
			t.Fatalf("initial check: %v after %v, pending reconnects %d", err, time.Since(start), len(recheck))
		}
	})
}

func TestNativeQueuePoll(t *testing.T) {
	cursor, selection, head := strings.Repeat("1", 64), strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, mode := range []string{"Extended", "Bare", "Malformed", "Interrupted", "Busy"} {
		t.Run(mode, func(t *testing.T) {
			recheck := make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Rmcsv-Watch-Details") != "1" {
					t.Error("missing watch opt-in")
				}
				switch mode {
				case "Extended":
					io.WriteString(w, cursor+":"+selection+":"+head)
				case "Bare":
					io.WriteString(w, cursor)
				case "Malformed":
					io.WriteString(w, cursor+":"+selection)
				case "Interrupted":
					recheck <- struct{}{}
					<-r.Context().Done()
				case "Busy":
					w.Header().Set("Retry-After", "45")
					w.WriteHeader(http.StatusTooManyRequests)
				}
			}))
			defer srv.Close()
			owner, err := vault.NewOwner(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			next, err := pollNativeQueue(ctx, owner, strings.Repeat("0", 64), recheck)
			if mode == "Busy" {
				// Deliver the same completed response as the poll is cancelled.
				_, interrupted := pollQueue(ctx, cursor, recheck, func(ctx context.Context, _ string) (library.NativeQueue, error) {
					recheck <- struct{}{}
					<-ctx.Done()
					return next, err
				})
				if library.RelayRetryAt(err).IsZero() || library.RelayRetryAt(interrupted) != library.RelayRetryAt(err) {
					t.Fatal("reconnect dropped a concurrent relay backoff")
				}
				return
			}
			if mode == "Malformed" {
				if err == nil {
					t.Fatal("accepted partial watch hint")
				}
				return
			}
			want := library.NativeQueue{Cursor: cursor}
			if mode == "Extended" {
				want.Selection, want.Head = selection, head
			} else if mode == "Interrupted" {
				want = library.NativeQueue{}
			}
			if err != nil || next != want {
				t.Fatalf("unexpected poll result: %+v, %v", next, err)
			}
		})
	}
}
