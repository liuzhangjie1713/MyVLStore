package disktable

import (
	"container/list"
	"sync"

	"VLStore/internal/bmb"
)

// PageCache shares a page-data budget across pinned and LRU internal pages of
// disk components. Leaf scans, query-local reuse and cache metadata are separate.
type PageCache struct {
	mu          sync.Mutex
	capacity    int
	pinned      map[uint64]int
	pinnedPages int
	items       map[cacheKey]*list.Element
	lru         list.List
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
	return &PageCache{capacity: pages, pinned: make(map[uint64]int), items: make(map[cacheKey]*list.Element)}
}

// reservePinned makes room before pages are allocated. If a whole level cannot
// be pinned, its pages can still use the remaining LRU budget on demand.
func (c *PageCache) reservePinned(source uint64, pages int) bool {
	if c == nil {
		return true // standalone tables retain their explicitly unbudgeted policy
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if pages > c.capacity-c.pinnedPages {
		return false
	}
	c.pinned[source] += pages
	c.pinnedPages += pages
	c.trim()
	return true
}

func (c *PageCache) trim() {
	for len(c.items) > c.capacity-c.pinnedPages {
		e := c.lru.Back()
		delete(c.items, e.Value.(cacheItem).key)
		c.lru.Remove(e)
	}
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
	if c.capacity == c.pinnedPages {
		return
	}
	if e := c.items[key]; e != nil {
		c.lru.MoveToFront(e)
		return
	}
	c.items[key] = c.lru.PushFront(cacheItem{key, p})
	c.trim()
}
func (c *PageCache) removeSource(id uint64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pinnedPages -= c.pinned[id]
	delete(c.pinned, id)
	for k, e := range c.items {
		if k.source == id {
			delete(c.items, k)
			c.lru.Remove(e)
		}
	}
}

// Bytes returns resident pinned and LRU page data, excluding cache metadata.
func (c *PageCache) Bytes() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return (c.pinnedPages + len(c.items)) * bmb.PageBytes
}
