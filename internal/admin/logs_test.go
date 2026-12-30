package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const token = "secret-token-0000"

// google stands for the metadata server and for Cloud Logging.
type google struct {
	t       *testing.T
	tokens  int // tokens given out
	mu      sync.Mutex
	asked   []listRequest
	calls   int    // lines with "tool call" of the last days that the log holds
	older   int    // and of the days before
	fails   string // requests whose filter or page token holds this are refused
	failure string // what Cloud Logging answers instead
	status  int    // with this status
}

type listRequest struct {
	ResourceNames []string `json:"resourceNames"`
	Filter        string   `json:"filter"`
	OrderBy       string   `json:"orderBy"`
	PageSize      int      `json:"pageSize"`
	PageToken     string   `json:"pageToken"`
}

func (g *google) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /metadata/project/project-id":
		if r.Header.Get("Metadata-Flavor") != "Google" {
			g.t.Error("the metadata server was asked without its header")
		}
		_, _ = io.WriteString(w, "my-project\n")
	case "GET /metadata/instance/service-accounts/default/token":
		g.tokens++
		_, _ = io.WriteString(w, `{"access_token":"`+token+`","expires_in":3599,"token_type":"Bearer"}`)
	case "POST /entries:list":
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			g.t.Errorf("Authorization = %q", got)
		}
		if got := r.URL.Query().Get("fields"); got != "entries(timestamp,jsonPayload),nextPageToken" {
			g.t.Errorf("fields = %q", got)
		}
		var req listRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			g.t.Error(err)
		}
		g.mu.Lock()
		g.asked = append(g.asked, req)
		g.mu.Unlock()
		if g.fails != "" && strings.Contains(req.Filter+req.PageToken, g.fails) {
			http.Error(w, `{"error":{"status":"RESOURCE_EXHAUSTED"}}`, http.StatusTooManyRequests)
			return
		}
		if g.failure != "" {
			http.Error(w, g.failure, g.status)
			return
		}
		_, _ = io.WriteString(w, g.page(req))
	default:
		g.t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

// page answers a request as Cloud Logging does: lines newest first, and a token
// while there are more.
func (g *google) page(req listRequest) string {
	entry := func(minute int, payload string) string {
		return fmt.Sprintf(`{"timestamp":"2026-12-24T10:%02d:00.5Z","jsonPayload":%s}`, minute, payload)
	}
	switch {
	case strings.Contains(req.Filter, `jsonPayload.msg="tool call"`):
		from, calls := 0, g.calls
		if strings.Contains(req.Filter, "timestamp<") {
			calls = 0
			if strings.Contains(req.Filter, olderPart) {
				calls = g.older
			}
		}
		if req.PageToken != "" {
			if _, err := fmt.Sscanf(req.PageToken, "from-%d", &from); err != nil {
				g.t.Errorf("pageToken = %q", req.PageToken)
			}
		}
		var entries []string
		for i := from; i < min(from+req.PageSize, calls); i++ {
			entries = append(entries, entry(59-i%60, fmt.Sprintf(`{"level":"INFO","msg":"tool call","tool":"departures","client":"Claude-User","outcome":"ok","ms":412,"api_requests_today":%d}`, calls-i)))
		}
		next := ""
		if from+req.PageSize < calls {
			next = fmt.Sprintf(`,"nextPageToken":"from-%d"`, from+req.PageSize)
		}
		return `{"entries":[` + strings.Join(entries, ",") + `]` + next + `}`
	case strings.Contains(req.Filter, `jsonPayload.level=("WARN" OR "ERROR")`):
		return `{"entries":[` +
			entry(30, `{"level":"WARN","msg":"caller over the daily limit","client":"Python-urllib","network":"203.0.113.7"}`) + "," +
			entry(20, `{"level":"ERROR","msg":"BKK API error","tool":{"odd":"shape"}}`) + "," +
			entry(10, `{"level":"ERROR","msg":"internal error","tool":"plan_trip","error":"no route"}`) + `]}`
	case strings.Contains(req.Filter, `jsonPayload.msg="people of the day"`):
		return `{"entries":[` + entry(5, `{"level":"INFO","msg":"people of the day","assistant":"ChatGPT","day":"2026-12-23","people":12}`) + `]}`
	case strings.Contains(req.Filter, `jsonPayload.msg="use of the day"`):
		return `{"entries":[` + entry(4, `{"level":"INFO","msg":"use of the day","day":"2026-12-24","calls":{"Claude":3},"bkk_requests":{"Claude":4,"other":1},"refusals":{}}`) + `]}`
	case strings.Contains(req.Filter, `jsonPayload.msg="started"`):
		return `{"entries":[` + entry(0, `{"level":"INFO","msg":"started","version":"0.4.0","port":8080,"paused":false,"daily_limit":500,"calls_per_day":{"Claude":3000,"each":100},"count_in_firestore":true,"measure_until":"2027-01-10"}`) + `],"nextPageToken":"more"}`
	}
	g.t.Errorf("unexpected filter: %q", req.Filter)
	return `{}`
}

