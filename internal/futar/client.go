// Package futar is a small read-only client for the BKK FUTÁR API, the public
// API for live public transport data in Budapest.
//
// The API and its terms are described at https://opendata.bkk.hu/data-sources.
package futar

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is the address of the live API.
const DefaultBaseURL = "https://futar.bkk.hu/api/query/v1/ws"

const (
	apiVersion      = "4"
	requestTimeout  = 8 * time.Second
	maxResponseSize = 8 << 20
)

// ErrorKind tells what went wrong with a request.
type ErrorKind int

// The kinds of Error.
const (
	KindUnavailable  ErrorKind = iota // network failure, timeout or server error
	KindUnauthorized                  // the API key is missing, pending or blocked
	KindRateLimited                   // the API asked us to slow down
	KindInvalid                       // the API refused the parameters
	KindNotFound                      // no such stop, or no route between two places
	KindBadResponse                   // the response wasn't what we expected
)

// Error is a failed API request. It never holds the request URL or the response
// body, because both can contain the API key.
type Error struct {
	Kind   ErrorKind
	Status string // the API's own status word, if it sent one
	Field  string // the part of the response that couldn't be read, if known
}

func (e *Error) Error() string {
	msg := map[ErrorKind]string{
		KindUnavailable:  "the BKK FUTÁR API is unavailable",
		KindUnauthorized: "the BKK FUTÁR API refused the API key",
		KindRateLimited:  "the BKK FUTÁR API is rate limiting requests",
		KindInvalid:      "the BKK FUTÁR API refused the request",
		KindNotFound:     "the BKK FUTÁR API found nothing",
		KindBadResponse:  "the BKK FUTÁR API sent an unexpected response",
	}[e.Kind]
	if e.Status != "" {
		msg += " (" + e.Status + ")"
	}
	if e.Field != "" {
		msg += " in " + e.Field
	}
	return msg
}

// IsKind reports whether err is an *Error of the given kind.
func IsKind(err error, kind ErrorKind) bool {
	var e *Error
	return errors.As(err, &e) && e.Kind == kind
}

// Client calls the FUTÁR API. It is safe for concurrent use.
type Client struct {
	baseURL   string
	key       string
	userAgent string
	admit     func(context.Context) error
	http      *http.Client
	outage    *outage
}

// Options configures a Client.
type Options struct {
	BaseURL string // DefaultBaseURL if empty
	APIKey  string
	Version string // of this program, sent to the API
	// Admit is called before every request. The request isn't sent when it
	// returns an error, which is passed on to the caller.
	Admit func(context.Context) error
	Now   func() time.Time // time.Now if nil
}

