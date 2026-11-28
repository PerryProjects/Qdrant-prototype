package service

import (
	"container/list"
	"sync"
)

// queryCache is a small LRU of prepared queries (the embedding and the translation it came from). Embedding a text
// costs tens of milliseconds of CPU in the sidecar, translating one about 150 ms on the GPU, while the same queries come back all the time (retries, paging, popular searches). A nil cache
// never hits. An entry is a few KiB (one vector), so a thousand entries are a few MiB.
type queryCache struct {
	mu    sync.Mutex
	limit int
	order *list.List // most recently used first
	items map[string]*list.Element
}

type cacheEntry struct {
	query string
	value preparedQuery
}

func newQueryCache(limit int) *queryCache {
	if limit <= 0 {
		return nil
	}
	return &queryCache{limit: limit, order: list.New(), items: make(map[string]*list.Element, limit)}
}

func (c *queryCache) get(query string) (preparedQuery, bool) {
	if c == nil {
		return preparedQuery{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[query]
	if !ok {
		return preparedQuery{}, false
	}
	c.order.MoveToFront(el)
	entry, _ := el.Value.(cacheEntry)
	return entry.value, true
}

func (c *queryCache) put(query string, value preparedQuery) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[query]; ok {
		el.Value = cacheEntry{query, value}
		c.order.MoveToFront(el)
		return
	}
	c.items[query] = c.order.PushFront(cacheEntry{query, value})
	if c.order.Len() > c.limit {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		if entry, ok := oldest.Value.(cacheEntry); ok {
			delete(c.items, entry.query)
		}
	}
}
