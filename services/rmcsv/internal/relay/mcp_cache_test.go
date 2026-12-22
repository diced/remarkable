package relay

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestMCPPageSelection(t *testing.T) {
	for _, tc := range []struct {
		numbers []int
		span    string
		want    []int
	}{
		{nil, "3–4, 1, 8-9", []int{3, 4, 1, 8, 9}},
		{[]int{5, 4, 1}, "", []int{5, 4, 1}},
		{nil, "all", []int{1, 2, 3, 4, 5, 6, 7, 8, 9}},
		{nil, "-1", nil}, {nil, "0", nil}, {nil, "2-1", nil}, {nil, "1-3,3", nil},
		{nil, "1-1000000000", nil}, {nil, "10", nil}, {[]int{3}, "2", nil}, {[]int{1, 1}, "", nil},
	} {
		got, err := selectedNumbers(tc.numbers, tc.span, 9)
		if (err == nil) != (tc.want != nil) || !slices.Equal(got, tc.want) {
			t.Fatalf("%+v -> %v, %v", tc, got, err)
		}
	}
}

func TestMCPSharedCache(t *testing.T) {
	var c shareCache
	ctx := context.Background()
	k := cacheKey{vault: "one", connection: "grant", kind: "jpeg", revision: "r1", page: 1, width: 720}
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	build := func(context.Context) (int, int, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return 7, 100, nil
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if n, err := cached(ctx, &c, k, build); err != nil || n != 7 {
				t.Errorf("joined read %v, %v", n, err)
			}
		})
	}
	<-entered
	other := k
	other.revision = "r2"
	joined := make(chan []cacheValue, 1)
	wg.Go(func() {
		values, err := c.many(ctx, []cacheKey{k, other}, func(ctx context.Context, missing []int) ([]cacheValue, error) {
			if !slices.Equal(missing, []int{1}) {
				t.Errorf("overlapping read rebuilt %v", missing)
			}
			close(release)
			return []cacheValue{{8, 100}}, nil
		})
		if err != nil {
			t.Error(err)
		}
		joined <- values
	})
	wg.Wait()
	values := <-joined
	if calls.Load() != 1 || len(values) != 2 || values[0].data != 7 || values[1].data != 8 {
		t.Fatal("overlap or independent revision failed")
	}
	c.mu.Lock()
	c.items[k].Value.(*cacheEntry).expires = time.Now().Add(-time.Minute)
	c.mu.Unlock()
	if _, err := cached(ctx, &c, k, build); err != nil || calls.Load() != 2 {
		t.Fatal("stale cache hit")
	}
	c.forget(k.vault)
	c.mu.Lock()
	n, used := len(c.items), c.used
	c.mu.Unlock()
	if n != 0 || used != 0 {
		t.Fatal("cache survived revoke")
	}
	if _, err := cached(ctx, &c, k, func(context.Context) (int, int, error) { return 0, 0, errors.New("temporary") }); err == nil {
		t.Fatal("failure suppressed")
	}
	if _, err := cached(ctx, &c, k, build); err != nil || calls.Load() != 3 {
		t.Fatal("error cached")
	}
	if _, err := cached(ctx, &c, other, func(context.Context) (int, int, error) { return 9, shareCacheLimit, nil }); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) != 1 || c.items[k] != nil || c.used != shareCacheLimit {
		t.Fatal("LRU overflow")
	}
}

func TestMCPRevokeDuringRender(t *testing.T) {
	var c shareCache
	k := cacheKey{vault: "v"}
	_, err := cached(t.Context(), &c, k, func(context.Context) (int, int, error) {
		c.forget("v")
		return 1, 1, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := cached(t.Context(), &c, k, func(context.Context) (int, int, error) { return 2, 1, nil })
	if err != nil || got != 2 {
		t.Fatal("revoked read repopulated cache")
	}
}

func TestMCPSharedReadCancellation(t *testing.T) {
	var c shareCache
	k := cacheKey{vault: "synthetic", kind: "jpeg", page: 1}
	other := k
	other.page = 2
	first, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := cached(first, &c, k, func(work context.Context) (int, int, error) {
			close(started)
			<-release
			return 41, 8, work.Err()
		})
		done <- err
	}()
	<-started
	values, err := c.many(t.Context(), []cacheKey{k, other}, func(_ context.Context, missing []int) ([]cacheValue, error) {
		// The second reader now depends on the first render. Cancellation
		// should affect only the caller who left, even for overlapping batches.
		cancel()
		close(release)
		if !slices.Equal(missing, []int{1}) {
			t.Errorf("rendered twice: %v", missing)
		}
		return []cacheValue{{42, 8}}, nil
	})
	if !errors.Is(<-done, context.Canceled) {
		t.Fatal("first caller did not observe cancellation")
	}
	if err != nil || len(values) != 2 || values[0].data != 41 || values[1].data != 42 {
		t.Fatalf("joined read %v, %v", values, err)
	}
	if v, ok := c.lookup(k); !ok || v.data != 41 {
		t.Fatal("missing shared result")
	}
}

func TestMCPStopAbandonedWork(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		var c shareCache
		k := cacheKey{vault: "synthetic", kind: "pdf"}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stopped, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			_, err := cached(ctx, &c, k, func(work context.Context) (int, int, error) {
				if revoke {
					c.forget(k.vault)
				} else {
					cancel()
				}
				<-work.Done()
				close(stopped)
				<-release
				return 0, 0, work.Err()
			})
			done <- err
		}()
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("abandoned worker still running")
		}
		// Joining a worker already stopping would fail the new request.
		got, err := cached(t.Context(), &c, k, func(context.Context) (int, int, error) { return 43, 8, nil })
		close(release)
		if !errors.Is(<-done, context.Canceled) || err != nil || got != 43 {
			t.Fatalf("replacement read %v, %v", got, err)
		}
		if v, ok := c.lookup(k); !ok || v.data != 43 {
			t.Fatal("stopping worker replaced the retry")
		}
	}
}

