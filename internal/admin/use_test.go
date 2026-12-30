package admin

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/settings"
)

func counted(t time.Time, client, as string, used float64) Line {
	l := call(t, "departures", client, "ok", 100, used)
	l.CountedAs = as
	return l
}

func useOf(day string, calls, requests, refusals map[string]float64) Line {
	return Line{Level: "INFO", Msg: "use of the day", Day: day, Calls: calls, BKKRequests: requests, Refusals: refusals}
}

type counts = map[string]float64

// useSample has a day that the server counted, and one before it did.
func useSample() *Snapshot {
	paused := counted(at(24, 15, 5), "Claude-User", "assistant", 0)
	paused.Outcome = "paused"
	return &Snapshot{
		Complete: true,
		Started: &Line{Msg: "started", Version: "1.0.1", DailyLimit: 1000,
			CallsPerDay: counts{"each": 100, "Claude": 10, "Gemini": 5, "Muse": 5, "Grok": 5}},
		Use: []Line{
			useOf("2026-12-24", counts{"Claude": 3}, counts{"Claude": 4}, counts{"Claude": 1}),
			useOf("2026-12-24", counts{"Claude": 5, "ChatGPT": 2}, counts{"Claude": 6, "New": 2}, counts{"other": 2}),
		},
		Calls: []Line{
			paused,
			counted(at(24, 15, 0), "openai-mcp", "person", 30),
			counted(at(24, 14, 50), "openai-mcp", "person", 29),
			counted(at(24, 14, 40), "openai-mcp", "person", 28), // not in a line of the day yet
			counted(at(24, 14, 30), "Google", "assistant", 27),
			counted(at(24, 14, 0), "Python-urllib", "assistant", 26),
			counted(at(24, 13, 0), "openai-mcp", "address", 25), // only calls itself ChatGPT
			counted(at(22, 12, 0), "Claude-User", "assistant", 7),
			counted(at(22, 11, 0), "some-client", "assistant", 6), // from Claude's network
			counted(at(22, 10, 0), "grok-connectors-manager", "assistant", 5),
		},
	}
}

func rowsOf(v limitsPage) (rows []string) {
	for _, r := range v.Rows {
		rows = append(rows, strings.Join([]string{r.Label, r.Calls.N, r.Calls.Limit, r.Calls.Percent, r.Note, r.Requests, r.Refusals}, "|"))
	}
	return rows
}

func TestLimitsTellTheUseByAssistant(t *testing.T) {
	v := makeLimits(useSample(), at(24, 15, 40), settings.Settings{}, "")
	if got, want := rowsOf(v), []string{
		"ChatGPT és dot|3|||fejenként 100|0|0",
		"Claude|8|10|80%||10|1",
		"Gemini|1|5|20%||0|0",
		"Muse|1|5|20%||0|0",
		"Grok|0|5|0%||0|0",
		"Egyéb|1|||hálózatonként 100|2|2",
	}; !slices.Equal(got, want) {
		t.Errorf("rows = %q, want %q", got, want)
	}
	// The requests of the last calls are in no line of the day yet.
	if v.Calls != "14" || v.Requests.N != "30" || v.Requests.Limit != "1000" || v.Refusals != "3" || v.Untold || v.NoLimits {
		t.Errorf("page = %+v", v)
	}
	if v.Headline != "Fogytán: Claude 80%" {
		t.Errorf("headline = %q", v.Headline)
	}
	if len(v.Days) != 3 || v.Days[0].Label != "ma" || !v.Days[0].Current || v.Days[2].Query != "?nap=2026-12-22" ||
		v.Days[1].Requests.N != "0" || v.Days[2].Calls[1].N != "2" || v.Days[2].Calls[4].N != "1" || v.Days[2].Requests.N != "7" || v.Days[2].Refusals != "–" {
		t.Errorf("days = %+v", v.Days)
	}
}

func TestLimitsShowAChosenDay(t *testing.T) {
	now := at(24, 15, 40)
	v := makeLimits(useSample(), now, settings.Settings{}, "2026-12-22")
	if v.Today || v.Day != "dec. 22." || v.Calls != "3" || v.Requests.N != "7" || !v.Untold || v.Rows[1].Requests != "–" || v.Refusals != "–" ||
		v.Headline != "Egyik keret sem volt fogytán" {
		t.Errorf("page = %+v", v)
	}
	for _, odd := range []string{"2026-12-25", "2026-11-24", "2026-13-99", "<b>"} {
		if v := makeLimits(useSample(), now, settings.Settings{}, odd); !v.Today || !v.Days[0].Current {
			t.Errorf("%s shows %s", odd, v.Day)
		}
	}
}

func TestLimitsHeadlines(t *testing.T) {
	now := at(24, 15, 40)
	over := useSample()
	over.Use = append(over.Use, useOf("2026-12-24", counts{"Claude": 3}, nil, nil))
	quiet := useSample()
	quiet.Use = nil
	old := useSample() // a server that doesn't tell its limits yet
	old.Started.CallsPerDay, old.Use = nil, nil
	for _, tt := range []struct {
		snap *Snapshot
		set  settings.Settings
		want string
	}{
		{over, settings.Settings{}, "Elfogyott: Claude"},
		{quiet, settings.Settings{}, "Ma egyik keret sincs fogytán"},
		{quiet, settings.Settings{DailyLimit: 32}, "Fogytán: összes BKK-kérés 93%"},
		{old, settings.Settings{}, "Napi keretek"},
		{&Snapshot{Complete: true}, settings.Settings{}, "Napi keretek"},
	} {
		if v := makeLimits(tt.snap, now, tt.set, ""); v.Headline != tt.want {
			t.Errorf("headline = %q, want %q", v.Headline, tt.want)
		}
	}
}

// A line of the day keeps the numbers right when the lines of its calls are too
// many to read.
func TestUseFillsInForCallsThatWereNotRead(t *testing.T) {
	snap := &Snapshot{
		Started: &Line{DailyLimit: 1000},
		Use:     []Line{useOf("2026-12-23", counts{"Claude": 400}, counts{"Claude": 500}, counts{})},
	}
	now := at(24, 15, 40)
	if v := makeLimits(snap, now, settings.Settings{}, "2026-12-23"); v.Calls != "400" || v.Requests.N != "500" {
		t.Errorf("page = %+v", v)
	}
	if o := makeOverview(snap, now, settings.Settings{}); o.Bars[chartDays-2].N != "500" {
		t.Errorf("the chart has %s requests", o.Bars[chartDays-2].N)
	}
}

func TestTheLimitsPage(t *testing.T) {
	s := newFixture(t, nil)
	session := cookie(s.signIn(), sessionCookie)
	s.source.snap = useSample()
	w := s.do("GET", "/keretek", session)
	page := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	for _, want := range []string{"Fogytán: Claude 80%", `<a href="/keretek" aria-current="page">`, "fejenként 100", `<a href="?nap=2026-12-22">dec. 22.</a>`, "A keret 80%-a fogyott el"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page doesn't have %q", want)
		}
	}
	if page := s.do("GET", "/keretek?nap=2026-12-22", session).Body.String(); !strings.Contains(page, "Erről a napról nincs bontás") {
		t.Error("the page doesn't tell what it can't know")
	}
}
