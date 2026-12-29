package transit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/sync/errgroup"

	"github.com/Triphace/bp-tranzit-mcp/internal/crash"
	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
)

// TripQuery asks for ways to get from one place to another.
type TripQuery struct {
	From, To   string // stop name, stop ID or "lat,lon"
	Time       string // now if empty
	ArriveBy   bool   // Time is when to arrive, not when to leave
	Wheelchair bool
	Max        int
	Language   string // of the alerts, "hu" or "en"
}

// TripAlert is a disruption or a notice about the line of a ride.
type TripAlert struct {
	Title   string `json:"title"`
	Details string `json:"details,omitempty"`
}

// TripLeg is a walk or a ride.
type TripLeg struct {
	Mode     string      `json:"mode" jsonschema:"walk, or the kind of vehicle"`
	Line     string      `json:"line,omitempty"`
	Color    string      `json:"color,omitempty" jsonschema:"colour of the line, as RRGGBB"`
	Headsign string      `json:"headsign,omitempty"`
	From     string      `json:"from"`
	To       string      `json:"to"`
	Depart   string      `json:"depart"`
	Arrive   string      `json:"arrive"`
	Minutes  int         `json:"minutes"`
	Metres   int         `json:"walk_distance_m,omitempty"`
	Delay    *int        `json:"delay_minutes,omitempty" jsonschema:"delay in minutes, only with live data"`
	Live     bool        `json:"live,omitempty" jsonschema:"true if the times come from live data"`
	Booking  bool        `json:"needs_booking,omitempty" jsonschema:"true if this ride runs only when booked in advance"`
	Alerts   []TripAlert `json:"alerts,omitempty" jsonschema:"what BKK announces about this ride at that time, such as a diversion or a closed stop"`
	More     int         `json:"more_alerts,omitempty" jsonschema:"number of further alerts about this ride that aren't listed"`
}

// Trip is one way to get there.
type Trip struct {
	Depart    string    `json:"depart"`
	Arrive    string    `json:"arrive"`
	Minutes   int       `json:"minutes"`
	Transfers int       `json:"transfers"`
	Walk      int       `json:"walk_distance_m"`
	AtStop    bool      `json:"only_from_the_stop,omitempty" jsonschema:"true if it leaves so soon that only someone who is already at the stop catches it"`
	Legs      []TripLeg `json:"legs"`
	Text      string    `json:"text,omitempty" jsonschema:"the trip in lines of Markdown that are ready to show to a person"`
	Summary   string    `json:"summary,omitempty" jsonschema:"the trip in one line of Markdown"`
}

// TripsResult lists trip options.
type TripsResult struct {
	From        string      `json:"from"`
	To          string      `json:"to"`
	FromMatches []OtherStop `json:"other_from_matches,omitempty" jsonschema:"other stops that the start could mean, also those with the same name elsewhere"`
	ToMatches   []OtherStop `json:"other_to_matches,omitempty" jsonschema:"other stops that the destination could mean, also those with the same name elsewhere"`
	Message     string      `json:"message,omitempty" jsonschema:"what the person must know before the trips; show it to them first, as it is"`
	Trips       []Trip      `json:"trips"`
	Note        string      `json:"note,omitempty"`
	Meta
	why Why
}

// place is an end of a trip.
type place struct {
	name    string
	target  string // as the planner wants it
	station string // the planner's ID, for a station and for what the caller gave by ID
	others  []OtherStop
	byID    bool // the caller gave an ID, so name is that ID until the planner tells the real one
}

const (
	// longWalk is the longest way on foot alone that is offered next to rides.
	longWalk = 30 * time.Minute
	// soon is how long after the time asked about a ride can leave to be offered
	// to those who are already at the stop. No platform is farther away.
	soon = 10 * time.Minute
)

const (
	maxTrips           = 5
	maxLegAlerts       = 3
	maxLegAlertDetails = 300
)