// New returns a Client.
func New(o Options) *Client {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.Admit == nil {
		o.Admit = func(context.Context) error { return nil }
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Client{
		outage:    &outage{now: o.Now, endpoints: map[string]*endpointState{}},
		baseURL:   o.BaseURL,
		key:       o.APIKey,
		userAgent: "bp-tranzit-mcp/" + o.Version,
		admit:     o.Admit,
		http: &http.Client{
			Timeout: requestTimeout,
			// A redirect could send the key to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Search finds stops whose name matches query.
func (c *Client) Search(ctx context.Context, query string) (*Entry[Search], error) {
	return get[Entry[Search]](ctx, c, "search", url.Values{"query": {query}})
}

// StopsNear lists the stops around a point.
func (c *Client) StopsNear(ctx context.Context, lat, lon float64, radius int) (*List[Stop], error) {
	return get[List[Stop]](ctx, c, "stops-for-location", url.Values{
		"lat":    {formatCoord(lat)},
		"lon":    {formatCoord(lon)},
		"radius": {strconv.Itoa(radius)},
	})
}

// Board returns the departures of a stop within the given number of minutes. A
// zero start means now.
func (c *Client) Board(ctx context.Context, stopID string, start time.Time, minutes, limit int) (*Entry[Board], error) {
	params := url.Values{
		"stopId":         {stopID},
		"minutesBefore":  {"0"},
		"minutesAfter":   {strconv.Itoa(minutes)},
		"limit":          {strconv.Itoa(limit)},
		"onlyDepartures": {"true"},
	}
	if !start.IsZero() {
		params.Set("time", strconv.FormatInt(start.Unix(), 10))
	}
	return get[Entry[Board]](ctx, c, "arrivals-and-departures-for-stop", params)
}

// PlanRequest describes a trip. From and To are "lat,lon" pairs or stop
// vertices such as "BKK:CSF00195".
type PlanRequest struct {
	From, To   string
	Time       time.Time // in the API's time zone, Europe/Budapest
	ArriveBy   bool
	Wheelchair bool
	Max        int
}

// Plan returns trip options. When the planner has none, the error is of the
// kind KindNotFound, and its Status tells why.
func (c *Client) Plan(ctx context.Context, r PlanRequest) (*Entry[PlanResult], error) {
	data, err := get[Entry[PlanResult]](ctx, c, "plan-trip", url.Values{
		"fromPlace":      {r.From},
		"toPlace":        {r.To},
		"mode":           {"TRANSIT,WALK"},
		"date":           {r.Time.Format("2006-01-02")},
		"time":           {r.Time.Format("15:04")},
		"arriveBy":       {strconv.FormatBool(r.ArriveBy)},
		"wheelchair":     {strconv.FormatBool(r.Wheelchair)},
		"numItineraries": {strconv.Itoa(r.Max)},
	})
	if err != nil {
		return nil, err
	}
	// The planner can report an error inside an answer that says OK.
	if e := data.Entry.Error; e != nil {
		err := apiError(e.Message)
		if e.NoPath {
			err.Kind = KindNotFound
		}
		return nil, err
	}
	if data.Entry.Plan == nil {
		return nil, &Error{Kind: KindBadResponse}
	}
	return data, nil
}

// Alerts returns all alerts that aren't over yet.
func (c *Client) Alerts(ctx context.Context) (*Entry[Search], error) {
	return get[Entry[Search]](ctx, c, "alert-search", url.Values{"query": {""}})
}

func formatCoord(v float64) string { return strconv.FormatFloat(v, 'f', 6, 64) }

var statusWord = regexp.MustCompile(`^[A-Z_]{1,40}$`)

func get[T any](ctx context.Context, c *Client, endpoint string, params url.Values) (*T, error) {
	if err := c.outage.check(endpoint); err != nil {
		return nil, err // before it counts for the day
	}
	if err := c.admit(ctx); err != nil {
		return nil, err
	}
	params.Set("key", c.key)
	params.Set("version", apiVersion)
	params.Set("appVersion", c.userAgent)
	params.Set("includeReferences", "true")
	u := c.baseURL + "/otp/api/where/" + endpoint + "?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, &Error{Kind: KindInvalid}
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		c.noAnswer(ctx, endpoint)
		return nil, &Error{Kind: KindUnavailable} // err holds the URL, and so the key
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		c.outage.answered(endpoint)
		return nil, &Error{Kind: KindUnauthorized}
	case resp.StatusCode == http.StatusTooManyRequests:
		c.outage.limited()
		return nil, &Error{Kind: KindRateLimited}
	case resp.StatusCode >= 500:
		c.noAnswer(ctx, endpoint)
		return nil, &Error{Kind: KindUnavailable}
	}
	var body envelope[json.RawMessage]
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseSize)).Decode(&body); err != nil {
		c.noAnswer(ctx, endpoint) // cut off, or a page that says that the API is down
		return nil, &Error{Kind: KindBadResponse}
	}
	c.outage.answered(endpoint)
	if resp.StatusCode != http.StatusOK || body.Code != http.StatusOK {
		return nil, apiError(body.Status)
	}
	var data T
	if err := json.Unmarshal(body.Data, &data); err != nil {
		return nil, &Error{Kind: KindBadResponse, Field: fieldOf(err, reflect.TypeFor[T]())}
	}
	if c, ok := any(&data).(interface{ complete() bool }); ok && !c.complete() {
		return nil, &Error{Kind: KindBadResponse}
	}
	return &data, nil
}

// noAnswer notes that the API didn't answer, unless the caller gave up first.
func (c *Client) noAnswer(ctx context.Context, endpoint string) {
	if ctx.Err() == nil {
		c.outage.failed(endpoint)
	}
}

// fieldOf returns the place of the value that didn't have the expected type, in
// the names of model, the type that was read into. Keys of objects and positions
// in lists come from the response, and can tell which stop was asked: they
// become "*". The rest of the error can hold values from the response too.
func fieldOf(err error, model reflect.Type) string {
	var e *json.UnmarshalTypeError
	if !errors.As(err, &e) || e.Field == "" {
		return ""
	}
	known := make(map[string]bool)
	fieldNames(model, known, make(map[reflect.Type]bool))
	var parts []string
	for part := range strings.SplitSeq(e.Field, ".") {
		if !known[part] {
			part = "*"
		}
		if part != "*" || len(parts) == 0 || parts[len(parts)-1] != "*" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, ".")
}

// fieldNames collects the JSON names of the fields of t and of all that it holds.
func fieldNames(t reflect.Type, into map[string]bool, seen map[reflect.Type]bool) {
	if seen[t] {
		return
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		fieldNames(t.Elem(), into, seen)
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" {
				into[name] = true
			}
			fieldNames(f.Type, into, seen)
		}
	}
}

func apiError(status string) *Error {
	if !statusWord.MatchString(status) {
		return &Error{Kind: KindBadResponse}
	}
	e := &Error{Kind: KindInvalid, Status: status}
	switch status {
	case "NOT_FOUND", "PATH_NOT_FOUND", "NO_TRANSIT_TIMES", "NOT_OPERATING", "OUTSIDE_BOUNDS",
		"TOO_CLOSE", "LOCATION_NOT_ACCESSIBLE":
		e.Kind = KindNotFound
	case "REQUEST_TIMEOUT", "UNKNOWN_ERROR", "ERROR_NO_GRAPH", "PLANNER_SERVICE_UNAVAILABLE",
		"SYSTEM_ERROR", "GRAPH_UNAVAILABLE":
		e.Kind = KindUnavailable
	}
	return e
}