// olderPart is in the filter of the part of the calls before the last days.
const olderPart = `timestamp<"2026-12-19T23:00:00Z"`

func newGoogle(t *testing.T, view string) (*google, *Logs) {
	g := &google{t: t, calls: 3}
	web := httptest.NewServer(g)
	t.Cleanup(web.Close)
	logs := NewLogs("bp-tranzit-mcp", view)
	logs.metadata, logs.api = web.URL+"/metadata", web.URL+"/entries:list"
	return g, logs
}

var since30 = time.Date(2026, 11, 24, 23, 0, 0, 0, time.UTC)

func TestLogsReadsTheLinesOfTheServer(t *testing.T) {
	g, logs := newGoogle(t, "")
	snap, err := logs.Read(context.Background(), since30)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Complete || len(snap.Calls) != 3 || len(snap.Events) != 2 || snap.Started == nil {
		t.Fatalf("snapshot = %+v", snap)
	}
	first := snap.Calls[0]
	if first.Tool != "departures" || first.Client != "Claude-User" || first.Outcome != "ok" || first.Ms != 412 || first.Used != 3 ||
		!first.Time.Equal(time.Date(2026, 12, 24, 10, 59, 0, 500_000_000, time.UTC)) {
		t.Errorf("first call = %+v", first)
	}
	if p := snap.People; len(p) != 1 || p[0].Day != "2026-12-23" || p[0].People != 12 {
		t.Errorf("people = %+v", p)
	}
	if u := snap.Use; len(u) != 1 || u[0].Day != "2026-12-24" || u[0].Calls["Claude"] != 3 || u[0].BKKRequests["other"] != 1 {
		t.Errorf("use = %+v", u)
	}
	// The line with a field of an unexpected shape is left out.
	if e := snap.Events; e[0].Network != "203.0.113.7" || e[0].Level != "WARN" || e[1].Msg != "internal error" {
		t.Errorf("events = %+v", e)
	}
	if s := snap.Started; s.Version != "0.4.0" || s.DailyLimit != 500 || s.Paused || s.CallsPerDay["Claude"] != 3000 {
		t.Errorf("started = %+v", s)
	}

	if len(g.asked) != callParts+4 {
		t.Fatalf("%d requests", len(g.asked))
	}
	starts := 0
	for _, req := range g.asked {
		if req.PageSize == 1 {
			starts++
		}
		if len(req.ResourceNames) != 1 || req.ResourceNames[0] != "projects/my-project" || req.OrderBy != "timestamp desc" {
			t.Errorf("request = %+v", req)
		}
		// Only the server's own log: the platform's log of requests holds
		// network addresses and the path of the server.
		for _, line := range []string{
			`resource.type="cloud_run_revision"`, `resource.labels.service_name="bp-tranzit-mcp"`,
			`log_id("run.googleapis.com/stderr")`, `timestamp>="2026-11-24T23:00:00Z"`,
		} {
			if !strings.Contains(req.Filter, line+"\n") {
				t.Errorf("the filter has no line %s:\n%s", line, req.Filter)
			}
		}
	}
	if starts != 1 {
		t.Errorf("%d requests for one line, the last start", starts)
	}
}

func TestLogsReadsThroughAView(t *testing.T) {
	g, logs := newGoogle(t, "transit-admin")
	if _, err := logs.Read(context.Background(), since30); err != nil {
		t.Fatal(err)
	}
	for _, req := range g.asked {
		if want := "projects/my-project/locations/global/buckets/_Default/views/transit-admin"; len(req.ResourceNames) != 1 || req.ResourceNames[0] != want {
			t.Errorf("read from %v, want %s", req.ResourceNames, want)
		}
	}
}

