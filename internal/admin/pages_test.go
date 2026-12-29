package admin

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/settings"
)

var budapest = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		panic(err)
	}
	return loc
}()

// at returns a time in Budapest in December 2026.
func at(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, budapest)
}

func call(t time.Time, tool, client, outcome string, ms, used float64) Line {
	return Line{Time: t.UTC(), Level: "INFO", Msg: "tool call", Tool: tool, Client: client, Outcome: outcome, Ms: ms, Used: used}
}

func warn(t time.Time, msg string) Line { return Line{Time: t.UTC(), Level: "WARN", Msg: msg} }

// sample is a log of two days, newest first, as Cloud Logging gives it.
func sample() *Snapshot {
	over := warn(at(24, 14, 12), "caller over the daily limit")
	over.Network, over.Client = "203.0.113.7", "Python-urllib"
	bkk := warn(at(23, 8, 5), "BKK API error")
	bkk.Level = "ERROR"
	return &Snapshot{
		Complete: true,
		Started:  &Line{Time: at(24, 7, 0).UTC(), Msg: "started", Version: "0.4.0", DailyLimit: 500},
		Calls: []Line{
			call(at(24, 15, 0), "departures", "Claude-User", "ok", 900, 214),
			call(at(24, 14, 0), "plan_trip", "openai-mcp", "error", 30, 213),
			call(at(24, 9, 0), "departures", "Claude-User", "ok", 400, 120),
			call(at(24, 8, 0), "departures", "Claude-User", "ok", 200, 100),
			// Half past eleven in the evening in Budapest is the day before in UTC.
			call(at(24, 0, 30), "find_stops", "Claude-User", "ok", 100, 1),
			call(at(23, 23, 30), "service_alerts", "acceptance-test", "ok", 100, 500),
			call(at(23, 12, 0), "departures", "Claude-User", "error", 5, 500),
			call(at(23, 8, 5), "departures", "Claude-User", "error", 2000, 20),
			call(at(11, 10, 0), "nearby_stops", "Mozilla", "ok", 100, 40),
		},
		Events: []Line{
			over,
			warn(at(23, 12, 0), "daily limit reached"),
			warn(at(23, 11, 0), "daily limit reached"),
			bkk,
		},
	}
}

func TestCountGroupsLongNumbers(t *testing.T) {
	for n, want := range map[int]string{0: "0", 214: "214", 2000: "2000", 12345: "12\u00a0345", 1234567: "1\u00a0234\u00a0567"} {
		if got := count(n); got != want {
			t.Errorf("count(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestOverviewCountsTodayInBudapest(t *testing.T) {
	v := makeOverview(sample(), at(24, 15, 40), settings.Settings{})
	if v.Used != "214" || v.Limit != "500" || v.Percent != 42 || v.Low {
		t.Errorf("used %s of %s, %d%%, low %t", v.Used, v.Limit, v.Percent, v.Low)
	}
	if v.Headline != "Rendben megy, a mai keret 42%\u2011a fogyott el" {
		t.Errorf("headline = %q", v.Headline)
	}
	if v.Calls != "5" || v.Success != "80%" || v.Failed != "1 hibás volt" {
		t.Errorf("calls %s, success %s, %s", v.Calls, v.Success, v.Failed)
	}
	if v.Median != "0,4 mp" { // of 100, 200, 400 and 900 ms
		t.Errorf("median = %q", v.Median)
	}
	if !strings.Contains(v.Outlook, "kb. 327 ") { // 214 in 15 hours and 40 minutes
		t.Errorf("outlook = %q", v.Outlook)
	}
	if len(v.Alerts) != 1 || !strings.Contains(v.Alerts[0], "14:12\u2011kor") || !strings.Contains(v.Alerts[0], "203.0.113.7, kliens: Python-urllib") {
		t.Errorf("alerts = %q", v.Alerts)
	}
	if v.Paused || v.Version != "0.4.0" {
		t.Errorf("paused %t, version %q", v.Paused, v.Version)
	}

	if len(v.Bars) != 14 {
		t.Fatalf("%d bars", len(v.Bars))
	}
	first, eve, today := v.Bars[0], v.Bars[12], v.Bars[13]
	if first.Day != "dec. 11." || first.N != "40" || first.Class != "bar" {
		t.Errorf("first bar = %+v", first)
	}
	if eve.Text != "dec. 23.: 500 kérés, a keret elfogyott" || eve.Class != "bar full" || eve.Height != "180.0" || eve.Y != "20.0" {
		t.Errorf("bar of the day before = %+v", eve)
	}
	if today.Text != "ma eddig 214 kérés" || today.Class != "bar today" {
		t.Errorf("bar of today = %+v", today)
	}
	if v.LimitY != "20.0" {
		t.Errorf("the limit is drawn at %s", v.LimitY)
	}
}

func TestOverviewHeadlines(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Snapshot)
		want   string
	}{
		{"little left", func(s *Snapshot) { s.Calls[0].Used = 400 }, "Fogytán a mai keret, 80% már elment"},
		{"nothing left", func(s *Snapshot) { s.Calls[0].Used = 500 }, "A mai keret elfogyott"},
		{"paused", func(s *Snapshot) { s.Started.Paused = true }, "A szerver szünetel, a BKK-hoz nem megy kérés"},
		{"no start in the log", func(s *Snapshot) { s.Started = nil }, "Ma eddig 214 kérés ment a BKK-hoz"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			snap := sample()
			test.change(snap)
			if v := makeOverview(snap, at(24, 15, 40), settings.Settings{}); v.Headline != test.want {
				t.Errorf("headline = %q, want %q", v.Headline, test.want)
			}
		})
	}
}

