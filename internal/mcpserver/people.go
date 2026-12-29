package mcpserver

import (
	"log/slog"
	"sync"
	"time"
)

// people counts the people of a day whom ChatGPT tells apart, and writes the
// number to the log: when the day is over, and when the program stops. The line
// has a number only, and no call has a mark of who made it.
//
// The number starts again with the program, because who has called is kept in
// memory only. With several lines for a day, the largest is the least that the
// number of people can be, and their sum is the most.
type people struct {
	log *slog.Logger
	loc *time.Location
	now func() time.Time

	mu  sync.Mutex
	day string
	n   int
}

// add counts someone who hasn't called before on this day.
func (p *people) add() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.turn()
	p.n++
}

// report writes the number of a day that is over. It runs at every request,
// because a timer may not run while the platform gives the program no processor.
func (p *people) report() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.turn()
}

// turn starts a new day if there is one.
func (p *people) turn() {
	if day := p.now().In(p.loc).Format(time.DateOnly); day != p.day {
		p.write()
		p.day = day
	}
}

// flush writes the number so far when the program stops.
func (p *people) flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.write()
}

func (p *people) write() {
	if p.n > 0 {
		p.log.Info("people of the day", "assistant", chatGPT, "day", p.day, "people", p.n)
	}
	p.n = 0
}
