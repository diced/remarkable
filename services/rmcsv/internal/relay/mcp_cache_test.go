package relay

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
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
	build := func() (int, int, error) {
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
		values, err := c.many(ctx, []cacheKey{k, other}, func(missing []int) ([]cacheValue, error) {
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
	if _, err := cached(ctx, &c, k, func() (int, int, error) { return 0, 0, errors.New("temporary") }); err == nil {
		t.Fatal("failure suppressed")
	}
	if _, err := cached(ctx, &c, k, build); err != nil || calls.Load() != 3 {
		t.Fatal("error cached")
	}
	if _, err := cached(ctx, &c, other, func() (int, int, error) { return 9, shareCacheLimit, nil }); err != nil {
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
	_, err := cached(t.Context(), &c, k, func() (int, int, error) {
		c.forget("v")
		return 1, 1, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := cached(t.Context(), &c, k, func() (int, int, error) { return 2, 1, nil })
	if err != nil || got != 2 {
		t.Fatal("revoked read repopulated cache")
	}
}
