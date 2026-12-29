package mcpserver

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/futartest"
)

type measuredLine struct {
	Msg, Method, Tool, Agent, Network, Refused string
	ClientInfo                                 string `json:"client_info"`
	Headers, Meta                              map[string]string
	APIRequests                                int `json:"api_requests"`
}

func measuredLines(t *testing.T, log string) []measuredLine {
	t.Helper()
	var lines []measuredLine
	for l := range strings.Lines(log) {
		var m measuredLine
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		if m.Msg == "measured" {
			lines = append(lines, m)
		}
	}
	return lines
}

func TestMeasurement(t *testing.T) {
	now := futartest.Now
	f := setup(t, 100, func(o *Options) {
		o.MeasureUntil, o.MeasureKey = "2026-12-24", []byte("a key")
		o.Now = func() time.Time { return now }
		o.Limits.CallsPerMinute = 3
	})
	web := httptest.NewServer(f.server.Handler(HTTPOptions{Path: "/b/abc", BehindProxy: true}))
	defer web.Close()

	send := func(body, agent string) {
		t.Helper()
		resp := post(t, web.URL+"/b/abc", body, map[string]string{
			"User-Agent": agent, "X-Session": "private-session", "X-Forwarded-For": "203.0.113.7",
		})
		if resp.StatusCode != 200 {
			t.Fatalf("status %d for %s", resp.StatusCode, body)
		}
	}
	call := func(subject string) {
		t.Helper()
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"departures","arguments":{"stop":"Széll Kálmán tér"},
			"_meta":{"openai/subject":%q,"openai/userLocation":{"city":"Secretville"},"someone@example.com":"x"}}}`, subject), "openai-mcp/1.0.0 (Codex)")
	}
	call("private-user-1")
	call("private-user-1")
	call("private-user-2")
	call("private-user-2") // over the limit of the minute
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"some-client","version":"1.2"}}}`, "Claude-User/1.0 (someone@example.com)")
	send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "Python-urllib/3.12")
	now = now.Add(24 * time.Hour)
	call("private-user-1")

	log := f.log.String()
	for _, private := range []string{"private", "Secretville", "someone", "example.com", "Széll", "203.0.113.7", "/b/abc"} {
		if strings.Contains(log, private) {
			t.Errorf("%s is in the log: %s", private, log)
		}
	}
	m := measuredLines(t, log)
	if len(m) != 7 {
		t.Fatalf("%d lines, want 7: %s", len(m), log)
	}
	if m[0].Method != "tools/call" || m[0].Tool != "departures" || m[0].Agent != "openai-mcp/1.0.0 (Codex)" || m[0].Network == "" || m[0].Headers["X-Session"] == "" || m[0].Meta["(odd name)"] == "" {
		t.Errorf("the first call: %+v", m[0])
	}
	if _, own := m[0].Headers[assistantHeader]; own {
		t.Error("the server measures its own header")
	}
	// A search and a board, and then nothing, because both are in the cache.
	if m[0].APIRequests != 2 || m[1].APIRequests != 0 {
		t.Errorf("%d and %d requests to BKK, want 2 and 0", m[0].APIRequests, m[1].APIRequests)
	}
	const subject = "openai/subject"
	if m[0].Meta[subject] == "" || m[0].Meta[subject] != m[1].Meta[subject] || m[0].Meta[subject] == m[2].Meta[subject] {
		t.Errorf("subjects: %q %q %q", m[0].Meta[subject], m[1].Meta[subject], m[2].Meta[subject])
	}
	if m[2].Refused != "" || m[3].Refused != "minute" {
		t.Errorf("refused: %q, %q", m[2].Refused, m[3].Refused)
	}
	if m[4].Method != "initialize" || m[4].ClientInfo != "some-client/1.2" || m[4].Agent != "Claude-User/1.0" {
		t.Errorf("initialize: %+v", m[4])
	}
	if m[5].Method != "tools/list" || m[5].Agent != "Python-urllib/3.12" {
		t.Errorf("tools/list: %+v", m[5])
	}
	if m[6].Meta[subject] == m[0].Meta[subject] || m[6].Network == m[0].Network {
		t.Error("a mark is the same on another day")
	}

	now = now.Add(24 * time.Hour)
	call("private-user-1")
	if n := len(measuredLines(t, f.log.String())); n != 7 {
		t.Errorf("%d lines after the last day, want 7", n)
	}
}

func TestNoMeasurementByDefault(t *testing.T) {
	f := setup(t, 100)
	call(t, f.connect(t), "service_alerts", map[string]any{})
	if n := len(measuredLines(t, f.log.String())); n != 0 {
		t.Errorf("%d lines, want none", n)
	}
}