func TestMCPExportReusesPDF(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store exportStore
		book := &renderedPages{PDF: []byte("one PDF")}
		first := store.issue(exportLink{vault: "one", pdf: book})
		time.Sleep(time.Minute)
		second := store.issue(exportLink{vault: "one", pdf: book})
		// A distinct rendering of the same content has independent storage.
		other := store.issue(exportLink{vault: "two", pdf: &renderedPages{PDF: slices.Clone(book.PDF)}})
		if first == second {
			t.Fatal("repeated export reused a ticket")
		}
		check := func(n int, tickets ...string) {
			t.Helper()
			store.mu.Lock()
			defer store.mu.Unlock()
			if len(store.links) != len(tickets) || len(store.pins) != n || store.used != n*len(book.PDF) {
				t.Fatalf("expected %d tickets pinning %d PDFs, got %d tickets, %d PDFs and %d bytes", len(tickets), n, len(store.links), len(store.pins), store.used)
			}
			for _, ticket := range tickets {
				if _, ok := store.links[tokenHash(ticket)]; !ok {
					t.Fatal("lost a live ticket")
				}
			}
		}
		check(2, first, second, other)
		time.Sleep(linkTTL - time.Minute)
		synctest.Wait()
		check(2, second, other)
		store.forget("one")
		check(1, other)
		time.Sleep(time.Minute)
		synctest.Wait()
		check(0)
	})
}

func TestMCPExportExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store exportStore
		issue := func(vault string) string {
			return tokenHash(store.issue(exportLink{vault: vault, pdf: &renderedPages{PDF: []byte("pdf")}}))
		}
		check := func(n int, ticket string, present bool, timer *time.Timer) {
			t.Helper()
			store.mu.Lock()
			defer store.mu.Unlock()
			_, found := store.links[ticket]
			if len(store.links) != n || store.used != n*3 || found != present || store.expiry != timer {
				t.Fatalf("expected %d tickets, got %d, used %d, found=%t, timer changed=%t", n, len(store.links), store.used, found, store.expiry != timer)
			}
		}
		first := issue("a")
		store.mu.Lock()
		timer := store.expiry
		store.mu.Unlock()
		time.Sleep(time.Minute)
		kept := issue("b")
		for range 127 {
			issue("a")
		}
		check(128, first, false, timer)
		store.forget("a")
		check(1, kept, true, timer)
		// The first timer wakes after its original ticket has been
		// evicted. A newer link still gets its full five minutes.
		time.Sleep(linkTTL - time.Minute)
		synctest.Wait()
		check(1, kept, true, timer)
		time.Sleep(time.Minute)
		synctest.Wait()
		check(0, kept, false, nil)
		issue("a")
		store.forget("a")
		check(0, "", false, nil)
	})
}

func TestMCPSharedReadDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c shareCache
		k := cacheKey{vault: "v", kind: "sourceText"}
		first, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		started := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := cached(first, &c, k, func(work context.Context) (int, int, error) {
				close(started)
				time.Sleep(80 * time.Second)
				return 42, 8, work.Err()
			})
			done <- err
		}()
		<-started
		second := make(chan error, 1)
		go func() {
			n, err := cached(t.Context(), &c, k, func(context.Context) (int, int, error) {
				return 0, 0, errors.New("duplicate work")
			})
			if n != 42 && err == nil {
				err = errors.New("wrong joined result")
			}
			second <- err
		}()
		time.Sleep(46 * time.Second)
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("first result %v", err)
			}
		default:
			t.Error("the joined read blocked the first caller past its deadline")
		}
		if err := <-second; err != nil {
			t.Fatal(err)
		}
	})
}
