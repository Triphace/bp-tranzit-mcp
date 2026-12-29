package transit

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
)

// Stop is a stop or a station.
type Stop struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind" jsonschema:"station (groups all platforms) or stop (one platform)"`
	Lines    []string `json:"lines"`
	Lat      float64  `json:"lat"`
	Lon      float64  `json:"lon"`
	Distance int      `json:"distance_m,omitempty" jsonschema:"metres from the given position to the nearest platform"`

	parent string // the station of a platform
}

// place names what a stop belongs to: its station, or itself.
func (s Stop) place() string { return cmp.Or(s.parent, s.ID) }

// OtherStop is a stop that a name could also mean.
type OtherStop struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Lines []string `json:"lines"`
}

// StopsResult is a list of stops.
type StopsResult struct {
	Stops []Stop `json:"stops"`
	Note  string `json:"note,omitempty"`
	Meta
	why Why
}

const (
	kindStation = "station"
	kindStop    = "stop"
)

// maxOthers is the number of other stops listed for a name.
const maxOthers = 5

// nearMargin is how many metres wider the search around a rounded position is:
// the most that rounding moves a position in Hungary.
const nearMargin = 70

// stopsMeta gives a list of stops the time of the answer. Stops are kept for a
// day, and the time they were fetched would tell a caller when someone else
// asked about the same name or place.
func (s *Service) stopsMeta() Meta { return s.meta(s.now()) }

func newStop(id string, s futar.Stop, routes map[string]futar.Route) Stop {
	kind := kindStop
	if s.LocationType == 1 {
		kind = kindStation
	}
	return Stop{ID: id, Name: plainName(s.Name), Kind: kind, Lines: lineNames(s.RouteIDs, routes), Lat: s.Lat, Lon: s.Lon, parent: s.ParentStationID}
}

// FindStops searches stops by name.
func (s *Service) FindStops(ctx context.Context, query string, limit int) (*StopsResult, error) {
	query, err := cleanText("query", query)
	if err != nil {
		return nil, err
	}
	stops, err := s.search(ctx, query)
	if err != nil {
		return nil, err
	}
	res := &StopsResult{Stops: head(stops, clamp(limit, 5, 1, 20)), Meta: s.stopsMeta()}
	if len(stops) == 0 {
		res.why = WhyNoStop
		res.Note = fmt.Sprintf("No stop matches %q. Stop names are Hungarian; try a shorter part of the name.", query)
	}
	return res, nil
}

// search returns the stops that match query: those with exactly this name
// first, stations before platforms, otherwise in the API's order.
func (s *Service) search(ctx context.Context, query string) ([]Stop, error) {
	// With the mark the API finds only platforms, because stations don't have it.
	query = railMark.ReplaceAllString(query, "")
	r, err := s.stops.Get(ctx, strings.ToLower(query), stopsTTL, func(ctx context.Context) ([]Stop, error) {
		data, err := s.api.Search(ctx, query)
		if futar.IsKind(err, futar.KindNotFound) {
			return []Stop{}, nil
		}
		if err != nil {
			return nil, err
		}
		stops := make([]Stop, 0, len(data.Entry.StopIDs))
		for _, id := range data.Entry.StopIDs {
			if st, ok := data.References.Stops[id]; ok {
				stops = append(stops, newStop(id, st, data.References.Routes))
			}
		}
		rank := func(st Stop) int {
			n := 0
			if !sameName(st.Name, query) {
				n += 2
			}
			if st.Kind != kindStation {
				n++
			}
			return n
		}
		slices.SortStableFunc(stops, func(a, b Stop) int { return cmp.Compare(rank(a), rank(b)) })
		return stops, nil
	})
	return r.Value, err
}

// resolve returns the stop that the caller most likely means, and other stops
// they could mean. Several stops can have one name: of those, one that the
// line serves is taken, if a line is given.
func (s *Service) resolve(ctx context.Context, field, text, line string) (Stop, []OtherStop, error) {
	text, err := cleanText(field, text)
	if err != nil {
		return Stop{}, nil, err
	}
	if isStopID(text) {
		return Stop{ID: text, Name: text, Kind: kindStop, Lines: []string{}}, nil, nil
	}
	stops, err := s.search(ctx, text)
	if err != nil {
		return Stop{}, nil, err
	}
	if len(stops) == 0 {
		return Stop{}, nil, whyErrorf(WhyNoStop, "no stop matches %q; stop names are Hungarian, try a shorter part of the name or find_stops; for a street address, use a stop near it", text)
	}
	stop := stops[0]
	if line != "" {
		for _, o := range stops {
			if sameName(o.Name, stop.Name) && slices.ContainsFunc(o.Lines, func(l string) bool { return sameLine(l, line) }) {
				stop = o
				break
			}
		}
	}
	// A station and its platforms are one place.
	seen := map[string]bool{stop.place(): true}
	var others []OtherStop
	for _, o := range stops {
		if !seen[o.place()] && len(others) < maxOthers {
			seen[o.place()] = true
			others = append(others, OtherStop{ID: o.ID, Name: o.Name, Lines: o.Lines})
		}
	}
	return stop, others, nil
}

