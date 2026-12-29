package futar_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
	"github.com/Triphace/bp-tranzit-mcp/internal/futartest"
)

const pause = 15 * time.Second

// unsteady is an API whose endpoints fail as a test wants. It counts the
// requests that reach it, and those that were counted for the day.
type unsteady struct {
	*futar.Client
	now       time.Time
	status    atomic.Int64 // of every answer; 0 is a good answer
	broken    atomic.Value // the only endpoint that fails, if set
	hold      chan struct{}
	sent, day atomic.Int64
}

func newUnsteady(t *testing.T) *unsteady {
	t.Helper()
	u := &unsteady{now: futartest.Now}
	u.broken.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.sent.Add(1)
		if u.hold != nil {
			<-u.hold
		}
		if status := int(u.status.Load()); status != 0 && strings.HasSuffix(r.URL.Path, u.broken.Load().(string)) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("<html>down</html>"))
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"status":"OK","data":{"entry":{"stopIds":[],"alertIds":[]}}}`))
	}))
	t.Cleanup(srv.Close)
	u.Client = futar.New(futar.Options{
		BaseURL: srv.URL, Now: func() time.Time { return u.now },
		Admit: func(context.Context) error { u.day.Add(1); return nil },
	})
	return u
}

func (u *unsteady) search(t *testing.T, want futar.ErrorKind) {
	t.Helper()
	if _, err := u.Search(t.Context(), "x"); !futar.IsKind(err, want) {
		t.Errorf("error = %v, want kind %d", err, want)
	}
}

func (u *unsteady) expectSent(t *testing.T, when string, n int64) {
	t.Helper()
	if u.sent.Load() != n || u.day.Load() != n {
		t.Errorf("%s: %d requests sent and %d counted for the day, want %d", when, u.sent.Load(), u.day.Load(), n)
	}
}

func TestAnOutagePausesRequests(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		kind   futar.ErrorKind // while requests are still sent
	}{
		"server error":             {http.StatusBadGateway, futar.KindUnavailable},
		"a page instead of data":   {http.StatusOK, futar.KindBadResponse},
		"a page with another code": {http.StatusNotFound, futar.KindBadResponse},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUnsteady(t)
			u.status.Store(int64(c.status))
			u.search(t, c.kind)
			u.search(t, c.kind)
			for range 5 {
				u.search(t, futar.KindUnavailable)
			}
			u.expectSent(t, "in the pause", 2)

			// One request tries again. It fails, so the pause begins again.
			u.now = u.now.Add(pause)
			u.search(t, c.kind)
			u.search(t, futar.KindUnavailable)
			u.expectSent(t, "after the pause", 3)

			u.now = u.now.Add(pause)
			u.status.Store(0)
			for range 3 {
				if _, err := u.Search(t.Context(), "x"); err != nil {
					t.Errorf("after the outage: %v", err)
				}
			}
			u.expectSent(t, "after the outage", 6)
		})
	}
}

// Someone can find a question that makes the API fail. It must not stop the
// answers to others.
func TestOneFailureDoesNotPause(t *testing.T) {
	u := newUnsteady(t)
	for range 4 {
		u.status.Store(http.StatusInternalServerError)
		u.search(t, futar.KindUnavailable)
		u.status.Store(0)
		if _, err := u.Search(t.Context(), "x"); err != nil {
			t.Errorf("after one failure: %v", err)
		}
	}
	u.expectSent(t, "failures apart", 8)
}

func TestEndpointsPauseApart(t *testing.T) {
	u := newUnsteady(t)
	u.status.Store(http.StatusServiceUnavailable)
	u.broken.Store("/search")
	for range 4 {
		u.search(t, futar.KindUnavailable)
	}
	if _, err := u.Alerts(t.Context()); err != nil {
		t.Errorf("another endpoint: %v", err)
	}
	u.search(t, futar.KindUnavailable) // its success is not the other's
	u.expectSent(t, "one endpoint is down", 3)
}

func TestARequestForFewerHoldsForAll(t *testing.T) {
	u := newUnsteady(t)
	u.status.Store(http.StatusTooManyRequests)
	u.search(t, futar.KindRateLimited)
	u.status.Store(0)
	u.search(t, futar.KindRateLimited)
	if _, err := u.Alerts(t.Context()); !futar.IsKind(err, futar.KindRateLimited) {
		t.Errorf("another endpoint: %v", err)
	}
	u.expectSent(t, "asked to slow down", 1)
	u.now = u.now.Add(pause)
	if _, err := u.Search(t.Context(), "x"); err != nil {
		t.Errorf("after the pause: %v", err)
	}
}

// A refused question is an answer, and so is a refused key.
func TestAnswersThatRefuseDoNotPause(t *testing.T) {
	u := newUnsteady(t)
	u.status.Store(http.StatusUnauthorized)
	for range 4 {
		u.search(t, futar.KindUnauthorized)
	}
	u.expectSent(t, "the key is refused", 4)
}

func TestOneRequestTriesAfterAPause(t *testing.T) {
	u := newUnsteady(t)
	u.status.Store(http.StatusBadGateway)
	u.search(t, futar.KindUnavailable)
	u.search(t, futar.KindUnavailable)
	u.now = u.now.Add(pause)
	u.status.Store(0)
	u.hold = make(chan struct{})
	done := make(chan error)
	go func() { _, err := u.Search(t.Context(), "x"); done <- err }()
	for u.sent.Load() < 3 {
		time.Sleep(time.Millisecond)
	}
	u.search(t, futar.KindUnavailable) // while the first waits for its answer
	close(u.hold)
	if err := <-done; err != nil {
		t.Errorf("the request that tried: %v", err)
	}
	u.expectSent(t, "one request tries", 3)
}

func TestCallersThatGiveUpDoNotPause(t *testing.T) {
	u := newUnsteady(t)
	u.hold = make(chan struct{})
	for range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		if _, err := u.Search(ctx, "x"); err == nil {
			t.Error("no error")
		}
		cancel()
	}
	close(u.hold)
	if _, err := u.Search(t.Context(), "x"); err != nil {
		t.Errorf("after callers gave up: %v", err)
	}
}
