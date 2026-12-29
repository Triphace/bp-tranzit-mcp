package transit

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
)

// boardLimit is the number of rows requested for a board, and the most that the
// API allows. Large stations need them: a filter for one line comes after it.
const boardLimit = 200

// Departure is one row of a departure board.
type Departure struct {
	Line       string `json:"line"`
	Type       string `json:"type" jsonschema:"kind of vehicle, such as tram or subway"`
	Headsign   string `json:"headsign" jsonschema:"where the vehicle goes"`
	Scheduled  string `json:"scheduled" jsonschema:"departure time in the timetable"`
	Expected   string `json:"expected" jsonschema:"departure time now expected"`
	InMinutes  *int   `json:"in_minutes,omitempty" jsonschema:"whole minutes until the expected departure, counted from now"`
	Delay      *int   `json:"delay_minutes,omitempty" jsonschema:"delay in minutes, only with live data"`
	Live       bool   `json:"live" jsonschema:"true if the time comes from live data, false if only from the timetable"`
	Uncertain  bool   `json:"uncertain,omitempty" jsonschema:"true if the live data is unreliable"`
	Cancelled  bool   `json:"cancelled,omitempty"`
	Booking    bool   `json:"may_need_booking,omitempty" jsonschema:"true if later stops of this trip may be served only when booked in advance"`
	Platform   string `json:"platform,omitempty"`
	Accessible bool   `json:"wheelchair_accessible" jsonschema:"true if the vehicle has a low floor; this says nothing about the stop"`
}

// DeparturesResult is a departure board.
type DeparturesResult struct {
	Stop         Stop        `json:"stop"`
	OtherMatches []OtherStop `json:"other_matches,omitempty" jsonschema:"other stops that the given name could mean, also those with the same name elsewhere"`
	Departures   []Departure `json:"departures" jsonschema:"departures that run, the next one first"`
	Cancelled    []Departure `json:"cancelled,omitempty" jsonschema:"departures of the same period that don't run; nobody can travel with them"`
	More         bool        `json:"more,omitempty" jsonschema:"true if there are more departures than listed"`
	Note         string      `json:"note,omitempty"`
	Meta
	why Why
}

// DeparturesQuery asks for a departure board.
type DeparturesQuery struct {
	Stop    string // name or ID
	Line    string // only this line, if set
	Time    string // start of the board; now if empty
	Minutes int
	Limit   int
}

// Departures returns the next departures from a stop.
func (s *Service) Departures(ctx context.Context, q DeparturesQuery) (*DeparturesResult, error) {
	start, err := s.parseTime("time", q.Time)
	if err != nil {
		return nil, err
	}
	if q.Line, err = cleanLine(q.Line); err != nil {
		return nil, err
	}
	stop, others, err := s.resolve(ctx, "stop", q.Stop, q.Line)
	if err != nil {
		return nil, err
	}
	minutes := clamp(q.Minutes, 30, 1, 120)

	// Boards are fetched in fixed sizes, so that more callers share them.
	window := 120
	for _, w := range []int{30, 60} {
		if minutes <= w {
			window = w
			break
		}
	}
	start = start.Truncate(time.Minute) // also a zero time stays zero
	key := fmt.Sprintf("%s|%d|%d", stop.ID, window, start.Unix())
	r, err := s.boards.Get(ctx, key, boardTTL, func(ctx context.Context) (*futar.Entry[futar.Board], error) {
		return s.api.Board(ctx, stop.ID, start, window, boardLimit)
	})
	if futar.IsKind(err, futar.KindNotFound) {
		return nil, whyErrorf(WhyNoStop, "the stop %q doesn't exist; use find_stops", stop.ID)
	}
	if err != nil {
		return nil, err
	}

	now := s.now()
	from := now
	if !start.IsZero() {
		from = start
	}
	// The limit is for departures that run: a cancelled one must not take the
	// place of the next one that a passenger can board.
	var running, cancelled []Departure
	for _, d := range s.boardRows(r.Value, now, from, from.Add(time.Duration(minutes)*time.Minute), q.Line) {
		if d.Cancelled {
			cancelled = append(cancelled, d)
		} else {
			running = append(running, d)
		}
	}
	limit := clamp(q.Limit, 10, 1, 30)
	res := &DeparturesResult{
		Stop:         s.boardStop(stop, r.Value),
		OtherMatches: others,
		Departures:   head(running, limit),
		Cancelled:    head(cancelled, limit),
		More:         len(running) > limit || r.Value.LimitExceeded,
		Meta:         s.meta(r.Loaded),
	}
	switch {
	case res.More && len(running) > 0:
		res.Note = fullBoardNote(res.Departures, q.Line, minutes)
	case len(running) > 0:
	case len(cancelled) > 0:
		res.why = WhyCancelled
		res.Note = fmt.Sprintf("Every departure in these %d minutes is cancelled.", minutes)
	default:
		res.why = WhyNoDeparture
		res.Note = emptyBoardNote(res.Stop, q.Line, minutes, r.Value.LimitExceeded)
	}
	return res, nil
}

