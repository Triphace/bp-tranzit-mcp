package mcpserver

import (
	"log/slog"
	"sync"
	"time"
)

// refusal kinds that are counted for the log.
type refusedBy int

const (
	refusedMinute  refusedBy = iota // a tool call over the limit by minute
	refusedDay                      // a tool call over the limit by day
	refusedRequest                  // an HTTP request over its limit
	refusedKinds
)

// refusalsEvery is the time between two lines about refusals.
const refusalsEvery = 10 * time.Minute

// refusals counts what the limits for a caller refuse, and writes the counts to
// the log: the first at once, then at most one line in a while, however many
// there are. The lines tell neither who was refused nor what was asked.
type refusals struct {
	log *slog.Logger
	now func() time.Time

	mu      sync.Mutex
	counts  [refusedKinds]int // since the last line
	written time.Time
}

func (r *refusals) add(kind refusedBy) {
	r.mu.Lock()
	r.counts[kind]++
	r.mu.Unlock()
	r.report()
}

// report writes the counts if there are any and the last line is old enough. It
// runs at every request, because a timer may not run while the platform gives
// the program no processor.
func (r *refusals) report() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.now().Sub(r.written) >= refusalsEvery {
		r.write()
	}
}

// flush writes the counts that are left when the program stops.
func (r *refusals) flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.write()
}

func (r *refusals) write() {
	if r.counts == [refusedKinds]int{} {
		return
	}
	r.log.Warn("refused by a limit", "calls_over_minute", r.counts[refusedMinute], "calls_over_day", r.counts[refusedDay], "requests_over_minute", r.counts[refusedRequest])
	r.counts, r.written = [refusedKinds]int{}, r.now()
}
