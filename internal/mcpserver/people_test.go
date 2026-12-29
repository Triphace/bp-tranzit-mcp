package mcpserver

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/futartest"
)

func TestPeopleOfADayAreCounted(t *testing.T) {
	now := futartest.Now
	f := setup(t, 100, func(o *Options) { o.Now = func() time.Time { return now } })
	web := httptest.NewServer(f.server.Handler(clouds))
	defer web.Close()
	ask := asker(t, web.URL+"/mcp")
	expect := func(when string, want ...string) {
		t.Helper()
		var got []string
		for l := range strings.Lines(f.log.String()) {
			if _, line, ok := strings.Cut(l, `"msg":"people of the day",`); ok {
				got = append(got, strings.TrimSpace(line))
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}
	line := func(day time.Time, n int) string {
		return fmt.Sprintf(`"assistant":"ChatGPT","day":%q,"people":%d}`, day.Format(time.DateOnly), n)
	}

	today, tomorrow := now, now.AddDate(0, 0, 1)
	ask("192.0.2.1", "private-anna")
	ask("192.0.2.2", "private-anna") // from another address
	ask("192.0.2.1", "private-bela")
	ask("192.0.2.1", noSubject)         // nobody knows who
	ask("198.51.100.1", "private-cili") // Claude tells nobody apart
	ask(stranger, "private-made-up")    // and an id from elsewhere can be made up
	expect("while the day lasts")       // no line that could go with a call
	now = tomorrow
	ask("198.51.100.1", noSubject)
	expect("on the next day", line(today, 2))
	ask("192.0.2.1", "private-anna") // counts again
	f.server.Close()
	expect("at the end", line(today, 2), line(tomorrow, 1))
	f.server.Close()
	expect("nothing is told twice", line(today, 2), line(tomorrow, 1))
	if strings.Contains(f.log.String(), "private") {
		t.Errorf("the log tells who called: %s", f.log)
	}
}
