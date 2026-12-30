package mcpserver

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// useEvery is the time between two lines about the use of the day.
const useEvery = 10 * time.Minute

// otherCallers is the name in the log for all who call from no known assistant.
const otherCallers = "other"

// used is something that an assistant uses up.
type used int

const (
	usedCall    used = iota // a tool call that the limits let through
	usedRequest             // a request to BKK
	usedRefusal             // a call or an HTTP request that a limit refused
	usedKinds
)

// use counts what each assistant uses up on a day, and writes the counts since
// the last line to the log, so the lines of a day add up. A line has numbers for
// assistants only: it tells neither who called nor what was asked.
type use struct {
	log *slog.Logger
	loc *time.Location
	now func() time.Time

	mu     sync.Mutex
	day    string
	first  time.Time // when the first of the counts came
	counts map[string]*[usedKinds]int
}

func (u *use) add(assistant string, what used) {
	if assistant == "" {
		assistant = otherCallers
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.turn()
	if len(u.counts) == 0 {
		u.first, u.counts = u.now(), map[string]*[usedKinds]int{}
	}
	if u.counts[assistant] == nil {
		u.counts[assistant] = &[usedKinds]int{}
	}
	u.counts[assistant][what]++
}

// report writes the counts if the first of them is old enough, or its day is
// over. It runs at every request, because a timer may not run while the platform
// gives the server no processor.
func (u *use) report() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.turn()
	if u.now().Sub(u.first) >= useEvery {
		u.write()
	}
}

// turn starts a new day if there is one.
func (u *use) turn() {
	if day := u.now().In(u.loc).Format(time.DateOnly); day != u.day {
		u.write()
		u.day = day
	}
}

// flush writes the counts that are left when the server stops.
func (u *use) flush() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.write()
}

func (u *use) write() {
	if len(u.counts) == 0 {
		return
	}
	var by [usedKinds]map[string]int
	for what := range by {
		by[what] = map[string]int{}
		for assistant, n := range u.counts {
			if n[what] > 0 {
				by[what][assistant] = n[what]
			}
		}
	}
	u.log.Info("use of the day", "day", u.day, "calls", by[usedCall], "bkk_requests", by[usedRequest], "refusals", by[usedRefusal])
	u.counts = nil
}

// spender is the assistant whose call is being answered. The requests to BKK
// that the call causes count for it.
type spender struct {
	use       *use
	assistant string
}

type spenderKey struct{}

// CountAPIRequest adds a request to BKK to the tool call that caused it. When
// several calls wait for the same answer from BKK, it counts for the first.
func CountAPIRequest(ctx context.Context) {
	if s, ok := ctx.Value(spenderKey{}).(spender); ok {
		s.use.add(s.assistant, usedRequest)
	}
	countMeasured(ctx)
}

// Daily returns the limits by day for the log: the calls that all users of an
// assistant share, and those that each person or address has.
func (l Limits) Daily() map[string]int {
	return map[string]int{
		"each": l.CallsPerDay, claude: l.SharedPerDay, grok: l.GrokPerDay, muse: l.MusePerDay, gemini: l.GeminiPerDay,
	}
}
