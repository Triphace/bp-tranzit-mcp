// Package transit answers questions about public transport in Budapest. It turns
// the raw FUTÁR data into small results that an AI assistant can read, and
// caches what can be shared between callers.
package transit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/cache"
	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
)

// Attribution is the text that the data's licence requires.
const Attribution = "Adatok forrása: BKK Zrt., CC BY 4.0"

// How long answers are kept.
const (
	stopsTTL  = 24 * time.Hour
	boardTTL  = 30 * time.Second // also for a later time, which can come near
	alertsTTL = 2 * time.Minute
)

// How many answers are kept. A departure board can take several hundred
// kilobytes, the others a few.
const (
	maxStops  = 2000
	maxNear   = 500
	maxBoards = 100
)

// API is the part of the FUTÁR client that the service needs.
type API interface {
	Search(ctx context.Context, query string) (*futar.Entry[futar.Search], error)
	StopsNear(ctx context.Context, lat, lon float64, radius int) (*futar.List[futar.Stop], error)
	Board(ctx context.Context, stopID string, start time.Time, minutes, limit int) (*futar.Entry[futar.Board], error)
	Plan(ctx context.Context, r futar.PlanRequest) (*futar.Entry[futar.PlanResult], error)
	Alerts(ctx context.Context) (*futar.Entry[futar.Search], error)
}

// InputError is a mistake in the caller's input. Its text is meant for them.
type InputError struct {
	msg string
	why Why
}

func (e *InputError) Error() string { return e.msg }

func inputErrorf(format string, args ...any) error {
	return whyErrorf(WhyBadInput, format, args...)
}

// whyErrorf is inputErrorf for a mistake that the log tells apart.
func whyErrorf(why Why, format string, args ...any) error {
	return &InputError{fmt.Sprintf(format, args...), why}
}

// IsInputError reports whether err is an InputError.
func IsInputError(err error) bool {
	var e *InputError
	return errors.As(err, &e)
}

// Service answers questions. It is safe for concurrent use.
type Service struct {
	api API
	loc *time.Location
	now func() time.Time

	stops  *cache.Cache[[]Stop]
	near   *cache.Cache[*futar.List[futar.Stop]]
	boards *cache.Cache[*futar.Entry[futar.Board]]
	alerts *cache.Cache[*futar.Entry[futar.Search]]
}

// New returns a Service. loc must be the Europe/Budapest time zone.
func New(api API, loc *time.Location, now func() time.Time) *Service {
	return &Service{
		api:    api,
		loc:    loc,
		now:    now,
		stops:  cache.New[[]Stop](maxStops, now),
		near:   cache.New[*futar.List[futar.Stop]](maxNear, now),
		boards: cache.New[*futar.Entry[futar.Board]](maxBoards, now),
		alerts: cache.New[*futar.Entry[futar.Search]](1, now),
	}
}

// Meta is part of every result.
type Meta struct {
	AsOf        string `json:"as_of" jsonschema:"when the data was fetched, Budapest time; for lists of stops, when the answer was made"`
	Attribution string `json:"attribution" jsonschema:"data source and licence"`
	// ServiceNotice isn't about transport. The server puts it there.
	ServiceNotice string `json:"service_notice,omitempty" jsonschema:"a message from the operator of BP Tranzit about the service itself; pass it on to the person"`
}

// SetServiceNotice puts a message from the operator into the answer.
func (m *Meta) SetServiceNotice(text string) { m.ServiceNotice = text }

func (s *Service) meta(asOf time.Time) Meta {
	return Meta{AsOf: s.format(asOf), Attribution: Attribution}
}

// format renders a time to the minute, with the offset of Budapest.
func (s *Service) format(t time.Time) string {
	return t.In(s.loc).Format(timeLayout)
}

func (s *Service) formatUnix(sec int64) string {
	if sec == 0 {
		return ""
	}
	return s.format(time.Unix(sec, 0))
}

// maxAhead is how far ahead a time can be. Timetables don't reach further.
const maxAhead = 60 * 24 * time.Hour

// parseTime reads a time, and refuses one that has no useful answer.
func (s *Service) parseTime(field, v string) (time.Time, error) {
	t, err := s.readTime(field, v)
	if err != nil || t.IsZero() {
		return t, err
	}
	now := s.now()
	switch wait := t.Sub(now); {
	case wait < -justPassed:
		return time.Time{}, whyErrorf(WhyPast, "%s has passed: %s was asked, and it is now %s in Budapest; give a later time, or none for now", field, s.format(t), s.format(now))
	case wait > maxAhead:
		return time.Time{}, inputErrorf("%s must be at most 60 days ahead", field)
	}
	return t, nil
}

// justPassed is how long ago a time can be and still be taken: someone who asks
// about 08:30 at 08:32 means now. An older one without a date means tomorrow,
// and one with a date is refused.
const justPassed = 10 * time.Minute

// readTime reads a time given as "15:04" (the next time that the clock shows
// it) or "2006-01-02T15:04", in Budapest time unless it has an offset. An empty
// string gives the zero time.
func (s *Service) readTime(field, v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.In(s.loc), nil
	}
	if t, err := time.Parse("2006-01-02T15:04Z07:00", v); err == nil {
		return t.In(s.loc), nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, v, s.loc); err == nil {
			return t, nil
		}
	}
	if t, err := time.Parse("15:04", v); err == nil {
		now := s.now()
		y, m, d := now.In(s.loc).Date()
		at := time.Date(y, m, d, t.Hour(), t.Minute(), 0, 0, s.loc)
		if now.Sub(at) > justPassed {
			at = time.Date(y, m, d+1, t.Hour(), t.Minute(), 0, 0, s.loc)
		}
		return at, nil
	}
	return time.Time{}, inputErrorf(`%s must look like "2026-12-24T08:30" or "08:30" (Budapest time)`, field)
}

const maxTextLength = 120

// cleanText trims and checks a text given by the caller.
func cleanText(field, v string) (string, error) {
	v = strings.Join(strings.Fields(v), " ")
	switch {
	case v == "":
		return "", inputErrorf("%s must not be empty", field)
	case len([]rune(v)) > maxTextLength:
		return "", inputErrorf("%s is too long", field)
	}
	return v, nil
}

const maxLineLength = 20

// cleanLine trims and checks an optional line name.
func cleanLine(v string) (string, error) {
	v = strings.TrimSpace(v)
	if len([]rune(v)) > maxLineLength {
		return "", inputErrorf("line is too long; give the short name, such as 4 or M2")
	}
	return v, nil
}

// clamp returns v, or def when v is zero, kept between lo and hi.
func clamp(v, def, lo, hi int) int {
	if v == 0 {
		v = def
	}
	return min(max(v, lo), hi)
}

func roundMinutes(d time.Duration) int { return int(math.Round(d.Minutes())) }

// lineNames returns the sorted, unique short names of routes.
func lineNames(ids []string, routes map[string]futar.Route) []string {
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		if n := plainName(routes[id].ShortName); n != "" {
			names = append(names, n)
		}
	}
	return sortLines(names)
}

// sortLines sorts line names so that 9 comes before 105, and drops duplicates.
func sortLines(names []string) []string {
	slices.SortFunc(names, func(a, b string) int {
		if d := len(a) - len(b); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	return slices.Compact(names)
}

func sameLine(a, b string) bool { return strings.EqualFold(a, b) }
