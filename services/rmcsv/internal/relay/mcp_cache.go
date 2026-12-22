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

// One worker produces the misses of a request. A second request can
// join any subset. Keep working while at least one caller needs a result.
type pendingBatch struct {
	finished chan struct{}
	cancel   context.CancelFunc
	readers  int // outstanding references, one per requested key
	err      error
}
type pendingValue struct {
	batch *pendingBatch
	value cacheValue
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
	for k, job := range c.active {
		if k.vault == vault {
			job.batch.cancel()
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

// A cached whole document may satisfy a smaller selection without starting
// another worker. Do not create an in-flight entry on a lookup miss.
func (c *shareCache) lookup(k cacheKey) (cacheValue, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lookupLocked(k, time.Now())
}

func (c *shareCache) lookupLocked(k cacheKey, now time.Time) (cacheValue, bool) {
	if e := c.items[k]; e != nil {
		item := e.Value.(*cacheEntry)
		if now.Before(item.expires) {
			c.queue.MoveToFront(e)
			return item.value, true
		}
		c.remove(e)
	}
	return cacheValue{}, false
}

// Atomically claim just the misses. Concurrent overlapping page selections
// can render their distinct pages together without duplicating shared ones.
func (c *shareCache) many(ctx context.Context, keys []cacheKey, build func(context.Context, []int) ([]cacheValue, error)) ([]cacheValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.active == nil {
		c.active = make(map[cacheKey]*pendingValue)
	}
	out := make([]cacheValue, len(keys))
	var jobs []*pendingValue
	var missing []int
	var work context.Context
	var batch *pendingBatch
	now := time.Now()
	for i, k := range keys {
		if value, ok := c.lookupLocked(k, now); ok {
			out[i] = value
			continue
		}
		if jobs == nil {
			jobs = make([]*pendingValue, len(keys))
		}
		if job := c.active[k]; job == nil || job.batch.readers == 0 {
			if batch == nil {
				batch = &pendingBatch{finished: make(chan struct{})}
				work, batch.cancel = context.WithCancel(context.WithoutCancel(ctx))
			}
			c.active[k] = &pendingValue{batch: batch}
			missing = append(missing, i)
		}
		jobs[i] = c.active[k]
		jobs[i].batch.readers++
	}
	c.mu.Unlock()
	if jobs == nil {
		return out, nil
	}
	// Each caller, including the first, can leave at its own deadline.
	// A build uses only immutable inputs and its shared work context.
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, job := range jobs {
			if job != nil {
				job.batch.readers--
				if job.batch.readers == 0 {
					job.batch.cancel()
				}
			}
		}
	}()
	if batch != nil {
		go func() {
			var values []cacheValue
			err := work.Err()
			if err == nil {
				values, err = build(work, missing)
			}
			c.finish(batch, keys, jobs, missing, values, err)
		}()
	}
	for i, job := range jobs {
		if job == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-job.batch.finished:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if job.batch.err != nil {
				return nil, job.batch.err
			}
			out[i] = job.value
		}
	}
	return out, nil
}

func (c *shareCache) finish(batch *pendingBatch, keys []cacheKey, jobs []*pendingValue, missing []int, values []cacheValue, err error) {
	batch.cancel()
	if err == nil && len(values) != len(missing) {
		err = errors.New("incomplete shared document result")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for j, i := range missing {
		k, job := keys[i], jobs[i]
		if err == nil {
			job.value = values[j]
		}
		if c.active[k] == job {
			delete(c.active, k)
			if err == nil && batch.readers > 0 {
				c.insert(k, job.value)
			}
		}
	}
	batch.err = err
	close(batch.finished)
}

func cached[T any](ctx context.Context, c *shareCache, k cacheKey, build func(context.Context) (T, int, error)) (T, error) {
	values, err := c.many(ctx, []cacheKey{k}, func(work context.Context, _ []int) ([]cacheValue, error) {
		v, n, err := build(work)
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
