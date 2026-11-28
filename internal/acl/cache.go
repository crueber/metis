package acl

import (
	"container/list"
	"sync"
	"time"
)

const (
	DefaultCacheCapacity = 10000
	DefaultCacheTTL      = 60 * time.Second
)

// CacheKey identifies a cached ACL decision by user, page, and max(workspace.acl_epoch, page.acl_epoch).
type CacheKey struct {
	UserID string
	PageID string
	Epoch  int
}

// EpochKey builds a CacheKey using max(workspaceEpoch, pageEpoch).
func EpochKey(userID, pageID string, workspaceEpoch, pageEpoch int) CacheKey {
	epoch := workspaceEpoch
	if pageEpoch > epoch {
		epoch = pageEpoch
	}
	return CacheKey{
		UserID: userID,
		PageID: pageID,
		Epoch:  epoch,
	}
}

type cacheEntry struct {
	key       CacheKey
	decision  Decision
	expiresAt time.Time
}

// Cache is a thread-safe bounded LRU cache for ACL decisions with TTL and epoch isolation.
type Cache struct {
	mu       sync.Mutex
	capacity int
	ttl      time.Duration
	nowFn    func() time.Time
	items    map[CacheKey]*list.Element
	order    *list.List
}

// NewCache constructs an ACL Cache (defaults to 10,000 entries, 60s TTL, time.Now).
func NewCache(capacity int, ttl time.Duration, nowFn func() time.Time) *Cache {
	if capacity <= 0 {
		capacity = DefaultCacheCapacity
	}
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Cache{
		capacity: capacity,
		ttl:      ttl,
		nowFn:    nowFn,
		items:    make(map[CacheKey]*list.Element),
		order:    list.New(),
	}
}

// Get retrieves a non-expired decision from the cache and promotes it as most recently used.
func (c *Cache) Get(key CacheKey) (Decision, bool) {
	now := c.nowFn()
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.items[key]
	if !ok {
		return Decision{}, false
	}
	entry := elem.Value.(*cacheEntry)
	if !now.Before(entry.expiresAt) {
		c.order.Remove(elem)
		delete(c.items, key)
		return Decision{}, false
	}
	c.order.MoveToFront(elem)
	return entry.decision, true
}

// Set inserts or updates a cached decision with TTL from the current clock, evicting LRU if at capacity.
func (c *Cache) Set(key CacheKey, d Decision) {
	now := c.nowFn()
	c.mu.Lock()
	defer c.mu.Unlock()

	if elem, ok := c.items[key]; ok {
		entry := elem.Value.(*cacheEntry)
		entry.decision = d
		entry.expiresAt = now.Add(c.ttl)
		c.order.MoveToFront(elem)
		return
	}

	if c.order.Len() >= c.capacity {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.items, oldest.Value.(*cacheEntry).key)
	}

	entry := &cacheEntry{
		key:       key,
		decision:  d,
		expiresAt: now.Add(c.ttl),
	}
	elem := c.order.PushFront(entry)
	c.items[key] = elem
}

// Len returns the number of entries currently stored in the cache.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// Clear removes all cached ACL decisions immediately.
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = make(map[CacheKey]*list.Element, c.capacity)
	c.order.Init()
}