func TestOverviewOfAnEmptyLog(t *testing.T) {
	v := makeOverview(&Snapshot{Complete: true}, at(24, 15, 40), settings.Settings{})
	if v.Used != "0" || v.Limit != "" || v.Calls != "0" || v.Success != "–" || v.Median != "–" || v.Failed != "" || v.LimitY != "" {
		t.Errorf("overview = %+v", v)
	}
	if len(v.Bars) != 14 || v.Bars[13].Height != "0.0" {
		t.Errorf("bars = %+v", v.Bars)
	}
}

func TestTrafficCountsThePeriod(t *testing.T) {
	v := makeTraffic(sample(), at(24, 15, 40), 7)
	if v.Title != "8 hívás 7 nap alatt" {
		t.Errorf("title = %q", v.Title)
	}
	if got := v.Tools[0]; got != (share{Label: "Indulások", N: "5", Width: "100", Percent: "63%"}) {
		t.Errorf("first tool = %+v", got)
	}
	if got := v.Tools[1]; got.Label != "Megállókereső" || got.N != "1" || got.Width != "20" { // ties are in the order of the alphabet
		t.Errorf("second tool = %+v", got)
	}
	var clients []string
	for _, c := range v.Clients {
		clients = append(clients, c.Label+" "+c.N+" "+c.Percent)
	}
	if got := strings.Join(clients, "; "); got != "Claude 6 75%; ChatGPT és dot 1 13%; Saját próba 1 13%" {
		t.Errorf("clients = %q", got)
	}
	// Three calls failed. The log explains two of them.
	var fails []string
	for _, f := range v.Fails {
		fails = append(fails, f.N+" "+f.Label)
	}
	if got := strings.Join(fails, "; "); got != "2 elfogyott a napi keret; 1 a BKK hibát adott vagy nem válaszolt" {
		t.Errorf("fails = %q", got)
	}
	for _, p := range v.Periods {
		if p.Current != (p.Label == "7 nap") {
			t.Errorf("period %+v", p)
		}
	}

	if v := makeTraffic(sample(), at(24, 15, 40), 14); v.Title != "9 hívás 14 nap alatt" || v.Clients[len(v.Clients)-1].Label != "Saját próba" {
		t.Errorf("14 days: %q, %+v", v.Title, v.Clients)
	}
	if v := makeTraffic(&Snapshot{}, at(24, 15, 40), 30); v.Title != "0 hívás 30 nap alatt" || v.Tools != nil || v.Fails != nil {
		t.Errorf("empty log: %+v", v)
	}
}

func TestTrafficFindsQuestionsThatCannotBeAnswered(t *testing.T) {
	snap := sample()
	snap.Events = nil
	v := makeTraffic(snap, at(24, 15, 40), 7)
	if len(v.Fails) != 1 || v.Fails[0].N != "3" || !strings.HasPrefix(v.Fails[0].Label, "megválaszolhatatlan kérdés") {
		t.Errorf("fails = %+v", v.Fails)
	}
}

func TestEventsJoinsLinesOfOneKindAndDay(t *testing.T) {
	v := makeEvents(sample(), at(24, 15, 40), "")
	want := []event{
		{"ma, 14:12", "Figyelmeztetés", "warn", "Egy hálózat elérte a napi hívásszámát: 203.0.113.7. Kliens: Python-urllib."},
		{"dec. 23., 11:00", "Figyelmeztetés", "warn", "Elfogyott a napi BKK-keret. 2 hívás kapott emiatt hibát."},
		{"dec. 23., 08:05", "Hiba", "error", "A BKK hibát adott vagy nem válaszolt. 1 hívás kapott emiatt hibát."},
	}
	if len(v.Rows) != len(want) {
		t.Fatalf("rows = %+v", v.Rows)
	}
	for i, row := range v.Rows {
		if row != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, row, want[i])
		}
	}
	if v := makeEvents(sample(), at(24, 15, 40), "ERROR"); len(v.Rows) != 1 || v.Rows[0].Kind != "Hiba" || !v.Filters[2].Current {
		t.Errorf("errors only: %+v", v)
	}
}

