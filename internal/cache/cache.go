// Package cache provides bounded, concurrent LRU storage. Callers own value
// isolation, key identity, configuration defaults, and persistence policies.
package cache

import (
	"container/list"
	"sync"
	"time"
)

// Config controls storage without applying domain-specific defaults.
type Config[T any] struct {
	// MaxEntries disables storage when non-positive.
	MaxEntries int
	// MaxBytes limits the sum of Weight values when positive.
	MaxBytes int64
	// TTL is fixed from the last Set; reads do not extend it.
	TTL time.Duration
	// Weight estimates retained bytes. Nil means no weight accounting.
	// It must return a non-negative value and must not call back into the cache.
	Weight func(T) int64
	// PruneOnSet scans expired entries after capacity eviction on each Set.
	// Leave false for constant-time writes apart from capacity eviction.
	PruneOnSet bool
}

// Entry is a shallow snapshot of a cached value and its absolute expiry.
type Entry[T any] struct {
	Key       string
	Value     T
	ExpiresAt time.Time
}

type weightedEntry[T any] struct {
	Entry[T]
	weight int64
}

// Stats describes storage including expired entries not yet pruned.
type Stats struct {
	Hits      int64
	Misses    int64
	Entries   int
	UsedBytes int64
	// Revision changes with stored content, including expiration and eviction.
	// Reads that only change LRU order or counters do not change it.
	Revision uint64
}

// Snapshot contains live entries in most-recently-used order and the revision
// captured under the same lock. Values are not cloned.
type Snapshot[T any] struct {
	Entries  []Entry[T]
	Revision uint64
}

// Cache stores values without cloning them. Values must remain immutable while
// shared; callers must copy mutable values before storage and before exposure.
// The zero value is disabled. Use New to configure a cache.
type Cache[T any] struct {
	mu     sync.Mutex
	config Config[T]
	byKey  map[string]*list.Element
	lru    list.List
	stats  Stats
}

// New constructs empty storage with independent capacity and expiry policies.
func New[T any](config Config[T]) *Cache[T] {
	return &Cache[T]{config: config, byKey: make(map[string]*list.Element)}
}

// Get retrieves and promotes a live entry. Expiry uses a strict After boundary.
func (c *Cache[T]) Get(key string, now time.Time) (T, bool) {
	var zero T
	if c == nil || c.config.MaxEntries <= 0 {
		return zero, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if element := c.byKey[key]; element != nil {
		entry := element.Value.(*weightedEntry[T])
		if !now.After(entry.ExpiresAt) {
			c.lru.MoveToFront(element)
			c.stats.Hits++
			return entry.Value, true
		}
		c.remove(element)
	}
	c.stats.Misses++
	return zero, false
}

// Set stores or replaces an entry, renewing its TTL and promoting its recency.
// Empty keys and writes to disabled storage are ignored.
func (c *Cache[T]) Set(key string, value T, now time.Time) {
	if c == nil || c.config.MaxEntries <= 0 || key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set(Entry[T]{Key: key, Value: value, ExpiresAt: now.Add(c.config.TTL)})
	if c.config.PruneOnSet {
		c.pruneExpired(now)
	}
}

// set requires mu and performs only capacity eviction, not an expiration scan.
func (c *Cache[T]) set(entry Entry[T]) {
	var weight int64
	if c.config.Weight != nil {
		weight = c.config.Weight(entry.Value)
	}
	if element := c.byKey[entry.Key]; element != nil {
		stored := element.Value.(*weightedEntry[T])
		c.stats.UsedBytes -= stored.weight
		stored.Entry, stored.weight = entry, weight
		c.lru.MoveToFront(element)
	} else {
		c.byKey[entry.Key] = c.lru.PushFront(&weightedEntry[T]{Entry: entry, weight: weight})
	}
	c.stats.UsedBytes += weight
	c.stats.Revision++
	for c.lru.Len() > c.config.MaxEntries || (c.config.MaxBytes > 0 && c.stats.UsedBytes > c.config.MaxBytes) {
		c.remove(c.lru.Back())
	}
}

func (c *Cache[T]) remove(element *list.Element) {
	entry := element.Value.(*weightedEntry[T])
	delete(c.byKey, entry.Key)
	c.stats.UsedBytes -= entry.weight
	c.lru.Remove(element)
	c.stats.Revision++
}

// Delete removes an entry without affecting hit/miss counters.
func (c *Cache[T]) Delete(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if element := c.byKey[key]; element != nil {
		c.remove(element)
	}
}

// Clear releases all entries and weight while retaining hit/miss counters.
// It returns the revision at the clear operation, before any concurrent writes.
func (c *Cache[T]) Clear() uint64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clear()
	return c.stats.Revision
}

func (c *Cache[T]) clear() {
	c.byKey = make(map[string]*list.Element)
	c.lru.Init()
	c.stats.UsedBytes = 0
	c.stats.Revision++
}

// PruneExpired removes all expired entries without affecting hit/miss counters.
func (c *Cache[T]) PruneExpired(now time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneExpired(now)
}

func (c *Cache[T]) pruneExpired(now time.Time) {
	for element := c.lru.Back(); element != nil; {
		previous := element.Prev()
		if now.After(element.Value.(*weightedEntry[T]).ExpiresAt) {
			c.remove(element)
		}
		element = previous
	}
}

// Stats returns a consistent view without expiring or promoting entries.
func (c *Cache[T]) Stats() Stats {
	if c == nil {
		return Stats{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	stats := c.stats
	stats.Entries = len(c.byKey)
	return stats
}

// Snapshot copies live entry metadata in MRU order without changing storage.
func (c *Cache[T]) Snapshot(now time.Time) Snapshot[T] {
	if c == nil {
		return Snapshot[T]{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	snapshot := Snapshot[T]{Revision: c.stats.Revision}
	for element := c.lru.Front(); element != nil; element = element.Next() {
		entry := element.Value.(*weightedEntry[T])
		if !now.After(entry.ExpiresAt) {
			snapshot.Entries = append(snapshot.Entries, entry.Entry)
		}
	}
	return snapshot
}

// Restore replaces storage with a snapshot in MRU order, retaining absolute
// expiries and capacity limits. Expired entries and empty keys are ignored.
// The first occurrence of a duplicate key wins. Hit/miss counters are retained.
func (c *Cache[T]) Restore(entries []Entry[T], now time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clear()
	if c.config.MaxEntries <= 0 {
		return
	}
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if entry.Key != "" && !now.After(entry.ExpiresAt) {
			c.set(entry)
		}
	}
}
