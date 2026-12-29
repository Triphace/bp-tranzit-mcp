// Package cache provides a small in-memory cache that merges concurrent loads.
package cache

import (
	"context"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/Triphace/bp-tranzit-mcp/internal/crash"
)

// Cache keeps values for a limited time. It is safe for concurrent use.
type Cache[V any] struct {
	max int
	now func() time.Time

	mu      sync.Mutex
	entries map[string]entry[V]
	swept   time.Time
	group   singleflight.Group
}

type entry[V any] struct {
	value   V
	loaded  time.Time
	expires time.Time
}

// Result is a cached value and the time it was loaded.
type Result[V any] struct {
	Value  V
	Loaded time.Time
}

// New returns a cache that holds at most max values.
func New[V any](max int, now func() time.Time) *Cache[V] {
	return &Cache[V]{max: max, now: now, entries: make(map[string]entry[V])}
}

// Get returns the value for key, calling load when there is none or it is older
// than ttl. Concurrent calls for a key share one load, which goes on when the
// caller that started it gives up. Errors aren't cached.
func (c *Cache[V]) Get(ctx context.Context, key string, ttl time.Duration, load func(context.Context) (V, error)) (Result[V], error) {
	if e, ok := c.lookup(key); ok {
		return Result[V]{e.value, e.loaded}, nil
	}
	ch := c.group.DoChan(key, func() (_ any, err error) {
		// A crash here would end the program, out of reach of the caller.
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("loading: %w", crash.Error(p))
			}
		}()
		if e, ok := c.lookup(key); ok {
			return Result[V]{e.value, e.loaded}, nil
		}
		v, err := load(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		return Result[V]{v, c.store(key, v, ttl)}, nil
	})
	select {
	case <-ctx.Done():
		return Result[V]{}, ctx.Err()
	case r := <-ch:
		if r.Err != nil {
			return Result[V]{}, r.Err
		}
		return r.Val.(Result[V]), nil
	}
}

func (c *Cache[V]) lookup(key string) (entry[V], bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	// Keys can hold what people asked, so expired entries don't stay until the
	// cache is full. Once a minute is enough, because this looks at all of them.
	if now.Sub(c.swept) >= time.Minute {
		c.swept = now
		for k, e := range c.entries {
			if !now.Before(e.expires) {
				delete(c.entries, k)
			}
		}
	}
	e, ok := c.entries[key]
	if !ok || !now.Before(e.expires) {
		return entry[V]{}, false
	}
	return e, true
}

func (c *Cache[V]) store(key string, v V, ttl time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if _, ok := c.entries[key]; !ok && len(c.entries) >= c.max {
		c.evict(now)
	}
	c.entries[key] = entry[V]{value: v, loaded: now, expires: now.Add(ttl)}
	return now
}

// evict drops the expired entries, or the one that expires first if none has.
func (c *Cache[V]) evict(now time.Time) {
	var oldest string
	var oldestExpiry time.Time
	for k, e := range c.entries {
		if !now.Before(e.expires) {
			delete(c.entries, k)
			continue
		}
		if oldest == "" || e.expires.Before(oldestExpiry) {
			oldest, oldestExpiry = k, e.expires
		}
	}
	if len(c.entries) >= c.max {
		delete(c.entries, oldest)
	}
}