func TestEventsAddUpWhatTheLimitsRefused(t *testing.T) {
	line := func(hour int, minute, day, requests float64) Line {
		l := warn(at(24, hour, 0), "refused by a limit")
		l.OverMinute, l.OverDay, l.Requests = minute, day, requests
		return l
	}
	v := makeEvents(&Snapshot{Events: []Line{line(12, 4, 0, 30), line(11, 1, 2, 0)}}, at(24, 15, 40), "")
	want := "A hívónkénti korlátok miatt elutasítva: 5 hívás (percenkénti), 2 hívás (napi), 30 kérés (percenkénti)."
	if len(v.Rows) != 1 || v.Rows[0].Text != want {
		t.Errorf("rows = %+v, want %q", v.Rows, want)
	}
}

func TestEveryKindOfLineHasItsText(t *testing.T) {
	for _, msg := range []string{"caller over the daily limit", "daily limit reached", "too many requests", "BKK API error", "internal error",
		"crash", "refused by a limit", "shared limit reached", "the count of the day wasn't kept", "website refused", "stopped", "the settings can't be read"} {
		if text := eventText(Line{Msg: msg}, 3); strings.HasPrefix(text, "Más bejegyzés") {
			t.Errorf("%q has no text of its own", msg)
		}
	}
	if text := eventText(Line{Msg: strings.Repeat("x", 200)}, 1); len(text) > 140 {
		t.Errorf("an unknown line isn't cut: %d bytes", len(text))
	}
}

func TestAnAssistantOverItsSharedLimitIsShown(t *testing.T) {
	snap := sample()
	over := warn(at(24, 15, 10), "shared limit reached")
	over.Assistant = "Claude"
	snap.Events = append([]Line{over}, snap.Events...)
	v := makeOverview(snap, at(24, 15, 40), settings.Settings{})
	if len(v.Alerts) != 2 || !strings.Contains(v.Alerts[0], "Claude") || !strings.Contains(v.Alerts[0], "15:10") {
		t.Errorf("alerts = %q", v.Alerts)
	}
	if rows := makeEvents(snap, at(24, 15, 40), "").Rows; !strings.Contains(rows[0].Text, "Claude felhasználóinak közös napi hívásszáma") {
		t.Errorf("the event is %q", rows[0].Text)
	}
}

func TestReasonsAreToldApart(t *testing.T) {
	why := func(c Line, why string) Line { c.Why = why; return c }
	snap := sample()
	snap.Calls = append([]Line{
		why(call(at(24, 15, 30), "departures", "Claude-User", "error", 5, 214), "no_stop"),
		why(call(at(24, 15, 20), "plan_trip", "Claude-User", "error", 5, 214), "time_passed"),
		why(call(at(24, 15, 10), "find_stops", "Claude-User", "ok", 5, 214), "no_stop"),
		why(call(at(24, 15, 5), "plan_trip", "Claude-User", "ok", 5, 214), "no_trip"),
		why(call(at(24, 15, 4), "plan_trip", "Claude-User", "ok", 5, 214), "no_trip"),
	}, snap.Calls...)
	list := func(shares []share) string {
		var all []string
		for _, s := range shares {
			all = append(all, s.N+" "+s.Label)
		}
		return strings.Join(all, "; ")
	}
	v := makeTraffic(snap, at(24, 15, 40), 7)
	if got := list(v.Fails); got != "2 elfogyott a napi keret; 1 a BKK hibát adott vagy nem válaszolt; 1 nincs ilyen megálló; 1 elmúlt időpont" {
		t.Errorf("fails = %q", got)
	}
	if got := list(v.Empty); got != "1 nincs ilyen megálló; 2 nincs útvonal" {
		t.Errorf("empty = %q", got)
	}
	if v := makeOverview(snap, at(24, 15, 40), settings.Settings{}); v.Failed != "3 hibás volt, 3 találat nélkül" {
		t.Errorf("overview = %q", v.Failed)
	}
}

func TestPeopleHaveARangeAfterARestart(t *testing.T) {
	people := func(day string, n float64) Line {
		return Line{Msg: "people of the day", Day: day, People: n}
	}
	snap := sample()
	snap.People = []Line{
		people("2026-12-24", 1), people("2026-12-23", 4), people("2026-12-23", 7), people("2026-12-22", 3),
		people("2026-12-01", 9), people("odd", 5),
	}
	v := makeTraffic(snap, at(24, 15, 40), 7)
	want := []share{{Label: "ma", N: "1"}, {Label: "dec. 23.", N: "7–11"}, {Label: "dec. 22.", N: "3"}}
	if !slices.Equal(v.People, want) {
		t.Errorf("people = %+v, want %+v", v.People, want)
	}
}
