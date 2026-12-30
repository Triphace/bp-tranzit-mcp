package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	// The metadata server tells a program on Google Cloud its project, and
	// gives it tokens for its account. It is reached without TLS by design.
	metadataURL = "http://metadata.google.internal/computeMetadata/v1"
	loggingURL  = "https://logging.googleapis.com/v2/entries:list"

	pageSize    = 1000 // lines in one answer, the most that Cloud Logging gives
	maxResponse = 8 << 20
	// The calls are read in parts at the same time, each for some days, because
	// one page after the other takes seconds for each.
	callParts, partDays = 6, 5
	// Pages of lines that are read at most: of the calls for each part, and of
	// the other lines. More lines than this are left out, and the pages say so. One
	// read of the log takes 46 requests at most, and Cloud Logging allows a project
	// 60 in a minute: https://docs.cloud.google.com/logging/quotas
	callPages, eventPages, usePages, peoplePages = 6, 3, 5, 1
)

// Line is a line that the transit server wrote to its log. Each kind of line
// fills some of the fields.
type Line struct {
	Time       time.Time `json:"-"`
	Level      string    `json:"level"`
	Msg        string    `json:"msg"`
	Tool       string    `json:"tool"`
	Client     string    `json:"client"`
	CountedAs  string    `json:"counted_as"`
	Outcome    string    `json:"outcome"`
	Why        string    `json:"why"` // the call got no result
	Network    string    `json:"network"`
	Assistant  string    `json:"assistant"`
	Origin     string    `json:"origin"`
	Ms         float64   `json:"ms"`
	Used       float64   `json:"api_requests_today"`
	Version    string    `json:"version"`
	Paused     bool      `json:"paused"`
	DailyLimit float64   `json:"daily_limit"`
	// What the limits for a network address refused, in a line about that.
	OverMinute float64 `json:"calls_over_minute"`
	OverDay    float64 `json:"calls_over_day"`
	Requests   float64 `json:"requests_over_minute"`
	// How many people called on a day, in a line about that.
	Day    string  `json:"day"`
	People float64 `json:"people"`
	// What each assistant used up on that day since the line before.
	Calls       map[string]float64 `json:"calls"`
	BKKRequests map[string]float64 `json:"bkk_requests"`
	Refusals    map[string]float64 `json:"refusals"`
	// How many calls an assistant has on a day, in the line about a start.
	CallsPerDay map[string]float64 `json:"calls_per_day"`
}

// Snapshot is the part of the log that the pages show.
type Snapshot struct {
	Started  *Line  // the last start of the server, if the log holds one
	Calls    []Line // tool calls, newest first
	Events   []Line // warnings and errors, newest first
	People   []Line // numbers of people by day, newest first
	Use      []Line // what the assistants used up, newest first
	Complete bool   // false if some lines weren't read: there are too many, or it took too long
}

// Logs reads the log of a Cloud Run service from Cloud Logging. It works where
// the program runs on Google Cloud, as the account that it runs as there.
type Logs struct {
	service  string
	view     string
	metadata string
	api      string
	http     *http.Client

	mu      sync.Mutex
	project string
	token   string
	expires time.Time
}

