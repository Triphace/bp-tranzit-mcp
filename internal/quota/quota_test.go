package quota_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/quota"
)

func TestDayEndsAtMidnightInBudapest(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 23, 22, 59, 0, 0, time.UTC) // 23:59 in Budapest
	q := quota.New(2, 1000, 1000, loc, func() time.Time { return now })
	for range 2 {
		if err := q.Admit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Admit(t.Context()); !errors.Is(err, quota.ErrExhausted) {
		t.Errorf("error = %v, want ErrExhausted", err)
	}
	if n := q.Used(); n != 2 {
		t.Errorf("used = %d, want 2", n)
	}
	now = now.Add(time.Minute)
	if err := q.Admit(t.Context()); err != nil {
		t.Errorf("error after midnight: %v", err)
	}
	if n := q.Used(); n != 1 {
		t.Errorf("used = %d, want 1", n)
	}
}

func TestLimitCanChangeDuringTheDay(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	q := quota.New(5, 1000, 1000, time.UTC, func() time.Time { return now })
	for range 3 {
		if err := q.Admit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// A lower limit holds for what is already used.
	q.SetPerDay(2)
	if err := q.Admit(t.Context()); !errors.Is(err, quota.ErrExhausted) {
		t.Errorf("error under a lowered limit = %v, want ErrExhausted", err)
	}
	q.SetPerDay(4)
	if err := q.Admit(t.Context()); err != nil {
		t.Errorf("error under a raised limit: %v", err)
	}
	if err := q.Admit(t.Context()); !errors.Is(err, quota.ErrExhausted) || q.Used() != 4 {
		t.Errorf("error = %v and %d used, want ErrExhausted and 4", err, q.Used())
	}
}

func TestBurstsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := quota.New(100, 1, 1, time.UTC, time.Now)
		start := time.Now()
		for range 3 {
			if err := q.Admit(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if d := time.Since(start); d != 2*time.Second {
			t.Errorf("three requests took %v, want 2s", d)
		}
		var busy atomic.Int32
		for range 10 {
			go func() {
				if errors.Is(q.Admit(context.Background()), quota.ErrBusy) {
					busy.Add(1)
				}
			}()
			synctest.Wait()
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if n := busy.Load(); n != 7 {
			t.Errorf("%d requests were turned away, want 7", n)
		}
		if n := q.Used(); n != 6 {
			t.Errorf("used = %d, want 6: those turned away take nothing", n)
		}
	})
}

// A link that many people open at once must not begin with errors.
func TestEightTripsAtOnce(t *testing.T) {
	const requestsOfATrip = 4
	synctest.Test(t, func(t *testing.T) {
		q := quota.New(1000, quota.PerSecond, quota.Burst, time.UTC, time.Now)
		var busy atomic.Int32
		for range 8 {
			go func() {
				for range requestsOfATrip {
					go func() {
						if q.Admit(context.Background()) != nil {
							busy.Add(1)
						}
					}()
				}
			}()
		}
		time.Sleep(4 * time.Second)
		synctest.Wait()
		if n := busy.Load(); n != 0 {
			t.Errorf("%d requests were turned away, want none", n)
		}
	})
}

func TestWaitAcrossMidnightCountsForTheNewDay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := quota.New(100, 1, 1, time.UTC, time.Now)
		midnight := time.Now().Truncate(24 * time.Hour).Add(24 * time.Hour)
		time.Sleep(time.Until(midnight) - 500*time.Millisecond)
		for range 2 { // the second one waits a second
			if err := q.Admit(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if n := q.Used(); n != 1 {
			t.Errorf("used = %d on the new day, want 1", n)
		}
	})
}

func TestLastRequestOfTheDayGoesToOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := quota.New(2, 2, 1, time.UTC, time.Now)
		if err := q.Admit(context.Background()); err != nil {
			t.Fatal(err)
		}
		// Four wait for their turn while one request is left.
		var admitted, exhausted atomic.Int32
		for range 4 {
			go func() {
				switch err := q.Admit(context.Background()); {
				case err == nil:
					admitted.Add(1)
				case errors.Is(err, quota.ErrExhausted):
					exhausted.Add(1)
				}
			}()
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if a, e := admitted.Load(), exhausted.Load(); a != 1 || e != 3 || q.Used() != 2 {
			t.Errorf("%d admitted, %d told that the day is used up, %d used, want 1, 3 and 2", a, e, q.Used())
		}
	})
}

// memory is a store that outlives the quotas of a test.
type memory struct {
	mu    sync.Mutex
	days  map[string]int
	calls int
	down  bool
}

func (m *memory) Add(_ context.Context, day string, n int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.down {
		return 0, errors.New("down")
	}
	if m.days == nil {
		m.days = make(map[string]int)
	}
	m.days[day] += n
	return m.days[day], nil
}

func TestCountOutlivesTheProgram(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 23, 22, 59, 0, 0, time.UTC) // 23:59 in Budapest
	store := &memory{}
	start := func() *quota.Quota {
		q := quota.New(3, 1000, 1000, loc, func() time.Time { return now })
		q.KeepIn(store, func(err error) { t.Errorf("the store failed: %v", err) })
		return q
	}
	admit := func(q *quota.Quota, want error) {
		t.Helper()
		if err := q.Admit(t.Context()); !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	q := start()
	admit(q, nil)
	admit(q, nil)
	q = start() // the program stopped, and starts with nothing in its memory
	admit(q, nil)
	admit(q, quota.ErrExhausted)
	if n := q.Used(); n != 3 || store.days["2026-12-23"] != 3 {
		t.Errorf("used = %d, the store holds %v, want 3 and 3", n, store.days)
	}
	q = start()
	admit(q, quota.ErrExhausted)
	calls := store.calls
	admit(q, quota.ErrExhausted)
	if store.calls != calls {
		t.Error("the store was asked again on a day that is used up")
	}
	now = now.Add(time.Minute)
	admit(q, nil)
	if n := store.days["2026-12-24"]; n != 1 {
		t.Errorf("the new day has %d in the store, want 1", n)
	}
}

func TestCountGoesOnWithoutTheStore(t *testing.T) {
	now := time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)
	store := &memory{down: true}
	failures := 0
	q := quota.New(5, 1000, 1000, time.UTC, func() time.Time { return now })
	q.KeepIn(store, func(error) { failures++ })
	for range 3 {
		if err := q.Admit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if store.calls != 1 || failures != 1 || q.Used() != 3 {
		t.Errorf("%d calls, %d failures, %d used, want 1, 1 and 3: a store that failed is left alone for a while", store.calls, failures, q.Used())
	}
	store.down = false
	now = now.Add(time.Minute)
	if err := q.Admit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := store.days["2026-12-23"]; n != 4 {
		t.Errorf("the store holds %d, want 4: also those it missed", n)
	}
	if err := q.Admit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := q.Admit(t.Context()); !errors.Is(err, quota.ErrExhausted) {
		t.Errorf("error = %v, want ErrExhausted", err)
	}
}
