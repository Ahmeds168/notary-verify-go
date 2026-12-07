// Package cache is a small, concurrency-safe key/value cache with per-entry
// expiry and a size cap.
//
// Notarized records never change on-chain, so they can be cached for a long
// time; "not found" answers can change (someone may notarize the file a minute
// later), so callers store those with a short TTL.
package cache

import (
	"sync"
	"time"
)

type entry[V any] struct {
	val     V
	expires time.Time
}

// Cache maps K to V. The zero value is not usable; call New.
type Cache[K comparable, V any] struct {
	mu      sync.RWMutex
	items   map[K]entry[V]
	maxSize int
	now     func() time.Time
}

// New returns a cache holding at most maxSize entries.
func New[K comparable, V any](maxSize int) *Cache[K, V] {
	return &Cache[K, V]{items: make(map[K]entry[V]), maxSize: maxSize, now: time.Now}
}

// Get returns the value and true if the key is present and not expired.
func (c *Cache[K, V]) Get(k K) (V, bool) {
	c.mu.RLock()
	e, ok := c.items[k]
	c.mu.RUnlock()
	if !ok || c.now().After(e.expires) {
		var zero V
		return zero, false
	}
	return e.val, true
}

// Set stores a value for ttl. When the cache is full it first drops expired
// entries, then (if still full) an arbitrary one, so memory stays bounded.
func (c *Cache[K, V]) Set(k K, v V, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.items[k]; !exists && len(c.items) >= c.maxSize {
		now := c.now()
		for key, e := range c.items {
			if now.After(e.expires) {
				delete(c.items, key)
			}
		}
		if len(c.items) >= c.maxSize {
			for key := range c.items {
				delete(c.items, key)
				break
			}
		}
	}
	c.items[k] = entry[V]{val: v, expires: c.now().Add(ttl)}
}

// Len reports the number of stored entries (including expired ones not yet dropped).
func (c *Cache[K, V]) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.items)
}