// PlanTrip returns ways to get from one place to another.
func (s *Service) PlanTrip(ctx context.Context, q TripQuery) (*TripsResult, error) {
	lang, err := language(q.Language)
	if err != nil {
		return nil, err
	}
	at, err := s.parseTime("time", q.Time)
	if err != nil {
		return nil, err
	}
	if at.IsZero() {
		if q.ArriveBy {
			return nil, inputErrorf("give the time to arrive by")
		}
		at = s.now().In(s.loc)
	}
	var from, to place
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return crash.Catch(func() (err error) { from, err = s.place(gctx, "from", q.From); return })
	})
	g.Go(func() error {
		return crash.Catch(func() (err error) { to, err = s.place(gctx, "to", q.To); return })
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	if from.target == to.target || (from.station != "" && from.station == to.station) {
		return nil, whyErrorf(WhyTooClose, "the start and the destination are the same place (%s)", from.name)
	}
	// Someone is at a station when they get off. With its position, the planner
	// adds the walk from there to the middle of the station. The start keeps its
	// position, because with the ID the planner leaves out the way to the platform.
	// A wheelchair needs the position at the end too,
	// because the way out of the station can be a lift some minutes away.
	if to.station != "" && !q.Wheelchair {
		to.target = to.station
	}

	// The planner stops at the number that it is asked for, before it finds the
	// quickest way. So it is always asked for the most.
	limit := clamp(q.Max, 3, 1, maxTrips)
	ask := futar.PlanRequest{
		From: from.target, To: to.target, Time: at,
		ArriveBy: q.ArriveBy, Wheelchair: q.Wheelchair, Max: maxTrips,
	}
	// Whoever asks can already be at the stop, and nobody tells the server. So the
	// planner is also asked without the way to the platform. If only one option is
	// wanted, it is one that everybody catches.
	var data, atStop *futar.Entry[futar.PlanResult]
	g, gctx = errgroup.WithContext(ctx)
	g.Go(func() error {
		return crash.Catch(func() (err error) { data, err = s.api.Plan(gctx, ask); return })
	})
	if from.station != "" && from.station != from.target && !q.ArriveBy && limit > 1 {
		g.Go(func() error {
			return crash.Catch(func() error {
				ask := ask
				ask.From = from.station
				// Without this answer the others are still good.
				atStop, _ = s.api.Plan(gctx, ask)
				return nil
			})
		})
	}
	err = g.Wait()
	if err != nil && !futar.IsKind(err, futar.KindNotFound) {
		return nil, err
	}
	var options []futar.Itinerary
	var early, missed *futar.Itinerary
	if err == nil {
		all := data.Entry.Plan.Itineraries
		if q.ArriveBy {
			all, missed = notLeft(all, s.now())
		}
		if missed != nil {
			// Whoever asks can't be there in time any more, so they get what leaves
			// next. That is the second plan of this question at most: the one for
			// those at the stop is only for a time to leave.
			ask.Time, ask.ArriveBy = s.now().In(s.loc), false
			data, err = s.api.Plan(ctx, ask)
			if err != nil && !futar.IsKind(err, futar.KindNotFound) {
				return nil, err
			}
			all = nil
			if err == nil {
				all = data.Entry.Plan.Itineraries
			}
			// Now and then the planner had missed one that is in time, be it on foot.
			if inTime := arriveUntil(all, at); len(inTime) > 0 {
				all, missed = inTime, nil
			}
		}
		all = withoutLongWalks(all)
		if atStop != nil {
			early = earlier(atStop.Entry.Plan.Itineraries, all, at, s.now())
		}
		if early != nil {
			limit--
		}
		options = withQuickest(all, limit, q.ArriveBy && missed == nil)
		from.name, to.name = endNames(options, from, to)
	}
	res := &TripsResult{
		From: from.name, To: to.name, FromMatches: from.others, ToMatches: to.others,
		Trips: []Trip{}, Meta: s.meta(s.now()),
	}
	now := s.format(s.now())
	add := func(it futar.Itinerary, alerts map[string]futar.Alert, atStop bool) {
		t := s.trip(it, from.name, to.name, alerts, lang, q.Wheelchair)
		t.AtStop = atStop
		t.Text, t.Summary = tripText(t, lang, now)
		res.Trips = append(res.Trips, t)
	}
	if early != nil {
		add(*early, atStop.References.Alerts, true)
	}
	for _, it := range options {
		add(it, data.References.Alerts, false)
	}
	if len(res.Trips) == 0 {
		res.Note, res.why = noTripNote(err)
	}
	if missed != nil {
		res.Message = s.tooLate(at, *missed, res.Trips, lang)
	}
	return res, nil
}

// firstRide returns the first ride of an option, or nil if it is a walk.
func firstRide(it futar.Itinerary) *futar.Leg {
	i := slices.IndexFunc(it.Legs, func(l futar.Leg) bool { return l.Mode != "WALK" })
	if i < 0 {
		return nil
	}
	return &it.Legs[i]
}

// leaves returns when an option can't be caught any more: when its first
// vehicle leaves, by live data if there is any. How far the person is from the
// stop, nobody knows, so the walk there doesn't count.
func leaves(it futar.Itinerary) time.Time {
	if ride := firstRide(it); ride != nil {
		return ride.Start.Time
	}
	return it.Start.Time
}

// notLeft returns the options that haven't left. If all have, it returns the one
// that left last. The planner counts back from the time to arrive, and doesn't
// care whether that takes it into the past.
func notLeft(all []futar.Itinerary, now time.Time) (kept []futar.Itinerary, last *futar.Itinerary) {
	now = now.Truncate(time.Minute) // what leaves in this minute may still be there
	for i, it := range all {
		if !leaves(it).Before(now) {
			kept = append(kept, it)
		} else if last == nil || leaves(it).After(leaves(*last)) {
			last = &all[i]
		}
	}
	if len(kept) > 0 {
		return kept, nil
	}
	return nil, last
}

// arriveUntil returns the options that arrive at a time or before it.
func arriveUntil(all []futar.Itinerary, at time.Time) []futar.Itinerary {
	return slices.DeleteFunc(slices.Clone(all), func(it futar.Itinerary) bool { return it.End.After(at) })
}

// tooLate tells that nothing gets there by the time that was asked, when the
// last vehicle that would have left, and what comes next.
func (s *Service) tooLate(by time.Time, missed futar.Itinerary, next []Trip, lang string) string {
	w, live := words[lang].tooLate, true
	var said []string
	if ride := firstRide(missed); ride == nil {
		said = append(said, fmt.Sprintf(w.onFoot, sayTime(s.format(by), lang)))
	} else {
		live = ride.RealTime
		text := w.byTimetable
		if live {
			text = w.byLiveData
		}
		said = append(said, fmt.Sprintf(text, sayTime(s.format(by), lang), shortClock(s.format(ride.Start.Time))))
	}
	if len(next) == 0 {
		said = append(said, w.noLater)
	} else {
		first := slices.MinFunc(next, func(a, b Trip) int { return cmp.Compare(minutes(a.Arrive), minutes(b.Arrive)) })
		said = append(said, fmt.Sprintf(w.next, dateUnless(s.format(s.now())[:10], first.Depart, words[lang])+shortClock(first.Depart), sayTime(first.Arrive, lang)))
	}
	if !live {
		said = append(said, w.noLiveData)
	}
	return strings.Join(said, " ")
}

// earlier returns the option for someone who is already at the stop that arrives
// before all the others, or nil if there is none. It begins with a ride that
// leaves soon after the time asked about, and hasn't left yet.
func earlier(atStop, others []futar.Itinerary, at, now time.Time) *futar.Itinerary {
	var first *futar.Itinerary
	for i, it := range atStop {
		if len(it.Legs) == 0 || it.Legs[0].Mode == "WALK" ||
			it.Start.Before(at) || it.Start.Before(now) || it.Start.Sub(at) > soon {
			continue
		}
		if first == nil || it.End.Before(first.End.Time) {
			first = &atStop[i]
		}
	}
	if first == nil || slices.ContainsFunc(others, func(it futar.Itinerary) bool { return !it.End.After(first.End.Time) }) {
		return nil
	}
	return first
}

// withoutLongWalks drops the options that are only a long walk, if there is any
// other.
func withoutLongWalks(all []futar.Itinerary) []futar.Itinerary {
	kept := slices.DeleteFunc(slices.Clone(all), func(it futar.Itinerary) bool {
		onFoot := !slices.ContainsFunc(it.Legs, func(l futar.Leg) bool { return l.Mode != "WALK" })
		return onFoot && it.End.Sub(it.Start.Time) > longWalk
	})
	if len(kept) == 0 {
		return all
	}
	return kept
}

// withQuickest returns the first n options, which the planner likes best. If the
// quickest isn't among them, it takes the place of the last one. That is the
// one that arrives first, or, when the time to arrive is given, the shortest.
func withQuickest(all []futar.Itinerary, n int, arriveBy bool) []futar.Itinerary {
	if len(all) <= n {
		return all
	}
	quickest := slices.MinFunc(all, func(a, b futar.Itinerary) int {
		length := cmp.Compare(a.End.Sub(a.Start.Time), b.End.Sub(b.Start.Time))
		if arriveBy {
			return length
		}
		return cmp.Or(a.End.Compare(b.End.Time), length)
	})
	kept := slices.Clone(all[:n])
	if !slices.ContainsFunc(kept, func(it futar.Itinerary) bool { return it.Start == quickest.Start && it.End == quickest.End }) {
		kept[n-1] = quickest
	}
	return kept
}

// What the planner calls an end that isn't a stop.
const (
	originName      = "Origin"
	destinationName = "Destination"
)

// endNames returns the names of the ends. For one given by its ID, that is the
// name which the planner has for it in any of the options.
func endNames(options []futar.Itinerary, from, to place) (string, string) {
	for _, it := range options {
		if len(it.Legs) == 0 {
			continue
		}
		if n := plainName(it.Legs[0].From.Name); from.byID && n != "" && n != originName {
			from.name, from.byID = n, false
		}
		if n := plainName(it.Legs[len(it.Legs)-1].To.Name); to.byID && n != "" && n != destinationName {
			to.name, to.byID = n, false
		}
	}
	return from.name, to.name
}

// noTripNote tells why the planner has no trip, as far as it said so.
func noTripNote(err error) (string, Why) {
	var api *futar.Error
	if errors.As(err, &api) {
		switch api.Status {
		case "TOO_CLOSE":
			return "The two places are too close to each other for public transport. It is a short walk.", WhyTooClose
		case "LOCATION_NOT_ACCESSIBLE":
			return "The planner can't reach the start or the destination, which can be because of the wheelchair setting.", WhyNoTrip // the log doesn't tell about a wheelchair
		case "OUTSIDE_BOUNDS":
			return "One of the places is outside the area that the planner covers.", WhyOutside
		}
	}
	return "The planner found no way between these places at this time.", WhyNoTrip
}

func (s *Service) place(ctx context.Context, field, text string) (place, error) {
	if lat, lon, ok := parseCoord(text); ok {
		if err := checkCoord(lat, lon); err != nil {
			return place{}, err
		}
		return place{name: strings.TrimSpace(text), target: fmt.Sprintf("%.6f,%.6f", lat, lon)}, nil
	}
	stop, others, err := s.resolve(ctx, field, text, "")
	if err != nil {
		return place{}, err
	}
	// The planner knows the stop BKK_CSF00195 as BKK:CSF00195.
	id := strings.Replace(stop.ID, "_", ":", 1)
	if stop.Lat == 0 && stop.Lon == 0 {
		return place{name: stop.Name, target: id, station: id, byID: true}, nil
	}
	p := place{name: stop.Name, target: fmt.Sprintf("%.6f,%.6f", stop.Lat, stop.Lon), others: others}
	if stop.Kind == kindStation {
		p.station = id
	}
	return p, nil
}

var hexColor = regexp.MustCompile(`^[0-9A-Fa-f]{6}$`)

func (s *Service) trip(it futar.Itinerary, from, to string, alerts map[string]futar.Alert, lang string, wheelchair bool) Trip {
	t := Trip{
		Depart:    s.format(it.Start.Time),
		Arrive:    s.format(it.End.Time),
		Minutes:   roundMinutes(it.End.Sub(it.Start.Time)),
		Transfers: it.Transfers,
		Walk:      int(math.Round(it.WalkDistance)),
		Legs:      []TripLeg{},
	}
	for i, l := range it.Legs {
		leg := TripLeg{
			Mode:    vehicleType(l.Mode),
			From:    plainName(l.From.Name),
			To:      plainName(l.To.Name),
			Depart:  s.format(l.Start.Time),
			Arrive:  s.format(l.End.Time),
			Minutes: roundMinutes(l.End.Sub(l.Start.Time)),
		}
		// The planner calls the ends "Origin" and "Destination". A ride starts
		// and ends at a stop, whose name must stay.
		if i == 0 && (l.Mode == "WALK" || leg.From == originName) {
			leg.From = from
		}
		if i == len(it.Legs)-1 && (l.Mode == "WALK" || leg.To == destinationName) {
			leg.To = to
		}
		if l.Mode == "WALK" {
			leg.Metres = int(math.Round(l.Distance))
			if n := len(t.Legs); n > 0 && t.Legs[n-1].Mode == leg.Mode {
				prev := &t.Legs[n-1]
				prev.To, prev.Arrive = leg.To, leg.Arrive
				prev.Minutes += leg.Minutes
				prev.Metres += leg.Metres
				continue
			}
		} else {
			leg.Line, leg.Headsign, leg.Live, leg.Booking = plainName(l.RouteShortName), plainName(l.Headsign), l.RealTime, l.RequiresBooking
			if hexColor.MatchString(l.RouteColor) {
				leg.Color = l.RouteColor
			}
			leg.Alerts = legAlerts(l, alerts, lang, wheelchair)
			if n := len(leg.Alerts); n > maxLegAlerts {
				leg.Alerts, leg.More = leg.Alerts[:maxLegAlerts], n-maxLegAlerts
			}
			if l.RealTime {
				m := int(math.Round(float64(l.DepartureDelay) / 60))
				leg.Delay = &m
			}
		}
		t.Legs = append(t.Legs, leg)
	}
	return t
}

// Alerts have no kind, so these are known by the titles that BKK has used so far.
// One that is worded in another way is told.
var (
	noStepFreeAccess = regexp.MustCompile(`(?i)akadálymentesen nem érhető el`)
	festiveVehicle   = regexp.MustCompile(`(?i)^fény(villamos|troli|busz)`)
)

// legAlerts returns the alerts about a ride that hold while it lasts, and that
// matter to the traveller: a vehicle with Christmas lights doesn't, and a lift
// that is out of order does only with a wheelchair.
func legAlerts(l futar.Leg, alerts map[string]futar.Alert, lang string, wheelchair bool) []TripAlert {
	var found []TripAlert
	for _, id := range l.AlertIDs {
		a, ok := alerts[id]
		if !ok || a.Start > l.End.Unix() || (a.End != 0 && a.End <= l.Start.Unix()) {
			continue
		}
		if kind := plainText(a.Header.In("hu")); festiveVehicle.MatchString(kind) || (!wheelchair && noStepFreeAccess.MatchString(kind)) {
			continue
		}
		title := shorten(plainText(a.Header.In(lang)), maxAlertTitle)
		details := shorten(plainText(a.Description.In(lang)), maxLegAlertDetails)
		if repeats(details, title) {
			title, details = details, ""
		}
		if title != "" {
			found = append(found, TripAlert{Title: title, Details: details})
		}
	}
	return found
}

// repeats reports whether details say all that the title does: each word of the
// title begins a word of the details, which can have a suffix.
func repeats(details, title string) bool {
	words := func(v string) []string {
		return strings.FieldsFunc(strings.ToLower(v), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	said := words(details)
	return details != "" && !slices.ContainsFunc(words(title), func(w string) bool {
		return !slices.ContainsFunc(said, func(s string) bool { return strings.HasPrefix(s, w) })
	})
}
