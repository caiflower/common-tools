/*
 * Copyright 2024 caiflower Authors
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package cache

import (
	"math"
	"time"

	"github.com/maypok86/otter/v2"
	"github.com/maypok86/otter/v2/stats"
)

const (
	// NoExpiration indicates that a cache entry never expires.
	NoExpiration time.Duration = -1
	// DefaultExpiration uses the cache's configured default TTL.
	DefaultExpiration time.Duration = 0

	defaultMaxEntries = 100_000
	neverExpireTTL    = time.Duration(math.MaxInt64)
)

// Options configures a Cache instance.
type Options[K comparable, V any] struct {
	MaximumSize int
	DefaultTTL  time.Duration
	RecordStats bool
	OnEvicted   func(key K, value V)
}

// Cache is a concurrency-safe generic in-memory cache backed by otter/v2.
type Cache[K comparable, V any] struct {
	inner      *otter.Cache[K, V]
	defaultTTL time.Duration
}

// LocalCache is the default process-wide cache with bounded capacity and no default expiration.
var LocalCache = New[string, any](&Options[string, any]{
	MaximumSize: defaultMaxEntries,
	DefaultTTL:  NoExpiration,
})

// New creates a new Cache with W-TinyLFU capacity eviction and write-based expiration support.
func New[K comparable, V any](opts *Options[K, V]) *Cache[K, V] {
	maxSize := defaultMaxEntries
	defaultTTL := neverExpireTTL
	var recordStats bool
	var onEvicted func(key K, value V)

	if opts != nil {
		if opts.MaximumSize > 0 {
			maxSize = opts.MaximumSize
		}
		if opts.DefaultTTL > 0 {
			defaultTTL = opts.DefaultTTL
		}
		recordStats = opts.RecordStats
		onEvicted = opts.OnEvicted
	}

	otterOpts := &otter.Options[K, V]{
		MaximumSize:      maxSize,
		ExpiryCalculator: otter.ExpiryWriting[K, V](defaultTTL),
	}
	if recordStats {
		otterOpts.StatsRecorder = stats.NewCounter()
	}
	if onEvicted != nil {
		otterOpts.OnAtomicDeletion = func(e otter.DeletionEvent[K, V]) {
			if e.Cause != otter.CauseReplacement {
				onEvicted(e.Key, e.Value)
			}
		}
	}

	return &Cache[K, V]{
		inner:      otter.Must(otterOpts),
		defaultTTL: defaultTTL,
	}
}

// Get retrieves the value associated with key if present and unexpired.
func (c *Cache[K, V]) Get(key K) (V, bool) {
	return c.inner.GetIfPresent(key)
}

// Set stores key and value with the given TTL (DefaultExpiration or NoExpiration supported).
func (c *Cache[K, V]) Set(key K, value V, ttl time.Duration) {
	c.inner.Set(key, value)
	switch {
	case ttl == DefaultExpiration:
		return
	case ttl == NoExpiration || ttl < 0:
		if c.defaultTTL != neverExpireTTL {
			c.inner.SetExpiresAfter(key, neverExpireTTL)
		}
	case ttl != c.defaultTTL:
		c.inner.SetExpiresAfter(key, ttl)
	}
}

// SetDefault stores key and value using the cache's default TTL.
func (c *Cache[K, V]) SetDefault(key K, value V) {
	c.inner.Set(key, value)
}

// Delete removes key from the cache.
func (c *Cache[K, V]) Delete(key K) {
	c.inner.Invalidate(key)
}

// Flush removes all entries from the cache.
func (c *Cache[K, V]) Flush() {
	c.inner.InvalidateAll()
}

// ItemCount returns the approximate number of entries currently in the cache.
func (c *Cache[K, V]) ItemCount() int {
	return c.inner.EstimatedSize()
}

// Stats returns a snapshot of cache statistics (zero-valued unless RecordStats is enabled).
func (c *Cache[K, V]) Stats() stats.Stats {
	return c.inner.Stats()
}

// Raw returns the underlying otter/v2 cache for advanced operations such as Loader or BulkGet.
func (c *Cache[K, V]) Raw() *otter.Cache[K, V] {
	return c.inner
}
