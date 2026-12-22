package relay

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"
)

// Entries are immutable while held by a caller. Only the connection's
// explicitly shared derivative data is cached, never tokens or vault keys.
const (
	shareCacheLimit = 96 << 20
	shareCacheTTL   = 5 * time.Minute
	maxCacheItems   = 2048
)

type cacheKey struct {
	vault, connection, revision, kind string
	page, width                       int
}
type cacheValue struct {
	data  any
	bytes int
}
type cacheEntry struct {
	key     cacheKey
	value   cacheValue
	expires time.Time
}
type pendingValue struct {
	finished chan struct{}
	value    cacheValue
	err      error
}
type shareCache struct {
	mu          sync.Mutex
	used        int
	items       map[cacheKey]*list.Element
	queue       list.List
	active      map[cacheKey]*pendingValue
	sweep       *time.Timer
	workers     chan struct{}
	searchSlots chan struct{}
}

// Never hold the cache mutex during a render, disk access or OAuth check.
func (c *shareCache) remove(e *list.Element) {
	item := e.Value.(*cacheEntry)
	c.used -= item.value.bytes
	delete(c.items, item.key)
	c.queue.Remove(e)
}
func (c *shareCache) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for _, e := range c.items {
		if !now.Before(e.Value.(*cacheEntry).expires) {
			c.remove(e)
		}
	}
	c.sweep = nil
	if len(c.items) > 0 {
		c.sweep = time.AfterFunc(time.Minute, c.expire)
	}
}
func (c *shareCache) forget(vault string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.items {
		if k.vault == vault {
			c.remove(e)
		}
	}
	// Existing callers recheck the grant before returning their result.
	// Detach in-flight work so a revoked share cannot repopulate the cache.
	for k := range c.active {
		if k.vault == vault {
			delete(c.active, k)
		}
	}
}
func (c *shareCache) insert(k cacheKey, v cacheValue) {
	if v.bytes <= 0 || v.bytes > shareCacheLimit {
		return
	}
	if c.items == nil {
		c.items = make(map[cacheKey]*list.Element)
	}
	for c.used+v.bytes > shareCacheLimit || len(c.items) >= maxCacheItems {
		c.remove(c.queue.Back())
	}
	c.used += v.bytes
	c.items[k] = c.queue.PushFront(&cacheEntry{k, v, time.Now().Add(shareCacheTTL)})
	if c.sweep == nil {
		c.sweep = time.AfterFunc(time.Minute, c.expire)
	}
}

// Atomically claim just the misses. Concurrent overlapping page selections
// can render their distinct pages together without duplicating shared ones.
func (c *shareCache) many(ctx context.Context, keys []cacheKey, build func([]int) ([]cacheValue, error)) ([]cacheValue, error) {
	c.mu.Lock()
	if c.active == nil {
		c.active = make(map[cacheKey]*pendingValue)
	}
	out := make([]cacheValue, len(keys))
	jobs := make([]*pendingValue, len(keys))
	var missing []int
	now := time.Now()
	for i, k := range keys {
		if e := c.items[k]; e != nil {
			item := e.Value.(*cacheEntry)
			if now.Before(item.expires) {
				c.queue.MoveToFront(e)
				out[i] = item.value
				continue
			}
			c.remove(e)
		}
		if c.active[k] == nil {
			c.active[k] = &pendingValue{finished: make(chan struct{})}
			missing = append(missing, i)
		}
		jobs[i] = c.active[k]
	}
	c.mu.Unlock()
	if len(missing) > 0 {
		values, err := build(missing)
		if err == nil && len(values) != len(missing) {
			err = errors.New("incomplete shared document result")
		}
		c.mu.Lock()
		for j, i := range missing {
			k, job := keys[i], jobs[i]
			job.err = err
			if err == nil {
				job.value = values[j]
			}
			if c.active[k] == job {
				delete(c.active, k)
				if err == nil {
					c.insert(k, job.value)
				}
			}
			close(job.finished)
		}
		c.mu.Unlock()
	}
	for i, job := range jobs {
		if job == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-job.finished:
			if job.err != nil {
				return nil, job.err
			}
			out[i] = job.value
		}
	}
	return out, nil
}

func cached[T any](ctx context.Context, c *shareCache, k cacheKey, build func() (T, int, error)) (T, error) {
	values, err := c.many(ctx, []cacheKey{k}, func([]int) ([]cacheValue, error) {
		v, n, err := build()
		return []cacheValue{{v, n}}, err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return values[0].data.(T), nil
}

func (c *shareCache) acquire(ctx context.Context) (func(), error) {
	c.mu.Lock()
	if c.workers == nil {
		c.workers = make(chan struct{}, 3)
	}
	pool := c.workers
	c.mu.Unlock()
	select {
	case pool <- struct{}{}:
		return func() { <-pool }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
