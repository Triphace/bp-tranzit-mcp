package futar

import (
	"sync"
	"time"
)

const (
	// pauseLength is how long an endpoint is left alone after it failed.
	pauseLength = 15 * time.Second
	// failuresToPause is how many times in a row it must fail before that. One
	// question alone can make the API fail, and must not stop the others.
	failuresToPause = 2
)

// outage remembers which endpoints of the API don't answer, so that requests
// which would fail aren't sent: they would take from the day's requests, and
// keep people waiting. The endpoints are apart, because the planner can be down
// while departures work.
type outage struct {
	now func() time.Time

	mu        sync.Mutex
	endpoints map[string]*endpointState
	slowDown  time.Time // until when the API wants no requests at all
}

type endpointState struct {
	failures int // in a row
	until    time.Time
}

// check returns an error if a request to the endpoint must not be sent now. When
// a pause is over, it lets one request through to try, and goes on with the
// pause for the others until that one has its answer.
func (o *outage) check(endpoint string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.now()
	if now.Before(o.slowDown) {
		return &Error{Kind: KindRateLimited}
	}
	e := o.endpoints[endpoint]
	if e == nil || e.failures < failuresToPause {
		return nil
	}
	if now.Before(e.until) {
		return &Error{Kind: KindUnavailable}
	}
	e.until = now.Add(pauseLength)
	return nil
}

// failed notes that the API didn't answer a request to the endpoint.
func (o *outage) failed(endpoint string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	e := o.endpoints[endpoint]
	if e == nil {
		e = &endpointState{}
		o.endpoints[endpoint] = e
	}
	e.failures++
	e.until = o.now().Add(pauseLength)
}

// answered notes that the API answered, whatever it said.
func (o *outage) answered(endpoint string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.endpoints, endpoint)
}

// limited notes that the API asked for fewer requests. That is about the key, so
// it holds for every endpoint, and at once.
func (o *outage) limited() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.slowDown = o.now().Add(pauseLength)
}
