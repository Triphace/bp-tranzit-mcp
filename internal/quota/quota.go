// Package quota limits how many requests go to the upstream API.
package quota

import (
	"context"
	"errors"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// ErrExhausted means that the day's requests are used up.
var ErrExhausted = errors.New("the daily request limit of this server is used up")

// ErrBusy means that too many requests are waiting.
var ErrBusy = errors.New("this server is busy")

// The pace at which the server sends requests to BKK. A trip takes at most four:
// one to find each stop and two for the planner. So eight people who ask in the
// same moment are served within maxWait. BKK names no limit of its own; when it
// asks for fewer requests, the client pauses.
const (
	PerSecond = 4
	Burst     = 20
)

// maxWait is how long a request waits for its turn. The last request of eight
// trips gets its turn after 3 seconds. The rest is there so that it doesn't come
// in the same moment as the end of the wait.
const maxWait = 3*time.Second + 100*time.Millisecond

// Store keeps the count of each day outside the program, so that it outlives a
// restart and all instances of the program share it.
type Store interface {
	// Add adds n to the count of a day such as "2026-12-24", and returns the
	// new count.
	Add(ctx context.Context, day string, n int) (int, error)
}

// How long the store may take to answer, and how long it is left alone after it
// failed.
const (
	storeTimeout = 2 * time.Second
	storeRetry   = 30 * time.Second
)

// Quota admits a number of requests a day, and spreads bursts. The count starts
// again at midnight. Without a store it is kept in memory only: it also starts
// again when the program restarts, and each instance of the program has its own.
type Quota struct {
	perDay int
	loc    *time.Location
	now    func() time.Time
	bucket *rate.Limiter
	store  Store
	failed func(error)

	mu     sync.Mutex
	day    string
	used   int
	unsent int       // requests admitted that the store doesn't know about
	retry  time.Time // when the store is asked again after it failed
}

// New returns a Quota of perDay requests, with days starting at midnight in loc.
// Requests above burst wait until the rate of perSecond allows them.
func New(perDay int, perSecond float64, burst int, loc *time.Location, now func() time.Time) *Quota {
	return &Quota{
		perDay: perDay,
		loc:    loc,
		now:    now,
		bucket: rate.NewLimiter(rate.Limit(perSecond), burst),
	}
}

// KeepIn makes the quota count in store too. Call it before the first Admit.
// While the store can't be reached, the quota tells failed and counts on its
// own, and it hands in what the store missed once it answers again.
func (q *Quota) KeepIn(store Store, failed func(error)) {
	q.store, q.failed = store, failed
}

// SetPerDay changes the number of requests a day. It holds at once, also for
// the day that has begun.
func (q *Quota) SetPerDay(perDay int) {
	q.mu.Lock()
	q.perDay = perDay
	q.mu.Unlock()
}

// Admit takes one request from the quota, waiting for a short time if needed.
// A request that is turned away takes nothing.
func (q *Quota) Admit(ctx context.Context) error {
	if q.full() {
		return ErrExhausted // without waiting
	}
	wait, cancel := context.WithTimeout(ctx, maxWait)
	defer cancel()
	if err := q.bucket.Wait(wait); err != nil {
		return ErrBusy
	}
	if !q.take(ctx) {
		return ErrExhausted
	}
	return nil
}

// Used returns the number of requests admitted today.
func (q *Quota) Used() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.roll()
	return q.used
}

func (q *Quota) full() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.roll()
	return q.used >= q.perDay
}

func (q *Quota) take(ctx context.Context) bool {
	q.mu.Lock()
	q.roll()
	if q.used >= q.perDay {
		q.mu.Unlock()
		return false
	}
	q.used++
	if q.store == nil {
		q.mu.Unlock()
		return true
	}
	if q.now().Before(q.retry) {
		q.unsent++
		q.mu.Unlock()
		return true
	}
	day, n := q.day, 1+q.unsent
	q.unsent = 0
	q.mu.Unlock()

	// A caller that gives up must not leave it open whether the request counts.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	total, err := q.store.Add(ctx, day, n)
	if err != nil {
		q.failed(err)
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	q.roll()
	switch {
	case q.day != day:
		return true // midnight has passed, and the request counts for yesterday
	case err != nil:
		q.unsent += n
		q.retry = q.now().Add(storeRetry)
		return true
	}
	// The store also knows what earlier runs and other instances have used. If
	// that fills the day, this request is turned away, although it was counted.
	q.used = max(q.used, total)
	return total <= q.perDay
}

func (q *Quota) roll() {
	if day := q.now().In(q.loc).Format(time.DateOnly); day != q.day {
		q.day, q.used, q.unsent = day, 0, 0
	}
}