// boardStop fills in what a stop given by its ID lacks.
func (s *Service) boardStop(stop Stop, data *futar.Entry[futar.Board]) Stop {
	if raw, ok := data.References.Stops[stop.ID]; ok && stop.Name == stop.ID {
		return newStop(stop.ID, raw, data.References.Routes)
	}
	return stop
}

func (s *Service) boardRows(data *futar.Entry[futar.Board], now, from, to time.Time, line string) []Departure {
	type row struct {
		Departure
		at int64
	}
	refs := data.References
	var rows []row
	for _, st := range data.Entry.StopTimes {
		if st.Departure == 0 || (st.PickupAllowed != nil && !*st.PickupAllowed) {
			continue // the vehicle ends here, or only lets people off
		}
		trip := refs.Trips[st.TripID]
		route := refs.Routes[trip.RouteID]
		name := cmp.Or(plainName(route.ShortName), plainName(route.LongName))
		if line != "" && !sameLine(line, name) {
			continue
		}
		expected := cmp.Or(st.PredictedDeparture, st.Departure)
		at := time.Unix(expected, 0)
		if at.Before(from) || at.After(to) {
			continue
		}
		d := Departure{
			Line:       name,
			Type:       vehicleType(route.Type),
			Headsign:   cmp.Or(plainName(st.Headsign), plainName(trip.Headsign)),
			Scheduled:  s.formatUnix(st.Departure),
			Expected:   s.formatUnix(expected),
			Live:       st.PredictedDeparture != 0,
			Uncertain:  st.Uncertain,
			Cancelled:  st.Canceled,
			Booking:    st.MayRequireBooking,
			Platform:   plainName(refs.Stops[st.StopID].PlatformCode),
			Accessible: trip.WheelchairAccessible,
		}
		// A board for an earlier time also holds departures that have left.
		if wait := at.Sub(now); wait >= 0 && wait < 12*time.Hour {
			m := int(wait.Minutes())
			d.InMinutes = &m
		}
		if d.Live {
			// Counted in whole minutes of the clock, as the two times are shown.
			m := int(st.PredictedDeparture/60 - st.Departure/60)
			d.Delay = &m
		}
		rows = append(rows, row{d, expected})
	}
	slices.SortStableFunc(rows, func(a, b row) int { return cmp.Compare(a.at, b.at) })
	out := make([]Departure, len(rows))
	for i, r := range rows {
		out[i] = r.Departure
	}
	return out
}

// fullBoardNote tells how far a list reaches that doesn't hold every departure,
// so that nobody takes it for the whole period.
func fullBoardNote(listed []Departure, line string, minutes int) string {
	next := "To see further, ask for one line."
	if line != "" {
		next = "To see further, ask from a later time."
	}
	return fmt.Sprintf("The list is full at %s and doesn't cover all of these %d minutes. %s", listed[len(listed)-1].Expected, minutes, next)
}

func emptyBoardNote(stop Stop, line string, minutes int, cut bool) string {
	switch {
	case line != "" && cut:
		return fmt.Sprintf("Line %s isn't among the first %d departures. Try fewer minutes.", line, boardLimit)
	case line != "" && len(stop.Lines) > 0 && !slices.ContainsFunc(stop.Lines, func(l string) bool { return sameLine(l, line) }):
		return fmt.Sprintf("Line %s doesn't serve this stop. Lines here: %s.", line, strings.Join(stop.Lines, ", "))
	case line != "":
		return fmt.Sprintf("Line %s has no departure in these %d minutes.", line, minutes)
	}
	return fmt.Sprintf("No departure in these %d minutes.", minutes)
}

// vehicleType turns the API's mode, such as SUBURBAN_RAILWAY, into plain words.
func vehicleType(mode string) string {
	return strings.ReplaceAll(strings.ToLower(mode), "_", " ")
}
