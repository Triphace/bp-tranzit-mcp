package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const token = "secret-token-0000"

// google stands for the metadata server and for Cloud Logging.
type google struct {
	t       *testing.T
	tokens  int // tokens given out
	asked   []listRequest
	calls   int    // lines with "tool call" that the log holds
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
		g.asked = append(g.asked, req)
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
		from := 0
		if req.PageToken != "" {
			if _, err := fmt.Sscanf(req.PageToken, "from-%d", &from); err != nil {
				g.t.Errorf("pageToken = %q", req.PageToken)
			}
		}
		var entries []string
		for i := from; i < min(from+req.PageSize, g.calls); i++ {
			entries = append(entries, entry(59-i%60, fmt.Sprintf(`{"level":"INFO","msg":"tool call","tool":"departures","client":"Claude-User","outcome":"ok","ms":412,"api_requests_today":%d}`, g.calls-i)))
		}
		next := ""
		if from+req.PageSize < g.calls {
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
	case strings.Contains(req.Filter, `jsonPayload.msg="started"`):
		return `{"entries":[` + entry(0, `{"level":"INFO","msg":"started","version":"0.4.0","port":8080,"paused":false,"daily_limit":500,"count_in_firestore":true,"measure_until":"2027-01-10"}`) + `],"nextPageToken":"more"}`
	}
	g.t.Errorf("unexpected filter: %q", req.Filter)
	return `{}`
}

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
	// The line with a field of an unexpected shape is left out.
	if e := snap.Events; e[0].Network != "203.0.113.7" || e[0].Level != "WARN" || e[1].Msg != "internal error" {
		t.Errorf("events = %+v", e)
	}
	if s := snap.Started; s.Version != "0.4.0" || s.DailyLimit != 500 || s.Paused {
		t.Errorf("started = %+v", s)
	}

	if len(g.asked) != 4 {
		t.Fatalf("%d requests", len(g.asked))
	}
	for _, req := range g.asked {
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
	if g.asked[3].PageSize != 1 {
		t.Errorf("%d starts were asked for", g.asked[3].PageSize)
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
	g.calls = 2*pageSize + 5
	snap, err := logs.Read(context.Background(), since30)
	if err != nil || len(snap.Calls) != g.calls || !snap.Complete {
		t.Fatalf("%d calls, complete %t, %v", len(snap.Calls), snap.Complete, err)
	}
	if snap.Calls[0].Used != float64(g.calls) || snap.Calls[g.calls-1].Used != 1 {
		t.Error("the lines aren't in the order of the pages")
	}

	g.calls = callPages*pageSize + 1
	snap, err = logs.Read(context.Background(), since30)
	if err != nil || len(snap.Calls) != callPages*pageSize || snap.Complete {
		t.Fatalf("%d calls, complete %t, %v", len(snap.Calls), snap.Complete, err)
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
