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
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNewLRUCache(t *testing.T) {
	c := NewLRUCache[string, string](2)
	var wg sync.WaitGroup
	for _, kv := range [][2]string{
		{"key1", "value1"},
		{"key2", "value2"},
		{"key3", "value3"},
		{"key1", "value1"},
	} {
		wg.Add(1)
		go func(k, v string) {
			defer wg.Done()
			c.Put(k, v)
		}(kv[0], kv[1])
	}
	wg.Wait()
	assert.LessOrEqual(t, c.Size(), 2)

	c1 := NewLRUCache[string, string](3)
	for _, kv := range [][2]string{
		{"key1", "value1"},
		{"key2", "value2"},
		{"key3", "value3"},
		{"key2", "value2"},
		{"key1", "value1"},
		{"key3", "value3"},
	} {
		wg.Add(1)
		go func(k, v string) {
			defer wg.Done()
			c1.Put(k, v)
		}(kv[0], kv[1])
	}
	wg.Wait()
	assert.Equal(t, 3, c1.Size())

	for i := 1; i <= 3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			v, ok := c1.Get(fmt.Sprintf("key%d", idx))
			assert.True(t, ok)
			assert.Equal(t, fmt.Sprintf("value%d", idx), v)
			assert.Equal(t, 3, c1.Size())
		}(i)
	}
	wg.Wait()
}

// TestLRUCache_ConcurrentPutGetEviction verifies concurrent reads and evictions do not corrupt list state.
func TestLRUCache_ConcurrentPutGetEviction(t *testing.T) {
	const capacity = 16
	c := NewLRUCache[int, int](capacity)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 500 {
				k := (id*31 + i) % 64
				c.Put(k, k)
				if v, ok := c.Get(k); ok {
					assert.Equal(t, k, v)
				}
				assert.LessOrEqual(t, c.Size(), capacity)
			}
		}(g)
	}
	wg.Wait()
	assert.LessOrEqual(t, c.Size(), capacity)
}
