package mcpserver

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/futartest"
)

func useLines(log string) (lines []string) {
	for l := range strings.Lines(log) {
		if _, line, ok := strings.Cut(l, `"msg":"use of the day",`); ok {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}

func TestTheUseOfADayIsCountedByAssistant(t *testing.T) {
	now := futartest.Now
	f := setup(t, 100, func(o *Options) {
		o.Limits = Limits{RequestsPerMinute: 2, CallsPerMinute: 1, CallsPerDay: 10, SharedPerMinute: 2, SharedPerDay: 10}
		o.Now = func() time.Time { return now }
	})
	web := httptest.NewServer(f.server.Handler(clouds))
	defer web.Close()
	ask := asker(t, web.URL+"/mcp")
	expect := func(when string, want ...string) {
		t.Helper()
		if got := useLines(f.log.String()); !slices.Equal(got, want) {
			t.Errorf("%s:\n%q, want\n%q", when, got, want)
		}
	}
	today, tomorrow := now.Format(time.DateOnly), now.AddDate(0, 0, 1).Format(time.DateOnly)

	ask("192.0.2.1", "private-anna") // a search and a board from BKK, then all from the cache
	ask("192.0.2.1", "private-anna") // refused
	for range 3 {
		ask("198.51.100.1", noSubject) // the third is refused
	}
	for range 3 {
		ask(stranger, noSubject) // refused twice: as a call, then as a request
	}
	expect("at once") // no line that could go with a call
	now = now.Add(useEvery)
	first := `"day":"` + today + `","calls":{"ChatGPT":1,"Claude":2,"other":1},"bkk_requests":{"ChatGPT":2},"refusals":{"ChatGPT":1,"Claude":1,"other":2}}`
	ask("198.51.100.1", noSubject)
	expect("after a while", first)

	now = now.AddDate(0, 0, 1)
	second := `"day":"` + today + `","calls":{"Claude":1},"bkk_requests":{},"refusals":{}}`
	ask("192.0.2.1", "private-anna")
	expect("on the next day", first, second)
	f.server.Close()
	last := `"day":"` + tomorrow + `","calls":{"ChatGPT":1},"bkk_requests":{},"refusals":{}}`
	expect("at the end", first, second, last)
	f.server.Close()
	expect("nothing is told twice", first, second, last)
	if log := f.log.String(); strings.Contains(log, "private") || strings.Contains(log, stranger) || strings.Contains(log, "Kálmán") {
		t.Errorf("the log tells who called or what was asked: %s", log)
	}
}

func TestAPausedServerUsesNothingUp(t *testing.T) {
	f := setup(t, 100, func(o *Options) { o.Paused = true })
	web := httptest.NewServer(f.server.Handler(clouds))
	defer web.Close()
	asker(t, web.URL+"/mcp")("198.51.100.1", noSubject)
	f.server.Close()
	if lines := useLines(f.log.String()); len(lines) > 0 {
		t.Errorf("lines of a paused server: %q", lines)
	}
}

func TestTheLogTellsTheDailyLimits(t *testing.T) {
	l := Limits{CallsPerDay: 1, SharedPerDay: 2, GrokPerDay: 3, MusePerDay: 4, GeminiPerDay: 5}
	got := l.Daily()
	for name, want := range map[string]int{"each": 1, "Claude": 2, "Grok": 3, "Muse": 4, "Gemini": 5} {
		if got[name] != want || len(got) != 5 {
			t.Errorf("%s = %d, want %d: %v", name, got[name], want, got)
		}
	}
}