// NewLogs returns a reader of the log of a service. With a view it reads only
// through that log view of the project's _Default bucket, so that its account
// needs no access to other logs, such as the platform's log of requests.
func NewLogs(service, view string) *Logs {
	return &Logs{
		service: service, view: view, metadata: metadataURL, api: loggingURL,
		http: &http.Client{
			Timeout: 20 * time.Second,
			// A redirect could send the token to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Read returns the lines since a time. What it couldn't read in time is left
// out, as long as it has the newest lines.
func (l *Logs) Read(ctx context.Context, since time.Time) (*Snapshot, error) {
	q, err := l.query(ctx, since)
	if err != nil {
		return nil, err
	}
	type part struct {
		filter      string
		size, pages int
		older       bool // the pages are right without it, but for older days
		lines       []Line
		complete    bool
	}
	events := &part{filter: `jsonPayload.level=("WARN" OR "ERROR")`, size: pageSize, pages: eventPages}
	people := &part{filter: `jsonPayload.msg="people of the day"`, size: pageSize, pages: peoplePages}
	use := &part{filter: `jsonPayload.msg="use of the day"`, size: pageSize, pages: usePages}
	started := &part{filter: startedFilter, size: 1, pages: 1}
	parts := []*part{events, people, use, started}
	for i := range callParts { // the newest first
		filter := `jsonPayload.msg="tool call"`
		if i > 0 {
			filter = fmt.Sprintf("timestamp<%q\n", stamp(since.AddDate(0, 0, (callParts-i)*partDays))) + filter
		}
		if i < callParts-1 {
			filter = fmt.Sprintf("timestamp>=%q\n", stamp(since.AddDate(0, 0, (callParts-1-i)*partDays))) + filter
		}
		parts = append(parts, &part{filter: filter, size: pageSize, pages: callPages, older: i > 0})
	}

	var group errgroup.Group
	for _, p := range parts {
		group.Go(func() error {
			var err error
			p.lines, p.complete, err = l.lines(ctx, q, p.filter, p.size, p.pages)
			if len(p.lines) > 0 || p.older {
				return nil
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	snap := &Snapshot{Events: events.lines, People: people.lines, Use: use.lines, Complete: true}
	for _, p := range parts[4:] {
		snap.Calls = append(snap.Calls, p.lines...)
	}
	for _, p := range parts {
		snap.Complete = snap.Complete && p.complete
	}
	if len(started.lines) > 0 {
		snap.Started = &started.lines[0]
	}
	return snap, nil
}

const startedFilter = `jsonPayload.msg="started"`

// Started returns the last start of the server since a time, or nil if the log
// holds none. It is much quicker than Read.
func (l *Logs) Started(ctx context.Context, since time.Time) (*Line, error) {
	q, err := l.query(ctx, since)
	if err != nil {
		return nil, err
	}
	lines, _, err := l.lines(ctx, q, startedFilter, 1, 1)
	if len(lines) == 0 {
		return nil, err
	}
	return &lines[0], nil
}

// query is what all requests for lines have in common.
type query struct {
	token, from, filter string
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (l *Logs) query(ctx context.Context, since time.Time) (query, error) {
	project, token, err := l.account(ctx)
	if err != nil {
		return query{}, err
	}
	from := "projects/" + project
	if l.view != "" {
		from += "/locations/global/buckets/_Default/views/" + l.view
	}
	// The server writes to standard error. Lines of a filter are joined by AND.
	filter := fmt.Sprintf("resource.type=\"cloud_run_revision\"\nresource.labels.service_name=%q\nlog_id(\"run.googleapis.com/stderr\")\ntimestamp>=%q\n",
		l.service, stamp(since))
	return query{token, from, filter}, nil
}

// lines returns the lines that pass a filter, newest first, and whether these
// are all of them. With an error it returns those that it got before.
func (l *Logs) lines(ctx context.Context, q query, filter string, size, pages int) (lines []Line, complete bool, err error) {
	next := ""
	for range pages {
		body, err := json.Marshal(map[string]any{
			"resourceNames": []string{q.from}, "filter": q.filter + filter, "orderBy": "timestamp desc", "pageSize": size, "pageToken": next,
		})
		if err != nil {
			return lines, false, err
		}
		var page struct {
			Entries []struct {
				Timestamp time.Time       `json:"timestamp"`
				Payload   json.RawMessage `json:"jsonPayload"`
			} `json:"entries"`
			Next string `json:"nextPageToken"`
		}
		// Only the fields that are used, so that the answer stays small.
		status, err := l.call(ctx, http.MethodPost, l.api+"?fields=entries(timestamp,jsonPayload),nextPageToken", "Authorization", "Bearer "+q.token, body, &page)
		if status == http.StatusUnauthorized {
			l.mu.Lock()
			l.expires = time.Time{} // get a new token next time
			l.mu.Unlock()
		}
		if err != nil {
			return lines, false, fmt.Errorf("cloud logging: %w", err)
		}
		for _, e := range page.Entries {
			line := Line{Time: e.Timestamp}
			// A line of an unexpected shape is left out, not shown wrongly.
			if json.Unmarshal(e.Payload, &line) == nil {
				lines = append(lines, line)
			}
		}
		if next = page.Next; next == "" || size == 1 {
			return lines, true, nil
		}
	}
	return lines, false, nil
}

var projectID = regexp.MustCompile(`^[a-z0-9.:\-]{1,100}$`)

// account returns the project that the program runs in, and a token for the
// account that it runs as.
func (l *Logs) account(ctx context.Context) (project, token string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.project == "" {
		var id string
		if _, err := l.call(ctx, http.MethodGet, l.metadata+"/project/project-id", "Metadata-Flavor", "Google", nil, &id); err != nil {
			return "", "", fmt.Errorf("metadata server: %w", err)
		}
		if !projectID.MatchString(id) {
			return "", "", errors.New("metadata server: the project has an unexpected name")
		}
		l.project = id
	}
	if !time.Now().Before(l.expires) {
		var t struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"` // seconds
		}
		if _, err := l.call(ctx, http.MethodGet, l.metadata+"/instance/service-accounts/default/token", "Metadata-Flavor", "Google", nil, &t); err != nil {
			return "", "", fmt.Errorf("metadata server: %w", err)
		}
		if t.AccessToken == "" {
			return "", "", errors.New("metadata server: the answer holds no token")
		}
		l.token = t.AccessToken
		l.expires = time.Now().Add(time.Duration(t.ExpiresIn)*time.Second - time.Minute)
	}
	return l.project, l.token, nil
}

var statusWord = regexp.MustCompile(`^[A-Z_]{1,40}$`)

// call sends a request with one header, and reads the answer into out: as text
// if out is a *string, or else as JSON. Its errors never hold the header or the
// body of the answer, which can hold a token.
func (l *Logs) call(ctx context.Context, method, url, header, value string, body []byte, out any) (status int, err error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("the request can't be made")
	}
	req.Header.Set(header, value)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := l.http.Do(req)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			return 0, errors.New("no answer in time")
		}
		return 0, errors.New("can't be reached")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return resp.StatusCode, errors.New("the answer can't be read")
	}
	if resp.StatusCode != http.StatusOK {
		// Google's APIs explain a failure with a word such as PERMISSION_DENIED.
		var failure struct {
			Error struct {
				Status string `json:"status"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &failure) == nil && statusWord.MatchString(failure.Error.Status) {
			return resp.StatusCode, fmt.Errorf("status %d (%s)", resp.StatusCode, failure.Error.Status)
		}
		return resp.StatusCode, fmt.Errorf("status %d", resp.StatusCode)
	}
	if text, ok := out.(*string); ok {
		*text = string(bytes.TrimSpace(raw))
		return resp.StatusCode, nil
	}
	if json.Unmarshal(raw, out) != nil {
		return resp.StatusCode, errors.New("the answer can't be read")
	}
	return resp.StatusCode, nil
}