func TestLogsFollowsPagesUpToALimit(t *testing.T) {
	g, logs := newGoogle(t, "")
	g.calls, g.older = 2*pageSize+5, pageSize+1
	snap, err := logs.Read(context.Background(), since30)
	if err != nil || len(snap.Calls) != g.calls+g.older || !snap.Complete {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
	if snap.Calls[0].Used != float64(g.calls) || snap.Calls[g.calls-1].Used != 1 || snap.Calls[g.calls].Used != float64(g.older) {
		t.Error("the lines aren't in the order of the parts and pages")
	}

	g.calls, g.older = callPages*pageSize+1, 0
	snap, err = logs.Read(context.Background(), since30)
	if err != nil || len(snap.Calls) != callPages*pageSize || snap.Complete {
		t.Fatalf("%d calls, complete %t, %v", len(snap.Calls), snap.Complete, err)
	}
	// Cloud Logging allows a project 60 requests in a minute.
	if most := callParts*callPages + eventPages + usePages + peoplePages + 1; most > 50 {
		t.Errorf("one read can take %d requests", most)
	}
}

// The parts of the calls must neither leave out a time nor have one twice.
func TestLogsReadsTheCallsOfEveryDayOnce(t *testing.T) {
	g, logs := newGoogle(t, "")
	if _, err := logs.Read(context.Background(), since30); err != nil {
		t.Fatal(err)
	}
	bound := regexp.MustCompile(`timestamp(>=|<)"([^"]+)"`)
	const open = "no end"
	var parts [][2]string
	for _, req := range g.asked {
		if !strings.Contains(req.Filter, `"tool call"`) {
			continue
		}
		part := [2]string{"", open}
		for _, m := range bound.FindAllStringSubmatch(req.Filter, -1) {
			if m[1] == "<" {
				part[1] = m[2]
			} else {
				part[0] = max(part[0], m[2])
			}
		}
		parts = append(parts, part)
	}
	slices.SortFunc(parts, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	if len(parts) != callParts || parts[0][0] != "2026-11-24T23:00:00Z" || parts[len(parts)-1][1] != open {
		t.Fatalf("parts = %v", parts)
	}
	for i := range parts[1:] {
		if parts[i][1] != parts[i+1][0] || parts[i][0] >= parts[i][1] {
			t.Errorf("part %d ends at %s, the next begins at %s", i, parts[i][1], parts[i+1][0])
		}
	}
}

func TestLogsKeepsWhatItCouldRead(t *testing.T) {
	g, logs := newGoogle(t, "")
	g.calls, g.older = 2*pageSize, 5
	for fails, want := range map[string]int{
		fmt.Sprintf("from-%d", pageSize): pageSize + 5, // the second page of the last days
		olderPart:                        2 * pageSize, // the days before
	} {
		g.fails = fails
		snap, err := logs.Read(context.Background(), since30)
		if err != nil || snap.Complete || len(snap.Calls) != want {
			t.Errorf("without %s: %v", fails, err)
		}
	}
	for _, fails := range []string{`"WARN"`, `"started"`, `"people of the day"`, `"use of the day"`} {
		g.fails = fails
		if _, err := logs.Read(context.Background(), since30); err == nil || !strings.Contains(err.Error(), "RESOURCE_EXHAUSTED") {
			t.Errorf("without %s: error %v", fails, err)
		}
	}
}

func TestLogsFindsTheLastStart(t *testing.T) {
	g, logs := newGoogle(t, "")
	started, err := logs.Started(context.Background(), since30)
	if err != nil || started == nil || started.DailyLimit != 500 || len(g.asked) != 1 || g.asked[0].PageSize != 1 {
		t.Errorf("started = %+v, %v after %d requests", started, err, len(g.asked))
	}
	g.fails = `"started"`
	if started, err := logs.Started(context.Background(), since30); started != nil || err == nil {
		t.Errorf("a failure gives %+v, %v", started, err)
	}
}

func TestLogsErrorsHoldNoToken(t *testing.T) {
	g, logs := newGoogle(t, "")
	g.failure, g.status = `{"error":{"code":403,"message":"token `+token+` may not read","status":"PERMISSION_DENIED"}}`, http.StatusForbidden
	_, err := logs.Read(context.Background(), since30)
	if err == nil || err.Error() != "cloud logging: status 403 (PERMISSION_DENIED)" {
		t.Fatalf("error = %v", err)
	}

	g.failure, g.status = "<html>"+token+"</html>", http.StatusBadGateway
	if _, err := logs.Read(context.Background(), since30); err == nil || err.Error() != "cloud logging: status 502" {
		t.Fatalf("error = %v", err)
	}
}

func TestLogsGetsANewTokenWhenItsTokenIsRefused(t *testing.T) {
	g, logs := newGoogle(t, "")
	if _, err := logs.Read(context.Background(), since30); err != nil || g.tokens != 1 {
		t.Fatalf("%d tokens, %v", g.tokens, err)
	}
	if _, err := logs.Read(context.Background(), since30); err != nil || g.tokens != 1 {
		t.Fatalf("a token is used once only: %d tokens, %v", g.tokens, err)
	}
	g.failure, g.status = `{"error":{"status":"UNAUTHENTICATED"}}`, http.StatusUnauthorized
	if _, err := logs.Read(context.Background(), since30); err == nil {
		t.Fatal("a refusal is no error")
	}
	g.failure = ""
	if _, err := logs.Read(context.Background(), since30); err != nil || g.tokens != 2 {
		t.Fatalf("%d tokens, %v", g.tokens, err)
	}
}

func TestLogsDoesNotFollowARedirect(t *testing.T) {
	var got string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Get("Authorization") }))
	defer other.Close()
	g, logs := newGoogle(t, "")
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer moved.Close()
	logs.api = moved.URL
	if _, err := logs.Read(context.Background(), since30); err == nil || got != "" || len(g.asked) != 0 {
		t.Errorf("error %v, another host got %q", err, got)
	}
}
