package transit_test

import (
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
	"github.com/Triphace/bp-tranzit-mcp/internal/futartest"
	"github.com/Triphace/bp-tranzit-mcp/internal/transit"
)

const station = "BKK_CSF00001"

type fixture struct {
	*transit.Service
	api *futartest.Server
	now time.Time
}

func budapest(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{api: futartest.New(t), now: futartest.Now}
	client := futar.New(futar.Options{BaseURL: f.api.URL, APIKey: futartest.Key})
	f.Service = transit.New(client, budapest(t), func() time.Time { return f.now })
	return f
}

func wantInputError(t *testing.T, err error, part string) {
	t.Helper()
	if !transit.IsInputError(err) || !strings.Contains(err.Error(), part) {
		t.Errorf("error = %v, want an input error with %q", err, part)
	}
}

func TestFindStops(t *testing.T) {
	f := setup(t)
	r, err := f.FindStops(t.Context(), "  Széll  Kálmán tér ", 0)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range r.Stops {
		ids = append(ids, s.ID)
	}
	// The exact name comes first, and the station before its platforms. A stop
	// missing from the references is left out.
	if want := []string{"BKK_CSF00001", "BKK_F00001", "BKK_F00003"}; !slices.Equal(ids, want) {
		t.Errorf("ids = %v, want %v", ids, want)
	}
	if s := r.Stops[0]; s.Kind != "station" || !slices.Equal(s.Lines, []string{"4", "6", "16", "M2"}) {
		t.Errorf("station = %+v", s)
	}
	if r.AsOf != "2026-12-23T12:00+01:00" || r.Attribution != "Adatok forrása: BKK Zrt., CC BY 4.0" {
		t.Errorf("meta = %+v", r.Meta)
	}

	if _, err := f.FindStops(t.Context(), "SZÉLL KÁLMÁN TÉR", 1); err != nil {
		t.Fatal(err)
	}
	if n := len(f.api.Requests()); n != 1 {
		t.Errorf("%d requests for the same name, want 1", n)
	}
}

func TestFindStopsFindsNothing(t *testing.T) {
	f := setup(t)
	f.api.Answer("search", "search_empty")
	r, err := f.FindStops(t.Context(), "xyz", 5)
	if err != nil {
		t.Fatal(err)
	}
	if r.Stops == nil || len(r.Stops) != 0 || !strings.Contains(r.Note, "xyz") {
		t.Errorf("result = %+v", r)
	}
	_, err = f.FindStops(t.Context(), " ", 5)
	wantInputError(t, err, "query")
	_, err = f.FindStops(t.Context(), strings.Repeat("x", 121), 5)
	wantInputError(t, err, "too long")
}

