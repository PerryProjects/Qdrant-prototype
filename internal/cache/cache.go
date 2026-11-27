// Package cache provides a small generic LRU cache with per-entry expiry and request coalescing
// (identical concurrent loads run once).
package cache

import (
	"container/list"
	"context"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type entry[V any] struct {
	key     string
	value   V
	expires time.Time
}

// Cache is safe for concurrent use.
type Cache[V any] struct {
	mu    sync.Mutex
	items map[string]*list.Element // value: *entry[V]
	order *list.List               // front = most recently used
	size  int
	ttl   time.Duration
	now   func() time.Time
	group singleflight.Group
}

// Option configures a Cache.
type Option func(*options)

type options struct{ now func() time.Time }

// WithClock replaces the time source (for tests).
func WithClock(now func() time.Time) Option { return func(o *options) { o.now = now } }

// New creates a cache holding at most size entries, each valid for ttl.
func New[V any](size int, ttl time.Duration, opts ...Option) *Cache[V] {
	o := options{now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	return &Cache[V]{
		items: make(map[string]*list.Element, size),
		order: list.New(),
		size:  max(size, 1),
		ttl:   ttl,
		now:   o.now,
	}
}

// Get returns a live entry.
func (c *Cache[V]) Get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		e := el.Value.(*entry[V])
		if c.now().Before(e.expires) {
			c.order.MoveToFront(el)
			return e.value, true
		}
		c.remove(el)
	}
	var zero V
	return zero, false
}

// Set stores a value, evicting the least recently used entry when full.
func (c *Cache[V]) Set(key string, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	exp := c.now().Add(c.ttl)
	if el, ok := c.items[key]; ok {
		e := el.Value.(*entry[V])
		e.value, e.expires = v, exp
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(&entry[V]{key: key, value: v, expires: exp})
	for c.order.Len() > c.size {
		c.remove(c.order.Back())
	}
}

func (c *Cache[V]) remove(el *list.Element) {
	c.order.Remove(el)
	delete(c.items, el.Value.(*entry[V]).key)
}

// Len returns the number of stored entries (including expired ones not yet evicted).
func (c *Cache[V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// GetOrLoad returns the cached value or calls load. Concurrent calls for the same key share one
// load. Errors are not cached. The load runs with the context of the first caller detached from
// its cancellation, so one impatient client cannot fail the others waiting on the same key.
func (c *Cache[V]) GetOrLoad(ctx context.Context, key string, load func(ctx context.Context) (V, error)) (V, error) {
	if v, ok := c.Get(key); ok {
		return v, nil
	}
	res, err, _ := c.group.Do(key, func() (any, error) {
		if v, ok := c.Get(key); ok { // filled while we waited for the flight
			return v, nil
		}
		v, err := load(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		c.Set(key, v)
		return v, nil
	})
	if err != nil {
		var zero V
		return zero, err
	}
	return res.(V), nil
}
