package navidrome

import (
	"sync"
	"time"
)

type cacheItem[V any] struct {
	expiresAt time.Time
	val       V
}

// TTLCache is a bounded thread-safe in-memory TTL cache.
type TTLCache[K comparable, V any] struct {
	mu      sync.Mutex
	ttl     time.Duration
	maxSize int
	data    map[K]cacheItem[V]
}

// NewTTLCache creates a bounded TTL cache.
func NewTTLCache[K comparable, V any](ttl time.Duration, maxSize int) *TTLCache[K, V] {
	return &TTLCache[K, V]{
		ttl:     ttl,
		maxSize: maxSize,
		data:    make(map[K]cacheItem[V]),
	}
}

// Get retrieves a non-expired value if present.
func (c *TTLCache[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	it, ok := c.data[key]
	if !ok {
		var zero V
		return zero, false
	}
	if time.Now().After(it.expiresAt) {
		delete(c.data, key)
		var zero V
		return zero, false
	}
	return it.val, true
}

// Set stores a value, evicting expired or oldest entries if at capacity.
func (c *TTLCache[K, V]) Set(key K, val V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if len(c.data) >= c.maxSize {
		for k, it := range c.data {
			if now.After(it.expiresAt) {
				delete(c.data, k)
			}
		}
		if len(c.data) >= c.maxSize {
			for k := range c.data {
				delete(c.data, k)
				break
			}
		}
	}
	c.data[key] = cacheItem[V]{expiresAt: now.Add(c.ttl), val: val}
}

// Clear empties all entries.
func (c *TTLCache[K, V]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.data)
}
