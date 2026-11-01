package disktable

import (
	"container/list"
	"sync"

	"VLStore/internal/bmb"
)

// PageCache is an optional shared budget for unpinned internal pages across
// disk components. Leaf scans bypass it; per-query boundary reuse is separate.
type PageCache struct {
	mu       sync.Mutex
	capacity int
	items    map[cacheKey]*list.Element
	lru      list.List
}
type cacheKey struct {
	source uint64
	level  int
	id     uint32
}
type cacheItem struct {
	key  cacheKey
	page *bmb.Page
}

func NewPageCache(pages int) *PageCache {
	if pages < 0 {
		pages = 0
	}
	return &PageCache{capacity: pages, items: make(map[cacheKey]*list.Element)}
}
func (c *PageCache) get(key cacheKey) *bmb.Page {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.items[key]; e != nil {
		c.lru.MoveToFront(e)
		return e.Value.(cacheItem).page
	}
	return nil
}
func (c *PageCache) put(key cacheKey, p *bmb.Page) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.capacity == 0 {
		return
	}
	if e := c.items[key]; e != nil {
		c.lru.MoveToFront(e)
		return
	}
	c.items[key] = c.lru.PushFront(cacheItem{key, p})
	if len(c.items) > c.capacity {
		e := c.lru.Back()
		delete(c.items, e.Value.(cacheItem).key)
		c.lru.Remove(e)
	}
}
func (c *PageCache) removeSource(id uint64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.items {
		if k.source == id {
			delete(c.items, k)
			c.lru.Remove(e)
		}
	}
}
func (c *PageCache) Bytes() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items) * bmb.PageBytes
}
