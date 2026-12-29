package futar

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// envelope is the wrapper around every FUTÁR response.
type envelope[T any] struct {
	Code   int    `json:"code"`
	Status string `json:"status"`
	Data   T      `json:"data"`
}

// Entry is a single-object response together with the objects it refers to.
type Entry[T any] struct {
	Entry         *T         `json:"entry"`
	LimitExceeded bool       `json:"limitExceeded"`
	References    References `json:"references"`
}

// List is a list response together with the objects it refers to.
type List[T any] struct {
	List          []T        `json:"list"`
	LimitExceeded bool       `json:"limitExceeded"`
	References    References `json:"references"`
}

// complete reports whether the response holds its entry or list. One without
// says nothing, which is not the same as an empty result.
func (e *Entry[T]) complete() bool { return e.Entry != nil }

func (l *List[T]) complete() bool { return l.List != nil }

// References holds the objects a response refers to, keyed by ID. This is the
// shape of the "otp" dialect.
type References struct {
	Alerts map[string]Alert `json:"alerts"`
	Routes map[string]Route `json:"routes"`
	Stops  map[string]Stop  `json:"stops"`
	Trips  map[string]Trip  `json:"trips"`
}

// Route is a line, such as tram 6.
type Route struct {
	ShortName string `json:"shortName"`
	LongName  string `json:"longName"`
	Type      string `json:"type"`
}

// Stop is a platform or, when LocationType is 1, a station that groups platforms.
type Stop struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Lat             float64  `json:"lat"`
	Lon             float64  `json:"lon"`
	LocationType    int      `json:"locationType"`
	ParentStationID string   `json:"parentStationId"`
	PlatformCode    string   `json:"platformCode"`
	RouteIDs        []string `json:"routeIds"`
}

// Trip is one run of a vehicle along a route.
type Trip struct {
	RouteID              string `json:"routeId"`
	Headsign             string `json:"tripHeadsign"`
	WheelchairAccessible bool   `json:"wheelchairAccessible"`
}

// Search lists the IDs that match a search. The objects are in the references.
type Search struct {
	AlertIDs []string `json:"alertIds"`
	StopIDs  []string `json:"stopIds"`
}

// Board is the departure board of a stop.
type Board struct {
	StopID    string     `json:"stopId"`
	StopTimes []StopTime `json:"stopTimes"`
}

// StopTime is one line of a departure board. Times are Unix seconds, and zero
// when the API leaves them out.
type StopTime struct {
	TripID             string `json:"tripId"`
	StopID             string `json:"stopId"`
	Headsign           string `json:"stopHeadsign"`
	Departure          int64  `json:"departureTime"`
	PredictedDeparture int64  `json:"predictedDepartureTime"`
	PickupAllowed      *bool  `json:"pickupAllowed"`
	MayRequireBooking  bool   `json:"mayRequireBooking"`
	Uncertain          bool   `json:"uncertain"`
	// Canceled isn't in the OpenAPI description, but the live API sends it.
	Canceled bool `json:"canceled"`
}

// TranslatedString is a text in one or more languages.
type TranslatedString struct {
	Some         string            `json:"someTranslation"`
	Translations map[string]string `json:"translations"`
}

// In returns the text in lang, or in any language when lang is missing.
func (t *TranslatedString) In(lang string) string {
	if t == nil {
		return ""
	}
	if s := t.Translations[lang]; s != "" {
		return s
	}
	return t.Some
}

// Alert is a disruption or diversion. Start and End are Unix seconds, and zero
// when open-ended.
type Alert struct {
	Start       int64             `json:"start"`
	End         int64             `json:"end"`
	Header      *TranslatedString `json:"header"`
	Description *TranslatedString `json:"description"`
	URL         *TranslatedString `json:"url"`
	RouteIDs    []string          `json:"routeIds"`
}

// PlanResult is the outcome of a trip planning request: a plan or an error.
type PlanResult struct {
	Plan  *Plan      `json:"plan"`
	Error *PlanError `json:"error"`
}

// PlanError tells why the planner has no plan.
type PlanError struct {
	Message string `json:"message"` // a word such as PATH_NOT_FOUND
	NoPath  bool   `json:"noPath"`
}

// Plan holds the trip options.
type Plan struct {
	Itineraries []Itinerary `json:"itineraries"`
}

// Itinerary is one trip option.
type Itinerary struct {
	Start        Millis  `json:"startTime"`
	End          Millis  `json:"endTime"`
	Transfers    int     `json:"transfers"`
	WalkDistance float64 `json:"walkDistance"` // metres
	Legs         []Leg   `json:"legs"`
}

// Leg is one part of a trip: a walk or a ride.
type Leg struct {
	Mode            string   `json:"mode"`
	Start           Millis   `json:"startTime"`
	End             Millis   `json:"endTime"`
	Distance        float64  `json:"distance"` // metres
	RouteShortName  string   `json:"routeShortName"`
	RouteColor      string   `json:"routeColor"` // RRGGBB
	Headsign        string   `json:"headsign"`
	RequiresBooking bool     `json:"requiresBooking"`
	From            Place    `json:"from"`
	To              Place    `json:"to"`
	DepartureDelay  int      `json:"departureDelay"` // seconds
	RealTime        bool     `json:"realTime"`
	AlertIDs        []string `json:"alertIds"`
}

// Place is an end of a leg.
type Place struct {
	Name         string `json:"name"`
	PlatformCode string `json:"platformCode"`
}

// Millis is a time that the API sends as Unix milliseconds. The OpenAPI
// description calls these fields date-time strings, so both forms are accepted.
type Millis struct{ time.Time }

// UnmarshalJSON implements json.Unmarshaler.
func (m *Millis) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
		m.Time = time.UnixMilli(ms)
		return nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return fmt.Errorf("time is neither Unix milliseconds nor RFC 3339: %w", err)
	}
	m.Time = t
	return nil
}

var _ json.Unmarshaler = (*Millis)(nil)
