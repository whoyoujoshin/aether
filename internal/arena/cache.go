package arena

import (
	"sync"
	"time"
)

// Cache is a TTL map. A hit younger than ttl is returned as-is; a miss
// or a stale entry calls fetch. Settled, content-addressed values use a
// long ttl (or forever via ttl <= 0 after the first store).
type Cache struct {
	mu    sync.Mutex
	items map[string]cacheItem
	now   func() time.Time
}

type cacheItem struct {
	at    time.Time
	value any
	err   error
}

func NewCache() *Cache {
	return &Cache{items: map[string]cacheItem{}, now: time.Now}
}

// Get returns the cached value when it is younger than ttl. ttl <= 0
// means keep forever once stored.
func (c *Cache) Get(key string, ttl time.Duration) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	it, ok := c.items[key]
	if !ok {
		return nil, false
	}
	if ttl > 0 && c.now().Sub(it.at) >= ttl {
		return nil, false
	}
	if it.err != nil {
		return nil, false
	}
	return it.value, true
}

func (c *Cache) Put(key string, value any) {
	c.mu.Lock()
	c.items[key] = cacheItem{at: c.now(), value: value}
	c.mu.Unlock()
}

func (c *Cache) PutErr(key string, err error) {
	c.mu.Lock()
	c.items[key] = cacheItem{at: c.now(), err: err}
	c.mu.Unlock()
}

// GetOrFetch returns a cached value or stores fetch's result.
func GetOrFetch[T any](c *Cache, key string, ttl time.Duration, fetch func() (T, error)) (T, error) {
	var zero T
	if v, ok := c.Get(key, ttl); ok {
		if t, ok := v.(T); ok {
			return t, nil
		}
	}
	v, err := fetch()
	if err != nil {
		return zero, err
	}
	c.Put(key, v)
	return v, nil
}

func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}