// NearbyStops lists the stops around a position, nearest first. The platforms
// of a station are merged into one.
func (s *Service) NearbyStops(ctx context.Context, lat, lon float64, radius, limit int) (*StopsResult, error) {
	if err := checkCoord(lat, lon); err != nil {
		return nil, err
	}
	radius = clamp(radius, 300, 50, 1000)
	// Rounding to about 100 metres lets people near each other share an answer,
	// and a kept answer can't tell which house someone asked from. The wider
	// search still covers the circle around the position itself.
	qLat, qLon := math.Round(lat*1e3)/1e3, math.Round(lon*1e3)/1e3
	key := fmt.Sprintf("%.3f,%.3f,%d", qLat, qLon, radius)
	r, err := s.near.Get(ctx, key, stopsTTL, func(ctx context.Context) (*futar.List[futar.Stop], error) {
		data, err := s.api.StopsNear(ctx, qLat, qLon, radius+nearMargin)
		if futar.IsKind(err, futar.KindNotFound) {
			return &futar.List[futar.Stop]{}, nil
		}
		return data, err
	})
	if err != nil {
		return nil, err
	}

	places := make(map[string]*Stop)
	for _, raw := range r.Value.List {
		st := newStop(raw.ID, raw, r.Value.References.Routes)
		st.Distance = int(math.Round(distance(lat, lon, raw.Lat, raw.Lon)))
		if st.Distance > radius {
			continue // the API searches a square
		}
		if raw.ParentStationID != "" {
			// The station's board covers every direction.
			st.ID, st.Kind = raw.ParentStationID, kindStation
		}
		// Stops with the same name can be different places.
		old, ok := places[st.place()]
		if !ok {
			places[st.place()] = &st
			continue
		}
		lines := sortLines(append(slices.Clone(old.Lines), st.Lines...))
		if st.Distance < old.Distance {
			*old = st
		}
		old.Lines = lines
	}
	stops := make([]Stop, 0, len(places))
	for _, st := range places {
		stops = append(stops, *st)
	}
	slices.SortFunc(stops, func(a, b Stop) int {
		return cmp.Or(cmp.Compare(a.Distance, b.Distance), strings.Compare(a.Name, b.Name))
	})
	res := &StopsResult{Stops: head(stops, clamp(limit, 8, 1, 20)), Meta: s.stopsMeta()}
	if len(stops) == 0 {
		res.why = WhyNoStopNear
		res.Note = fmt.Sprintf("No stop within %d m.", radius)
	}
	return res, nil
}

var stopID = regexp.MustCompile(`^[A-Za-z]+_[A-Za-z0-9_\-]+$`)

func isStopID(v string) bool { return stopID.MatchString(v) }

var coordPair = regexp.MustCompile(`^(-?\d{1,3}(?:\.\d+)?)\s*,\s*(-?\d{1,3}(?:\.\d+)?)$`)

// parseCoord reads a "lat,lon" pair.
func parseCoord(v string) (lat, lon float64, ok bool) {
	m := coordPair.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return 0, 0, false
	}
	lat, _ = strconv.ParseFloat(m[1], 64)
	lon, _ = strconv.ParseFloat(m[2], 64)
	return lat, lon, true
}

// checkCoord refuses positions far from Hungary, to save requests that can't
// have an answer.
func checkCoord(lat, lon float64) error {
	if math.IsNaN(lat) || math.IsNaN(lon) || lat < 45 || lat > 49 || lon < 15.5 || lon > 23.5 {
		return inputErrorf("the position is outside Hungary; give latitude first, such as 47.4979,19.0402")
	}
	return nil
}

// distance returns the metres between two points.
func distance(lat1, lon1, lat2, lon2 float64) float64 {
	const earthRadius = 6371000
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	dLat, dLon := rad(lat2-lat1), rad(lon2-lon1)
	a := math.Pow(math.Sin(dLat/2), 2) + math.Cos(rad(lat1))*math.Cos(rad(lat2))*math.Pow(math.Sin(dLon/2), 2)
	return 2 * earthRadius * math.Asin(math.Sqrt(a))
}

var unaccent = strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ö", "o", "ő", "o", "ú", "u", "ü", "u", "ű", "u")

// fold makes names comparable: lower case, no accents, no punctuation.
func fold(v string) string {
	v = unaccent.Replace(strings.ToLower(v))
	return strings.Join(strings.FieldsFunc(v, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
}

// railMark is the mark for a metro (M) or a suburban railway (H) after a name.
var railMark = regexp.MustCompile(`(?i)\s+(?:M|H|M\s*\+\s*H)$`)

// sameName compares stop names without the marks for a metro (M) or a suburban
// railway (H) that BKK puts at the end, as in "Örs vezér tere M+H".
func sameName(a, b string) bool {
	bare := func(v string) string {
		v = strings.TrimSuffix(fold(v), " h")
		return strings.TrimSuffix(v, " m")
	}
	return bare(a) == bare(b)
}

func head[T any](s []T, n int) []T {
	if len(s) > n {
		return s[:n]
	}
	return s
}
