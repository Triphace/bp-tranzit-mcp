package cache

import (
	"context"
	"testing"
	"time"
)

func TestExpiredEntriesAreForgotten(t *testing.T) {
	now := time.Unix(1000, 0)
	c := New[int](10, func() time.Time { return now })
	load := func(context.Context) (int, error) { return 1, nil }
	for _, key := range []string{"short", "long"} {
		ttl := time.Minute
		if key == "long" {
			ttl = time.Hour
		}
		if _, err := c.Get(t.Context(), key, ttl, load); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(2 * time.Minute)
	if _, err := c.Get(t.Context(), "long", time.Hour, load); err != nil {
		t.Fatal(err)
	}
	if _, kept := c.entries["short"]; kept || len(c.entries) != 1 {
		t.Errorf("entries = %v, want only the one that hasn't expired", c.entries)
	}
}
