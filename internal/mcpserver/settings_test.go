package mcpserver

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Triphace/bp-tranzit-mcp/internal/settings"
)

// operator makes the server work by settings as the admin pages store them.
func operator(t *testing.T, s settings.Settings) func(*Options) {
	return func(o *Options) {
		o.Settings = settings.NewSource(func(context.Context) (string, error) { return s.Text(), nil }, time.Now,
			func(err error) { t.Errorf("settings: %v", err) }, func(settings.Settings) {}).Get
	}
}

const notice = `A 4-es és a 6-os villamos adatai ma "hiányosak".`

func TestNoticeGoesWithEveryAnswer(t *testing.T) {
	s := setup(t, 100, operator(t, settings.Settings{State: settings.Notice, Message: notice})).connect(t)
	for tool, args := range map[string]map[string]any{
		"find_stops":     {"query": "Széll Kálmán tér"},
		"nearby_stops":   {"lat": 47.5074, "lon": 19.0241},
		"departures":     {"stop": "Széll Kálmán tér", "line": "6", "minutes": 60},
		"plan_trip":      {"from": "Széll Kálmán tér", "to": "47.4862,19.0703"},
		"plan_trip_card": {"from": "Széll Kálmán tér", "to": "47.4862,19.0703"},
		"service_alerts": {},
	} {
		r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || r.IsError {
			t.Fatalf("%s: %v, %+v", tool, err, r)
		}
		// Programs read the fields or the text, so the notice is in both.
		for where, raw := range map[string]string{"fields": fields(t, r), "text": r.Content[0].(*mcp.TextContent).Text} {
			var answer struct {
				Notice string `json:"service_notice"`
				AsOf   string `json:"as_of"`
			}
			if err := json.Unmarshal([]byte(raw), &answer); err != nil || answer.Notice != notice || answer.AsOf == "" {
				t.Errorf("%s: the %s of the answer hold the notice %q (%v)", tool, where, answer.Notice, err)
			}
		}
	}

	// An answer that failed has no fields, so the notice follows it as text.
	r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "plan_trip", Arguments: map[string]any{"from": "47.5,19.0", "to": "47.5,19.0"}})
	if err != nil || !r.IsError || len(r.Content) != 2 {
		t.Fatalf("a failed call gave %v and %+v", err, r)
	}
	if last := r.Content[1].(*mcp.TextContent).Text; !strings.Contains(last, "operator of BP Tranzit") || !strings.Contains(last, `villamos adatai ma \"hiányosak\".`) {
		t.Errorf("the notice after an error is %q", last)
	}
}

func fields(t *testing.T, r *mcp.CallToolResult) string {
	t.Helper()
	raw, err := json.Marshal(r.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A message that is only kept for later stays with the operator.
func TestNoNoticeWhileTheServerOnlyRuns(t *testing.T) {
	s := setup(t, 100, operator(t, settings.Settings{Message: notice})).connect(t)
	if text, failed := call(t, s, "service_alerts", nil); failed || strings.Contains(text, "service_notice") {
		t.Errorf("answer = %s", text)
	}
	r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "plan_trip", Arguments: map[string]any{"from": "47.5,19.0", "to": "47.5,19.0"}})
	if err != nil || !r.IsError || len(r.Content) != 1 {
		t.Errorf("a failed call gave %v and %+v", err, r)
	}
}

func TestPauseByTheOperator(t *testing.T) {
	cardKnows := regexp.MustCompile("(?i)" + regexp.MustCompile(`SERVER_ERROR = /(.+)/i;`).FindStringSubmatch(tripCard)[1])
	for name, c := range map[string]struct {
		set  settings.Settings
		want string
	}{
		"with a message":    {settings.Settings{State: settings.Paused, Message: notice}, `Message from its operator: "A 4-es és a 6-os villamos adatai ma \"hiányosak\"."`},
		"without a message": {settings.Settings{State: settings.Paused}, pausedText},
	} {
		f := setup(t, 100, operator(t, c.set))
		s := f.connect(t)
		for _, tool := range []string{"service_alerts", "plan_trip_card"} {
			text, failed := call(t, s, tool, map[string]any{"from": "Széll Kálmán tér", "to": "47.4862,19.0703"})
			if !failed || !strings.Contains(text, c.want) || !strings.Contains(text, "paused") {
				t.Errorf("%s, %s: answer = %q", name, tool, text)
			}
			// The card tells the person to try later, not to ask another way.
			if !cardKnows.MatchString(text) {
				t.Errorf("%s: the card takes %q for a mistake in the question", name, text)
			}
		}
		if n := len(f.api.Requests()); n != 0 {
			t.Errorf("%s: %d requests while paused", name, n)
		}
		if !strings.Contains(f.log.String(), `"outcome":"paused"`) || strings.Contains(f.log.String(), "villamos") {
			t.Errorf("%s: log = %s", name, f.log)
		}
	}
}

func TestNetworksBlockedByTheOperator(t *testing.T) {
	f := setup(t, 100, operator(t, settings.Settings{Blocked: []string{"203.0.113.0/24", "2001:db8:1:2::/64"}}))
	web := httptest.NewServer(f.server.Handler(HTTPOptions{Path: "/mcp", BehindProxy: true}))
	defer web.Close()
	for address, want := range map[string]int{
		"203.0.113.7": 403, "::ffff:203.0.113.7": 403, "2001:db8:1:2:3:4:5:6": 403,
		"203.0.114.7": 200, "2001:db8:1:3::1": 200, "203.0.113.7, 198.51.100.1": 200,
	} {
		if resp := post(t, web.URL+"/mcp", callDepartures, map[string]string{"X-Forwarded-For": address}); resp.StatusCode != want {
			t.Errorf("%s got status %d, want %d", address, resp.StatusCode, want)
		}
	}
}
