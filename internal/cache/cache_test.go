package cache_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/cache"
)

func TestGet(t *testing.T) {
	now := time.Unix(1000, 0)
	c := cache.New[int](10, func() time.Time { return now })
	loads := 0
	get := func() cache.Result[int] {
		t.Helper()
		r, err := c.Get(t.Context(), "k", time.Minute, func(context.Context) (int, error) { loads++; return loads, nil })
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := get()
	now = now.Add(59 * time.Second)
	if r := get(); r != first {
		t.Errorf("got %v before the end, want %v", r, first)
	}
	now = now.Add(time.Second)
	if r := get(); r.Value != 2 || !r.Loaded.Equal(now) {
		t.Errorf("got %v after the end, want a new value", r)
	}
}

func TestErrorsAreNotKept(t *testing.T) {
	c := cache.New[int](10, time.Now)
	boom := errors.New("boom")
	if _, err := c.Get(t.Context(), "k", time.Hour, func(context.Context) (int, error) { return 0, boom }); !errors.Is(err, boom) {
		t.Fatalf("error = %v", err)
	}
	if r, err := c.Get(t.Context(), "k", time.Hour, func(context.Context) (int, error) { return 7, nil }); err != nil || r.Value != 7 {
		t.Errorf("got %v, %v", r, err)
	}
}

func TestCrashIsAnError(t *testing.T) {
	c := cache.New[int](10, time.Now)
	const lat = 47.498
	_, err := c.Get(t.Context(), "k", time.Hour, func(context.Context) (int, error) { return crashAt(nil, lat), nil })
	// Go's own stack trace has the bits of the position.
	if err == nil || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), fmt.Sprintf("%x", math.Float64bits(lat))) {
		t.Errorf("error = %v", err)
	}
}

//go:noinline
func crashAt(seen map[float64]int, lat float64) int {
	if seen[lat] == 0 {
		panic("private")
	}
	return seen[lat]
}

func TestConcurrentCallsShareALoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.New[int](10, time.Now)
		var loads atomic.Int32
		load := func(context.Context) (int, error) {
			loads.Add(1)
			time.Sleep(time.Second)
			return 1, nil
		}
		// The caller that starts the load gives up, which must not harm the others.
		impatient, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := c.Get(impatient, "k", time.Hour, load); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("error = %v", err)
			}
		})
		synctest.Wait()
		for range 20 {
			wg.Go(func() {
				if r, err := c.Get(t.Context(), "k", time.Hour, load); err != nil || r.Value != 1 {
					t.Errorf("got %v, %v", r, err)
				}
			})
		}
		wg.Wait()
		if n := loads.Load(); n != 1 {
			t.Errorf("%d loads, want 1", n)
		}
	})
}

func TestSizeIsLimited(t *testing.T) {
	now := time.Unix(1000, 0)
	c := cache.New[int](3, func() time.Time { return now })
	loads := 0
	get := func(key string) {
		_, _ = c.Get(t.Context(), key, time.Hour, func(context.Context) (int, error) { loads++; return 0, nil })
	}
	for i := range 4 {
		get(fmt.Sprint(i))
		now = now.Add(time.Second)
	}
	get("3")
	if loads != 4 {
		t.Errorf("the newest entry was dropped")
	}
	get("0")
	if loads != 5 {
		t.Errorf("the oldest entry was kept")
	}
}