func TestNearbyStops(t *testing.T) {
	f := setup(t)
	r, err := f.NearbyStops(t.Context(), 47.50741, 19.02411, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Stops) != 2 {
		t.Fatalf("stops = %+v, want 2: platforms merged, the far one left out", r.Stops)
	}
	s := r.Stops[0]
	if s.ID != station || s.Kind != "station" || s.Distance > 5 || !slices.Equal(s.Lines, []string{"4", "6", "16"}) {
		t.Errorf("nearest = %+v", s)
	}
	if s := r.Stops[1]; s.Name != "Dékán utca" || s.Distance < 180 || s.Distance > 200 {
		t.Errorf("second = %+v", s)
	}
	// Someone down the street gets the same answer without a request. The one
	// request was for the rounded position, and wide enough for both.
	if _, err := f.NearbyStops(t.Context(), 47.50701, 19.02449, 300, 3); err != nil {
		t.Fatal(err)
	}
	if n := len(f.api.Requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	if p := f.api.Last("stops-for-location"); p.Get("lat") != "47.507000" || p.Get("lon") != "19.024000" || p.Get("radius") != "370" {
		t.Errorf("request = %v", p)
	}
	_, err = f.NearbyStops(t.Context(), 19.02, 47.5, 0, 0)
	wantInputError(t, err, "latitude first")
}

// Stops are kept for a day. The time of fetching would tell a caller when
// someone else asked about the same name or place.
func TestStopsDontTellWhenTheyWereFetched(t *testing.T) {
	f := setup(t)
	ask := func() (found, near *transit.StopsResult) {
		t.Helper()
		found, err := f.FindStops(t.Context(), "Széll Kálmán tér", 0)
		if err != nil {
			t.Fatal(err)
		}
		near, err = f.NearbyStops(t.Context(), 47.5074, 19.0241, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		return found, near
	}
	ask()
	f.now = f.now.Add(3 * time.Hour)
	found, near := ask()
	if n := len(f.api.Requests()); n != 2 {
		t.Fatalf("%d requests, want 2: the second answers come from memory", n)
	}
	if want := "2026-12-23T15:00+01:00"; found.AsOf != want || near.AsOf != want {
		t.Errorf("as_of = %s and %s, want %s", found.AsOf, near.AsOf, want)
	}
}

func TestDepartures(t *testing.T) {
	f := setup(t)
	r, err := f.Departures(t.Context(), transit.DeparturesQuery{Stop: "Széll Kálmán tér"})
	if err != nil {
		t.Fatal(err)
	}
	// The platforms of the station aren't other matches.
	if o := r.OtherMatches; r.Stop.ID != station || len(o) != 1 || o[0].ID != "BKK_F00003" || o[0].Name != "Széll Kálmán utca" || !slices.Equal(o[0].Lines, []string{"16"}) {
		t.Errorf("stop = %+v, others = %+v", r.Stop, o)
	}
	type row struct {
		line, expected string
		in             int
		live, vague    bool
	}
	var got []row
	for _, d := range r.Departures {
		got = append(got, row{d.Line, d.Expected[11:16], *d.InMinutes, d.Live, d.Uncertain})
	}
	// Left out: one that has left, one that ends here, one without a departure
	// time, and one after the end of the board. The cancelled one is apart.
	want := []row{
		{"4", "12:02", 2, true, false},
		{"6", "12:04", 4, true, false},
		{"4", "12:07", 7, true, true},
		{"16", "12:15", 15, false, false},
	}
	if !slices.Equal(got, want) {
		t.Errorf("departures = %v\nwant %v", got, want)
	}
	if c := r.Cancelled; len(c) != 1 || c[0].Line != "16" || c[0].Expected[11:16] != "12:05" || !c[0].Cancelled {
		t.Errorf("cancelled = %+v", c)
	}
	// The delay is the difference of the two times as they are shown, here
	// 12:02 and 12:04, although the tram is 170 seconds late.
	d := r.Departures[1]
	if d.Scheduled != "2026-12-23T12:02+01:00" || *d.Delay != 2 || d.Type != "tram" || d.Platform != "1" || !d.Accessible || !d.Booking {
		t.Errorf("tram 6 = %+v", d)
	}
	if early := r.Departures[0]; early.Scheduled[11:16] != "12:03" || *early.Delay != -1 {
		t.Errorf("early tram = %+v", early)
	}
	if h := r.Departures[2].Headsign; h != "Újbuda-központ M" {
		t.Errorf("headsign = %q, want that of the trip", h)
	}
	if r.Departures[3].Delay != nil || r.Departures[3].Booking {
		t.Errorf("bus = %+v", r.Departures[3])
	}
}

func TestCancelledDeparturesTakeNoPlace(t *testing.T) {
	f := setup(t)
	r, err := f.Departures(t.Context(), transit.DeparturesQuery{Stop: station, Line: "16", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Departures) != 1 || r.Departures[0].Expected[11:16] != "12:15" || len(r.Cancelled) != 1 || r.More || r.Note != "" {
		t.Errorf("result = %+v, want the bus at 12:15 and the cancelled one apart", r)
	}
	r, err = f.Departures(t.Context(), transit.DeparturesQuery{Stop: station, Line: "16", Minutes: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Departures) != 0 || len(r.Cancelled) != 1 || !strings.Contains(r.Note, "cancelled") {
		t.Errorf("result = %+v, want only the cancelled one, with a note", r)
	}
}

func TestDeparturesThatHaveLeft(t *testing.T) {
	f := setup(t)
	first := func(q transit.DeparturesQuery) transit.Departure {
		t.Helper()
		r, err := f.Departures(t.Context(), q)
		if err != nil || len(r.Departures) == 0 {
			t.Fatalf("result = %+v, %v", r, err)
		}
		return r.Departures[0]
	}
	// The tram is expected at 12:02:30.
	tram4 := transit.DeparturesQuery{Stop: station, Line: "4"}
	f.now = f.now.Add(2*time.Minute + 20*time.Second)
	if d := first(tram4); d.Expected[11:16] != "12:02" || *d.InMinutes != 0 {
		t.Errorf("ten seconds before it leaves: %+v", d)
	}
	f.now = f.now.Add(20 * time.Second)
	if d := first(tram4); d.Expected[11:16] != "12:07" || !d.Uncertain {
		t.Errorf("ten seconds after it left: %+v", d)
	}
	if n := len(f.api.Requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	// A board for an earlier time shows it, but doesn't count the minutes.
	f.now = futartest.Now.Add(10 * time.Minute)
	if d := first(transit.DeparturesQuery{Stop: station, Line: "6", Time: "12:00"}); d.Expected[11:16] != "12:04" || d.InMinutes != nil {
		t.Errorf("at 12:10, from 12:00: %+v", d)
	}
}

func TestBoardForATimeIsAsFreshAsAnyOther(t *testing.T) {
	f := setup(t)
	q := transit.DeparturesQuery{Stop: station, Time: "12:01"}
	for range 2 {
		if _, err := f.Departures(t.Context(), q); err != nil {
			t.Fatal(err)
		}
		f.now = f.now.Add(31 * time.Second)
	}
	if n := len(f.api.Requests()); n != 2 {
		t.Errorf("%d requests in a minute, want 2", n)
	}
}

func TestDeparturesAreCounted(t *testing.T) {
	f := setup(t)
	q := transit.DeparturesQuery{Stop: station, Limit: 2}
	r, err := f.Departures(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Departures) != 2 || !r.More || r.Stop.Name != "Széll Kálmán tér M" {
		t.Errorf("result = %+v", r)
	}

	// The board is shared for 30 seconds, but the minutes are counted from now.
	f.now = f.now.Add(25 * time.Second)
	if r, err = f.Departures(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if m := *r.Departures[1].InMinutes; m != 4 {
		t.Errorf("in_minutes = %d", m)
	}
	f.now = f.now.Add(4 * time.Second)
	q.Minutes, q.Line = 20, "6"
	if r, err = f.Departures(t.Context(), q); err != nil || len(r.Departures) != 1 {
		t.Errorf("line 6 = %+v, %v", r, err)
	}
	if n := len(f.api.Requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	f.now = f.now.Add(time.Second)
	if _, err = f.Departures(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if n := len(f.api.Requests()); n != 2 {
		t.Errorf("%d requests after 30 seconds, want 2", n)
	}
}

func TestDeparturesAtATime(t *testing.T) {
	f := setup(t)
	r, err := f.Departures(t.Context(), transit.DeparturesQuery{Stop: station, Time: "12:05", Minutes: 60})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.api.Last("arrivals-and-departures-for-stop").Get("time"); got != "1798023900" {
		t.Errorf("time = %s", got)
	}
	if len(r.Departures) != 3 || len(r.Cancelled) != 1 {
		t.Errorf("from 12:05: %+v and cancelled %+v, want 3 and 1", r.Departures, r.Cancelled)
	}
	_, err = f.Departures(t.Context(), transit.DeparturesQuery{Stop: station, Time: "noon"})
	wantInputError(t, err, "time must look like")
	for _, far := range []string{"2027-02-22T12:01", "9999-01-01T00:00"} {
		_, err = f.Departures(t.Context(), transit.DeparturesQuery{Stop: station, Time: far})
		wantInputError(t, err, "60 days ahead")
	}
	_, err = f.Departures(t.Context(), transit.DeparturesQuery{Stop: station, Line: strings.Repeat("4", 21)})
	wantInputError(t, err, "line is too long")
	if n := len(f.api.Requests()); n != 1 {
		t.Errorf("%d requests, want none for the mistakes", n-1)
	}
}

func TestATimeWithoutADateIsTheNextOne(t *testing.T) {
	f := setup(t)
	for _, c := range []struct{ now, ask, want string }{
		{"2026-12-23T21:00", "08:30", "2026-12-24 08:30"},
		{"2026-12-23T21:00", "22:15", "2026-12-23 22:15"},
		{"2026-12-23T23:50", "00:10", "2026-12-24 00:10"},
		{"2026-12-31T21:00", "08:30", "2027-01-01 08:30"},
		// The night in which the clocks go forward has 23 hours.
		{"2027-03-27T21:00", "08:30", "2027-03-28 08:30"},
		// A time that has only just passed means now.
		{"2026-12-23T08:40", "08:30", "2026-12-23 08:30"},
		{"2026-12-23T08:41", "08:30", "2026-12-24 08:30"},
		{"2026-12-23T08:40", "2026-12-23T08:30", "2026-12-23 08:30"},
	} {
		now, err := time.ParseInLocation("2006-01-02T15:04", c.now, budapest(t))
		if err != nil {
			t.Fatal(err)
		}
		f.now = now
		if _, err := f.PlanTrip(t.Context(), transit.TripQuery{From: station, To: "47.4862,19.0703", Time: c.ask}); err != nil {
			t.Fatal(err)
		}
		p := f.api.Last("plan-trip")
		if got := p.Get("date") + " " + p.Get("time"); got != c.want {
			t.Errorf("%s asked at %s is %s, want %s", c.ask, c.now, got, c.want)
		}
	}
}

// An assistant that gets the date wrong must not offer a tram that has left.
func TestATimeThatHasPassedIsRefused(t *testing.T) {
	f := setup(t)
	for _, past := range []string{"2026-12-23T11:49", "2026-12-23T10:49:59Z", "2026-12-22T12:00", "0001-01-01T00:01"} {
		_, err := f.Departures(t.Context(), transit.DeparturesQuery{Stop: station, Time: past})
		wantInputError(t, err, "it is now 2026-12-23T12:00+01:00")
		_, err = f.PlanTrip(t.Context(), transit.TripQuery{From: station, To: "47.4862,19.0703", Time: past, ArriveBy: true})
		wantInputError(t, err, "time has passed")
	}
	if n := len(f.api.Requests()); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
}

func TestFullBoardsSayWhereTheyEnd(t *testing.T) {
	f := setup(t)
	for _, c := range []struct {
		line        string
		limit       int
		ends, wants string
	}{
		{"", 2, "12:04", "ask for one line"},
		{"4", 1, "12:02", "from a later time"},
	} {
		r, err := f.Departures(t.Context(), transit.DeparturesQuery{Stop: station, Line: c.line, Limit: c.limit})
		if err != nil {
			t.Fatal(err)
		}
		if !r.More || !strings.Contains(r.Note, "full at 2026-12-23T"+c.ends) || !strings.Contains(r.Note, "30 minutes") || !strings.Contains(r.Note, c.wants) {
			t.Errorf("line %q: more = %v, note = %q", c.line, r.More, r.Note)
		}
	}
	r, err := f.Departures(t.Context(), transit.DeparturesQuery{Stop: station})
	if err != nil {
		t.Fatal(err)
	}
	if r.More || r.Note != "" {
		t.Errorf("a list that isn't full: more = %v, note = %q", r.More, r.Note)
	}
}

func TestEmptyBoardsSayWhy(t *testing.T) {
	f := setup(t)
	for line, want := range map[string]string{
		"47": "Lines here: 4, 6, 16, M2",
		"m2": "no departure in these 30 minutes",
	} {
		r, err := f.Departures(t.Context(), transit.DeparturesQuery{Stop: station, Line: line})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Departures) != 0 || !strings.Contains(r.Note, want) {
			t.Errorf("line %s: note = %q, want %q", line, r.Note, want)
		}
	}
	f.api.Answer("search", "search_empty")
	_, err := f.Departures(t.Context(), transit.DeparturesQuery{Stop: "xyz"})
	wantInputError(t, err, "no stop matches")
	f.api.Answer("arrivals-and-departures-for-stop", "plan_not_found")
	_, err = f.Departures(t.Context(), transit.DeparturesQuery{Stop: "BKK_NOPE"})
	wantInputError(t, err, "BKK_NOPE")
}

func TestPlanTrip(t *testing.T) {
	f := setup(t)
	r, err := f.PlanTrip(t.Context(), transit.TripQuery{From: "Széll Kálmán tér", To: "47.4862, 19.0703", Time: "2026-12-24T08:30", ArriveBy: true})
	if err != nil {
		t.Fatal(err)
	}
	p := f.api.Last("plan-trip")
	for k, want := range map[string]string{
		"fromPlace": "47.507200,19.024300", "toPlace": "47.486200,19.070300",
		"date": "2026-12-24", "time": "08:30", "arriveBy": "true", "numItineraries": "5",
	} {
		if got := p.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if r.From != "Széll Kálmán tér M" || len(r.Trips) != 2 {
		t.Fatalf("result = %+v", r)
	}
	trip := r.Trips[0]
	if trip.Minutes != 25 || trip.Transfers != 1 || trip.Walk != 413 || len(trip.Legs) != 4 {
		t.Fatalf("trip = %+v", trip)
	}
	walk := trip.Legs[0] // two walks in a row became one
	if walk.From != "Széll Kálmán tér M" || walk.To != "Széll Kálmán tér M" || walk.Minutes != 3 || walk.Metres != 180 {
		t.Errorf("walk = %+v", walk)
	}
	if ride := trip.Legs[2]; ride.Line != "6" || !ride.Live || *ride.Delay != 2 || ride.Depart != "2026-12-23T12:14+01:00" {
		t.Errorf("ride = %+v", ride)
	}
	if trip.Legs[1].Delay != nil {
		t.Error("a ride without live data has a delay")
	}
	if last := trip.Legs[3]; last.To != "47.4862, 19.0703" {
		t.Errorf("last leg = %+v", last)
	}
}

// At the end a station is meant as a whole: getting off there is arriving.
func TestTripsEndAtTheStation(t *testing.T) {
	const position, id = "47.507200,19.024300", "BKK:CSF00001"
	for name, c := range map[string]struct {
		q        transit.TripQuery
		from, to string
	}{
		"to a station":              {transit.TripQuery{From: "47.4862,19.0703", To: "Széll Kálmán tér"}, "47.486200,19.070300", id},
		"to arrive by a time":       {transit.TripQuery{From: "47.4862,19.0703", To: "Széll Kálmán tér", Time: "2026-12-24T08:30", ArriveBy: true}, "47.486200,19.070300", id},
		"from a station":            {transit.TripQuery{From: "Széll Kálmán tér", To: "47.4862,19.0703"}, position, "47.486200,19.070300"},
		"to a station, wheelchair":  {transit.TripQuery{From: "47.4862,19.0703", To: "Széll Kálmán tér", Wheelchair: true}, "47.486200,19.070300", position},
		"to a position in the same": {transit.TripQuery{From: "47.4862,19.0703", To: "47.5072,19.0243"}, "47.486200,19.070300", position},
	} {
		f := setup(t)
		r, err := f.PlanTrip(t.Context(), c.q)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !slices.ContainsFunc(f.api.Requests(), func(r futartest.Request) bool {
			return r.Endpoint == "plan-trip" && r.Params.Get("fromPlace") == c.from && r.Params.Get("toPlace") == c.to
		}) {
			t.Errorf("%s: requests = %+v, want one from %q to %q", name, f.api.Requests(), c.from, c.to)
		}
		if c.to == id && r.To != "Széll Kálmán tér M" {
			t.Errorf("%s: the destination is called %q", name, r.To)
		}
	}

	f := setup(t)
	for _, to := range []string{"Széll Kálmán tér", "BKK_CSF00001"} {
		_, err := f.PlanTrip(t.Context(), transit.TripQuery{From: "Széll Kálmán tér", To: to})
		wantInputError(t, err, "same place")
	}
}

// Someone who is already at the stop catches what the others are too late for.
func TestTripsForSomeoneAtTheStop(t *testing.T) {
	const id = "BKK:CSF00001"
	plans := func(f *fixture) (from []string) {
		for _, r := range f.api.Requests() {
			if r.Endpoint == "plan-trip" {
				from = append(from, r.Params.Get("fromPlace"))
			}
		}
		return from
	}
	f := setup(t)
	f.api.AnswerFrom(id, "plan_at_the_stop")
	q := transit.TripQuery{From: "Széll Kálmán tér", To: "47.4862,19.0703", Max: 2}
	r, err := f.PlanTrip(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	// Line 5 has left, and line 16 arrives later than line 21.
	if len(r.Trips) != 2 || !r.Trips[0].AtStop || r.Trips[0].Legs[0].Line != "21" || r.Trips[1].AtStop || r.Trips[1].Legs[0].Mode != "walk" {
		t.Fatalf("trips = %+v", r.Trips)
	}
	if s := r.Trips[0]; !strings.Contains(s.Text, "\n⏱️ **A busz 2 perc múlva indul**\n") || !strings.Contains(s.Summary, "(a busz 2 perc múlva indul)") {
		t.Errorf("text = %q, summary = %q", s.Text, s.Summary)
	}

	// It is no use when it leaves long after the time, or arrives no earlier.
	for name, change := range map[string][]string{
		"later":      {`"startTime": 1798023720000`, `"startTime": 1798024260000`, `"startTime": 1798023660000`, `"startTime": 1798024260000`},
		"no earlier": {`"endTime": 1798024500000`, `"endTime": 1798025220000`, `"endTime": 1798024800000`, `"endTime": 1798025220000`},
	} {
		f := setup(t)
		f.api.AnswerFrom(id, "plan_at_the_stop")
		f.api.Replace(change...)
		if r, err := f.PlanTrip(t.Context(), q); err != nil || len(r.Trips) == 0 || r.Trips[0].AtStop {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}

	// Without the second answer the first is still good.
	f = setup(t)
	f.api.AnswerFrom(id, "plan_system_error")
	if r, err := f.PlanTrip(t.Context(), q); err != nil || len(r.Trips) != 2 || r.Trips[0].AtStop {
		t.Errorf("without the second answer: %+v, %v", r, err)
	}

	// Where it can't help, BKK gets one request.
	for name, q := range map[string]transit.TripQuery{
		"one option":  {From: q.From, To: q.To, Max: 1},
		"to arrive":   {From: q.From, To: q.To, Time: "13:00", ArriveBy: true},
		"by position": {From: "47.5072,19.0243", To: q.To},
		"by ID":       {From: "BKK_CSF00001", To: q.To},
	} {
		f := setup(t)
		if _, err := f.PlanTrip(t.Context(), q); err != nil || len(plans(f)) != 1 {
			t.Errorf("%s: %v, %v", name, plans(f), err)
		}
	}
}

// The planner counts back from the time to arrive, also into the past. A ride that
// has left is no way to get there.
func TestTripsToArriveByATimeHaveNotLeft(t *testing.T) {
	const none = "Ahhoz a járathoz nem volt élő adat, ezért ha szerinted késhet, nézd meg a BudapestGO-ban is."
	at := func(hour, minute int) time.Time { return time.Date(2026, 12, 23, hour, minute, 30, 0, budapest(t)) }
	live := []string{`"realTime": false`, `"realTime": true`}
	for name, c := range map[string]struct {
		now       time.Time
		by, lang  string
		then      string // what the planner has from now on
		replace   []string
		message   string
		first     string // the line of the first ride
		trips     int
		questions int // to the planner
	}{
		"still there": {now: at(12, 5), by: "12:35", first: "M2", trips: 2, questions: 1},
		"all have left": {now: at(12, 6), by: "12:35", then: "plan_later", first: "16", trips: 1, questions: 2,
			message: "A menetrend szerint 12:35-re már nem érsz oda: a járat, amellyel odaértél volna, 12:05-kor elment. A következővel 12:20-kor indulsz, és 12:40-re érsz oda. " + none},
		"by live data": {now: at(12, 6), by: "12:30", then: "plan_later", replace: live, first: "16", trips: 1, questions: 2,
			message: "12:30-ra már nem érsz oda: a járat, amellyel odaértél volna, 12:05-kor elment. A következővel 12:20-kor indulsz, és 12:40-re érsz oda."},
		"in English": {now: at(12, 6), by: "12:35", lang: "en", then: "plan_later", first: "16", trips: 1, questions: 2,
			message: "By the timetable you can't get there by 12:35 any more: the ride that would have got you there left at 12:05. With the next one you leave at 12:20 and get there at 12:40. There was no live data for that ride, so if you think that it may be late, check BudapestGO too."},
		"nothing later": {now: at(12, 6), by: "12:35", then: "plan_not_found", questions: 2,
			message: "A menetrend szerint 12:35-re már nem érsz oda: a járat, amellyel odaértél volna, 12:05-kor elment. Későbbi utat most nem találtam. " + none},
		// What gets there in time needs no message.
		"another one is in time": {now: at(12, 6), by: "12:40", then: "plan_later", first: "16", trips: 1, questions: 2},
	} {
		f := setup(t)
		f.now = c.now
		f.api.AnswerArriveBy("plan")
		f.api.Answer("plan-trip", c.then)
		f.api.Replace(c.replace...)
		r, err := f.PlanTrip(t.Context(), transit.TripQuery{From: "Széll Kálmán tér", To: "47.4862,19.0703", Time: c.by, ArriveBy: true, Language: c.lang})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r.Message != c.message || len(r.Trips) != c.trips {
			t.Errorf("%s: %d trips with the message %q, want %d with %q", name, len(r.Trips), r.Message, c.trips, c.message)
		}
		if c.trips > 0 {
			if i := slices.IndexFunc(r.Trips[0].Legs, func(l transit.TripLeg) bool { return l.Line != "" }); r.Trips[0].Legs[i].Line != c.first {
				t.Errorf("%s: the first ride is %+v, want line %s", name, r.Trips[0].Legs[i], c.first)
			}
		}
		n := 0
		for _, r := range f.api.Requests() {
			n += len(r.Params["fromPlace"])
		}
		if n != c.questions {
			t.Errorf("%s: %d questions to the planner, want %d", name, n, c.questions)
		}
		if p := f.api.Last("plan-trip"); c.questions == 2 && (p.Get("arriveBy") == "true" || p.Get("time") != "12:06") {
			t.Errorf("%s: the second question is %v", name, p)
		}
	}
	// Without an answer to the second question, nobody knows what leaves next.
	f := setup(t)
	f.now = at(12, 6)
	f.api.AnswerArriveBy("plan")
	f.api.Answer("plan-trip", "plan_system_error")
	if r, err := f.PlanTrip(t.Context(), transit.TripQuery{From: "47.5,19.0", To: "47.6,19.1", Time: "12:35", ArriveBy: true}); err == nil {
		t.Errorf("without the second answer: %+v", r)
	}
}

func TestRideKeepsTheNamesOfItsStops(t *testing.T) {
	f := setup(t)
	f.api.Answer("plan-trip", "plan_ride_only")
	r, err := f.PlanTrip(t.Context(), transit.TripQuery{From: "47.5085,19.0260", To: "47.4945,19.0600"})
	if err != nil {
		t.Fatal(err)
	}
	if leg := r.Trips[0].Legs[0]; r.From != "47.5085,19.0260" || leg.From != "Dékán utca" || leg.To != "Astoria M" || !leg.Booking {
		t.Errorf("from %q, leg = %+v", r.From, leg)
	}
}

func TestStopsWithTheSameName(t *testing.T) {
	f := setup(t)
	f.api.Answer("search", "search_same_name")
	const name, first, second = "Kossuth Lajos utca", "BKK_CSF00010", "BKK_CSF00020"
	r, err := f.Departures(t.Context(), transit.DeparturesQuery{Stop: name})
	if err != nil {
		t.Fatal(err)
	}
	// The other station with this name is offered, by its id and lines.
	o := r.OtherMatches
	if r.Stop.ID != first || len(o) != 2 || o[0].ID != second || o[0].Name != name || !slices.Equal(o[0].Lines, []string{"16"}) || o[1].ID != "BKK_F00030" {
		t.Errorf("stop = %+v, others = %+v", r.Stop, o)
	}
	// A line tells which of them is meant.
	r, err = f.Departures(t.Context(), transit.DeparturesQuery{Stop: name, Line: "16"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Stop.ID != second || r.OtherMatches[0].ID != first || f.api.Last("arrivals-and-departures-for-stop").Get("stopId") != second {
		t.Errorf("with line 16: stop = %+v, others = %+v", r.Stop, r.OtherMatches)
	}
	// A line that serves none of them changes nothing.
	if r, _ = f.Departures(t.Context(), transit.DeparturesQuery{Stop: name, Line: "6"}); r.Stop.ID != first {
		t.Errorf("with line 6: stop = %+v", r.Stop)
	}

	f.api.Answer("stops-for-location", "stops_near_same_name")
	near, err := f.NearbyStops(t.Context(), 47.5074, 19.0241, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if s := near.Stops; len(s) != 2 || s[0].ID != "BKK_CSF00011" || !slices.Equal(s[0].Lines, []string{"4", "6"}) || s[1].ID != "BKK_CSF00021" || !slices.Equal(s[1].Lines, []string{"16"}) {
		t.Errorf("nearby = %+v, want two stations that keep their own lines", s)
	}
}

func TestAnswerWithoutDataIsNotAnEmptyResult(t *testing.T) {
	for _, file := range []string{"null_data", "empty_data"} {
		f := setup(t)
		for _, endpoint := range []string{"search", "stops-for-location", "arrivals-and-departures-for-stop", "plan-trip", "alert-search"} {
			f.api.Answer(endpoint, file)
		}
		_, err := f.FindStops(t.Context(), "Széll Kálmán tér", 0)
		if !futar.IsKind(err, futar.KindBadResponse) {
			t.Errorf("%s: find_stops gave %v", file, err)
		}
		if _, err = f.NearbyStops(t.Context(), 47.5074, 19.0241, 0, 0); !futar.IsKind(err, futar.KindBadResponse) {
			t.Errorf("%s: nearby_stops gave %v", file, err)
		}
		if _, err = f.Departures(t.Context(), transit.DeparturesQuery{Stop: station}); !futar.IsKind(err, futar.KindBadResponse) {
			t.Errorf("%s: departures gave %v", file, err)
		}
		if _, err = f.PlanTrip(t.Context(), transit.TripQuery{From: "47.5,19.0", To: "47.6,19.1"}); !futar.IsKind(err, futar.KindBadResponse) {
			t.Errorf("%s: plan_trip gave %v", file, err)
		}
		if _, err = f.ServiceAlerts(t.Context(), transit.AlertsQuery{}); !futar.IsKind(err, futar.KindBadResponse) {
			t.Errorf("%s: service_alerts gave %v", file, err)
		}
		// It isn't kept as "no such stop" for a day: the next question is sent.
		f.api.Answer("search", "search")
		if r, err := f.FindStops(t.Context(), "Széll Kálmán tér", 0); err != nil || len(r.Stops) == 0 {
			t.Errorf("%s: after a good answer, find_stops gave %+v, %v", file, r, err)
		}
	}
}

func TestPlanTripWithIDs(t *testing.T) {
	f := setup(t)
	if _, err := f.PlanTrip(t.Context(), transit.TripQuery{From: "BKK_CSF00001", To: "BKK_F_02", Max: 1}); err != nil {
		t.Fatal(err)
	}
	p := f.api.Last("plan-trip")
	if p.Get("fromPlace") != "BKK:CSF00001" || p.Get("toPlace") != "BKK:F_02" || p.Get("date") != "2026-12-23" || p.Get("time") != "12:00" {
		t.Errorf("params = %v", p)
	}
}

func TestPlanTripNamesTheStopsBehindIDs(t *testing.T) {
	f := setup(t)
	f.api.Answer("plan-trip", "plan_with_ids")
	r, err := f.PlanTrip(t.Context(), transit.TripQuery{From: "BKK_CSF00001", To: "BKK_F_02"})
	if err != nil {
		t.Fatal(err)
	}
	legs := r.Trips[0].Legs
	if r.From != "Széll Kálmán tér M" || r.To != "Klinikák M" || legs[0].From != r.From || legs[len(legs)-1].To != r.To {
		t.Errorf("from %q to %q, legs = %+v", r.From, r.To, legs)
	}
	// What the caller wrote as a name or a position stays.
	if r, err = f.PlanTrip(t.Context(), transit.TripQuery{From: "47.5,19.0", To: "BKK_F_02"}); err != nil || r.From != "47.5,19.0" {
		t.Errorf("from = %+v, %v", r, err)
	}
	// The planner doesn't always know the name.
	f.api.Answer("plan-trip", "plan")
	if r, err = f.PlanTrip(t.Context(), transit.TripQuery{From: "BKK_CSF00001", To: "BKK_F_02"}); err != nil || r.From != "BKK_CSF00001" || r.To != "BKK_F_02" {
		t.Errorf("result = %+v, %v", r, err)
	}
}

func TestLongWalksAreLeftOut(t *testing.T) {
	f := setup(t)
	f.api.Answer("plan-trip", "plan_with_ids")
	q := transit.TripQuery{From: "47.5,19.0", To: "47.6,19.1"}
	r, err := f.PlanTrip(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Trips) != 1 || len(r.Trips[0].Legs) < 2 {
		t.Errorf("trips = %+v, want only the one with rides", r.Trips)
	}
	// Without a ride, the walk is all there is.
	f.api.Replace(`"SUBWAY"`, `"WALK"`, `"TRAM"`, `"WALK"`)
	if r, err = f.PlanTrip(t.Context(), q); err != nil || len(r.Trips) == 0 {
		t.Errorf("only walks gave %+v, %v", r, err)
	}
}

func TestRidesTellTheirColourAndAlerts(t *testing.T) {
	f := setup(t)
	q := transit.TripQuery{From: "47.5,19.0", To: "47.6,19.1"}
	r, err := f.PlanTrip(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	legs := r.Trips[0].Legs
	if legs[0].Color != "" || legs[1].Color != "E41F18" || legs[1].Alerts != nil || legs[2].Color != "FFD800" {
		t.Errorf("legs = %+v", legs)
	}
	// Only the alert that holds during the ride is told.
	want := []transit.TripAlert{{Title: "megállóáthelyezés", Details: "A 6-os villamos máshol áll meg."}}
	if !slices.Equal(legs[2].Alerts, want) {
		t.Errorf("alerts = %+v, want %+v", legs[2].Alerts, want)
	}
	q.Language = "en"
	if r, err = f.PlanTrip(t.Context(), q); err != nil || r.Trips[0].Legs[2].Alerts[0].Details != "Tram 6 stops elsewhere." {
		t.Errorf("in English: %+v, %v", r, err)
	}
	f.api.Answer("plan-trip", "plan_with_ids")
	if r, err = f.PlanTrip(t.Context(), q); err != nil || r.Trips[0].Legs[2].Color != "" {
		t.Errorf("a colour that isn't one: %+v, %v", r, err)
	}
	q.Language = "de"
	_, err = f.PlanTrip(t.Context(), q)
	wantInputError(t, err, "language")
}

func TestPlanTripFindsNothing(t *testing.T) {
	f := setup(t)
	f.api.Answer("plan-trip", "plan_not_found")
	r, err := f.PlanTrip(t.Context(), transit.TripQuery{From: "47.5,19.0", To: "47.6,19.1"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Trips == nil || len(r.Trips) != 0 || r.Note == "" {
		t.Errorf("result = %+v", r)
	}
	// The planner can also say why inside an answer that says OK.
	f.api.Answer("plan-trip", "plan_too_close")
	if r, err = f.PlanTrip(t.Context(), transit.TripQuery{From: "47.5,19.0", To: "47.5001,19.0"}); err != nil || !strings.Contains(r.Note, "too close") || strings.Contains(r.Note, "made-up") {
		t.Errorf("too close: %+v, %v", r, err)
	}
	f.api.Answer("plan-trip", "plan_system_error")
	if _, err = f.PlanTrip(t.Context(), transit.TripQuery{From: "47.5,19.0", To: "47.6,19.1"}); !futar.IsKind(err, futar.KindUnavailable) || strings.Contains(err.Error(), "made-up") {
		t.Errorf("an error of the planner gave %v, want one that says to try again", err)
	}
	_, err = f.PlanTrip(t.Context(), transit.TripQuery{From: "47.5,19.0", To: "47.5,19.0"})
	wantInputError(t, err, "same place")
	_, err = f.PlanTrip(t.Context(), transit.TripQuery{From: "47.5,19.0", To: "48.2,16.4", ArriveBy: true})
	wantInputError(t, err, "arrive by")
	_, err = f.PlanTrip(t.Context(), transit.TripQuery{From: "47.5,19.0", To: "52.5,13.4"})
	wantInputError(t, err, "outside Hungary")
}

func TestServiceAlerts(t *testing.T) {
	f := setup(t)
	r, err := f.ServiceAlerts(t.Context(), transit.AlertsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 2 || r.Alerts[0].Title != "Hosszabb követési idő" || r.Alerts[1].Title != "Pályafelújítás" {
		t.Fatalf("alerts = %+v", r.Alerts)
	}
	if n := len([]rune(r.Alerts[0].Details)); n != 601 || r.Alerts[0].Until != "" {
		t.Errorf("long alert = %+v", r.Alerts[0])
	}
	a := r.Alerts[1]
	if a.Details != "A 4-es és a 6-os villamos rövidebb útvonalon jár.\nPótlóbusz közlekedik" {
		t.Errorf("details = %q", a.Details)
	}
	if !slices.Equal(a.Lines, []string{"4", "6"}) || a.Until != "2026-12-24T12:00+01:00" || a.URL != "https://bkk.hu/a1" {
		t.Errorf("alert = %+v", a)
	}

	r, err = f.ServiceAlerts(t.Context(), transit.AlertsQuery{Line: "4", Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 1 || r.Alerts[0].Title != "Track works" || r.Alerts[0].Details != "Trams 4 & 6 run on a shorter route." {
		t.Errorf("line 4 = %+v", r.Alerts)
	}
	if r, _ = f.ServiceAlerts(t.Context(), transit.AlertsQuery{Line: "16"}); r.Total != 0 || !strings.Contains(r.Note, "line 16") {
		t.Errorf("line 16 = %+v", r)
	}
	if r, _ = f.ServiceAlerts(t.Context(), transit.AlertsQuery{Line: "16", Upcoming: true}); r.Total != 1 || !r.Alerts[0].Upcoming {
		t.Errorf("line 16 with upcoming = %+v", r)
	}
	if n := len(f.api.Requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	_, err = f.ServiceAlerts(t.Context(), transit.AlertsQuery{Line: strings.Repeat("4", 21)})
	wantInputError(t, err, "line is too long")
	_, err = f.ServiceAlerts(t.Context(), transit.AlertsQuery{Language: "de"})
	wantInputError(t, err, "language")
}

func TestStopNamesWithARailMark(t *testing.T) {
	for given, sent := range map[string]string{
		"Széll Kálmán tér M":                      "Széll Kálmán tér",
		"széll kálmán tér m":                      "széll kálmán tér",
		"Örs vezér tere M+H":                      "Örs vezér tere",
		"Örs vezér tere M + H":                    "Örs vezér tere",
		"Batthyány tér H":                         "Batthyány tér",
		"Nyugati pályaudvar M (Podmaniczky utca)": "Nyugati pályaudvar M (Podmaniczky utca)",
		"M": "M",
	} {
		f := setup(t)
		if _, err := f.FindStops(t.Context(), given, 0); err != nil {
			t.Fatal(err)
		}
		if got := f.api.Last("search").Get("query"); got != sent {
			t.Errorf("%q was sent as %q, want %q", given, got, sent)
		}
	}
}

func TestAlertsWithoutALineComeLast(t *testing.T) {
	f := setup(t)
	f.api.Answer("alert-search", "alerts_without_line")
	r, err := f.ServiceAlerts(t.Context(), transit.AlertsQuery{Upcoming: true})
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, a := range r.Alerts {
		titles = append(titles, a.Title)
	}
	want := []string{"Lift", "Késés 2", "Késés 1", "Terelés"}
	if !slices.Equal(titles, want) {
		t.Errorf("titles = %q, want %q", titles, want)
	}
	if !strings.HasPrefix(r.Note, "2 of all matching alerts") {
		t.Errorf("note = %q", r.Note)
	}
	if r, _ = f.ServiceAlerts(t.Context(), transit.AlertsQuery{Line: "M2"}); r.Total != 1 || r.Note != "" {
		t.Errorf("line M2 = %+v", r)
	}
	// Most of what names no line is about trains. So only for the line of a train
	// is "no alert" not the whole answer.
	for line, more := range map[string]bool{"S70": true, "z30": true, "G43": true, "IC": true, "S": true, "Ex": true, "rjx 64": true,
		"4": false, "M4": false, "H5": false, "7E": false, "20E": false, "D11": false, "300": false, "E": false} {
		r, err := f.ServiceAlerts(t.Context(), transit.AlertsQuery{Line: line})
		if err != nil {
			t.Fatal(err)
		}
		want := "No alert for line " + line + " at the moment."
		if more {
			want += " But 2 alerts under way, mostly about train delays, don't say which line they are about, so tell the person that too."
		}
		if r.Note != want {
			t.Errorf("line %s: note = %q, want %q", line, r.Note, want)
		}
	}
	f.api.Replace("Késés", "Felújítás")
	f.now = f.now.Add(time.Hour) // the alerts are fetched again
	if r, _ = f.ServiceAlerts(t.Context(), transit.AlertsQuery{Line: "S70"}); !strings.Contains(r.Note, "2 alerts under way don't say") {
		t.Errorf("note = %q", r.Note)
	}
	f.api.Answer("alert-search", "alerts")
	f.now = f.now.Add(time.Hour)
	if r, _ = f.ServiceAlerts(t.Context(), transit.AlertsQuery{Line: "S70"}); r.Note != "No alert for line S70 at the moment." {
		t.Errorf("note = %q", r.Note)
	}
}

func TestMinorNoticesComeAfterDisruptions(t *testing.T) {
	f := setup(t)
	f.api.Answer("alert-search", "alerts_minor")
	for _, lang := range []string{"hu", "en"} {
		r, err := f.ServiceAlerts(t.Context(), transit.AlertsQuery{Language: lang})
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, a := range r.Alerts {
			lines = append(lines, strings.Join(a.Lines, " "))
		}
		// A tram with lights and a stop without a lift are newer than the
		// diversion, but come after it. They stay before what names no line.
		if want := []string{"4", "72", "M2", ""}; !slices.Equal(lines, want) || r.Total != 4 {
			t.Errorf("%s: lines = %q of %d, want %q", lang, lines, r.Total, want)
		}
	}
}

// Names come from the transport company, like the texts of alerts. What can't be
// seen in one must not reach an assistant, nor hide a line from a filter.
func TestNamesAreCleaned(t *testing.T) {
	answers := func(f *fixture) map[string]string {
		t.Helper()
		out := make(map[string]string)
		keep := func(name string, r any, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			out[name] = string(b)
		}
		found, err := f.FindStops(t.Context(), "Széll Kálmán tér", 0)
		keep("stops", found, err)
		near, err := f.NearbyStops(t.Context(), 47.5074, 19.0241, 0, 0)
		keep("nearby stops", near, err)
		board, err := f.Departures(t.Context(), transit.DeparturesQuery{Stop: "Széll Kálmán tér"})
		keep("departures", board, err)
		board, err = f.Departures(t.Context(), transit.DeparturesQuery{Stop: station, Line: "6"})
		keep("departures of a line", board, err)
		trips, err := f.PlanTrip(t.Context(), transit.TripQuery{From: station, To: "47.4862,19.0703"})
		keep("trips", trips, err)
		alerts, err := f.ServiceAlerts(t.Context(), transit.AlertsQuery{Line: "6"})
		keep("alerts of a line", alerts, err)
		return out
	}
	want := answers(setup(t))

	f := setup(t)
	var dirt []string
	for _, field := range []string{"name", "shortName", "longName", "platformCode", "tripHeadsign", "stopHeadsign", "headsign", "routeShortName"} {
		start := `"` + field + `": "`
		dirt = append(dirt, start, start+`<b title='x'>\u202e\n\u200b</b>`)
	}
	f.api.Replace(dirt...)
	for name, got := range answers(f) {
		if got != want[name] {
			t.Errorf("%s with dirt in the names: %s\nwant %s", name, got, want[name])
		}
	}
}

// The ends of a trip are looked up in goroutines, where a crash would end the
// program.
func TestPlanTripSurvivesACrash(t *testing.T) {
	f := setup(t)
	var calls atomic.Int64
	s := transit.New(futar.New(futar.Options{BaseURL: f.api.URL, APIKey: futartest.Key}), budapest(t), func() time.Time {
		if calls.Add(1) > 1 { // the first is for the time of the trip
			panic("private")
		}
		return futartest.Now
	})
	_, err := s.PlanTrip(t.Context(), transit.TripQuery{From: "Széll Kálmán tér", To: "47.4862,19.0703"})
	if err == nil || transit.IsInputError(err) || !strings.Contains(err.Error(), "crashed with a string") || strings.Contains(err.Error(), "private") {
		t.Errorf("err = %v", err)
	}
}
