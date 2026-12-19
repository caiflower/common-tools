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
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocalCache_PerKeyTTL(t *testing.T) {
	LocalCache.Flush()
	defer LocalCache.Flush()

	LocalCache.Set("short", "v1", 80*time.Millisecond)
	LocalCache.Set("persist", "v2", NoExpiration)

	v, ok := LocalCache.Get("short")
	require.True(t, ok)
	assert.Equal(t, "v1", v)

	require.Eventually(t, func() bool {
		_, exists := LocalCache.Get("short")
		return !exists
	}, time.Second, 20*time.Millisecond)

	v, ok = LocalCache.Get("persist")
	require.True(t, ok)
	assert.Equal(t, "v2", v)
}

func TestCache_DefaultTTLAndOverride(t *testing.T) {
	c := New(&Options[string, int]{
		MaximumSize: 100,
		DefaultTTL:  80 * time.Millisecond,
		RecordStats: true,
	})

	c.SetDefault("default-exp", 1)
	c.Set("no-exp", 2, NoExpiration)

	v, ok := c.Get("default-exp")
	require.True(t, ok)
	assert.Equal(t, 1, v)

	require.Eventually(t, func() bool {
		_, exists := c.Get("default-exp")
		return !exists
	}, time.Second, 20*time.Millisecond)

	v, ok = c.Get("no-exp")
	require.True(t, ok)
	assert.Equal(t, 2, v)
	assert.GreaterOrEqual(t, c.Stats().Hits, uint64(2))
}

func TestCache_DeleteFlushAndOnEvicted(t *testing.T) {
	var evictedMu sync.Mutex
	evicted := make(map[string]string)

	c := New(&Options[string, string]{
		MaximumSize: 100,
		OnEvicted: func(k, v string) {
			evictedMu.Lock()
			evicted[k] = v
			evictedMu.Unlock()
		},
	})

	c.SetDefault("k1", "v1")
	// Overwriting an existing key must not invoke OnEvicted.
	c.SetDefault("k1", "v1-updated")
	evictedMu.Lock()
	assert.Empty(t, evicted)
	evictedMu.Unlock()

	c.Delete("k1")
	_, ok := c.Get("k1")
	assert.False(t, ok)

	evictedMu.Lock()
	assert.Equal(t, "v1-updated", evicted["k1"])
	evictedMu.Unlock()

	c.SetDefault("k2", "v2")
	c.Flush()
	_, ok = c.Get("k2")
	assert.False(t, ok)
	assert.Equal(t, 0, c.ItemCount())
}

func TestCache_BoundedCapacityAndConcurrency(t *testing.T) {
	const maxSize = 200
	c := New(&Options[string, int]{
		MaximumSize: maxSize,
		DefaultTTL:  time.Minute,
	})

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 200 {
				k := fmt.Sprintf("g%d_k%d", id, i)
				c.SetDefault(k, i)
				_, _ = c.Get(k)
			}
		}(g)
	}
	wg.Wait()

	c.Raw().CleanUp()
	assert.LessOrEqual(t, c.ItemCount(), maxSize)
}

func BenchmarkCache_ReadHeavy_Parallel(b *testing.B) {
	const keyCount = 10000
	keys := make([]string, keyCount)
	c := New(&Options[string, string]{
		MaximumSize: 50000,
		DefaultTTL:  5 * time.Minute,
	})
	for i := range keyCount {
		keys[i] = fmt.Sprintf("key_%06d", i)
		c.SetDefault(keys[i], "value")
	}

	var counter atomic.Uint64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		idx := counter.Add(1)
		for pb.Next() {
			_, _ = c.Get(keys[idx%keyCount])
			idx++
		}
	})
}

func BenchmarkCache_Mixed90R10W_Parallel(b *testing.B) {
	const keyCount = 10000
	keys := make([]string, keyCount)
	c := New(&Options[string, string]{
		MaximumSize: 50000,
		DefaultTTL:  5 * time.Minute,
	})
	for i := range keyCount {
		keys[i] = fmt.Sprintf("key_%06d", i)
		c.SetDefault(keys[i], "value")
	}

	var counter atomic.Uint64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		idx := counter.Add(1)
		for pb.Next() {
			pos := idx % keyCount
			idx++
			if pos%10 == 0 {
				c.SetDefault(keys[pos], "value")
			} else {
				_, _ = c.Get(keys[pos])
			}
		}
	})
}
