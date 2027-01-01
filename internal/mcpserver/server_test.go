package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	_ "image/png"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
	"github.com/Triphace/bp-tranzit-mcp/internal/futartest"
	"github.com/Triphace/bp-tranzit-mcp/internal/quota"
	"github.com/Triphace/bp-tranzit-mcp/internal/transit"
)

type fixture struct {
	server *Server
	api    *futartest.Server
	log    *bytes.Buffer
	now    time.Time // for the client of the API
}

var generous = Limits{RequestsPerMinute: 1000, CallsPerMinute: 1000, CallsPerDay: 1000}

func setup(t *testing.T, perDay int, change ...func(*Options)) *fixture {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return futartest.Now }
	f := &fixture{api: futartest.New(t), log: &bytes.Buffer{}, now: futartest.Now}
	limit := quota.New(perDay, 1000, 1000, loc, now)
	admit := func(ctx context.Context) error {
		CountAPIRequest(ctx)
		return limit.Admit(ctx)
	}
	client := futar.New(futar.Options{BaseURL: f.api.URL, APIKey: futartest.Key, Admit: admit, Now: func() time.Time { return f.now }})
	o := Options{
		Version:  "9.9.9",
		Limits:   generous,
		Location: loc,
		Now:      now,
		Logger:   slog.New(slog.NewJSONHandler(f.log, nil)),
		Used:     limit.Used,
	}
	for _, c := range change {
		c(&o)
	}
	f.server = New(transit.New(client, loc, now), o)
	return f
}

func (f *fixture) connect(t *testing.T) *mcp.ClientSession {
	t.Helper()
	ours, theirs := mcp.NewInMemoryTransports()
	if _, err := f.server.mcp.Connect(t.Context(), ours, nil); err != nil {
		t.Fatal(err)
	}
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), theirs, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// call returns the text of a tool's answer, and whether it is an error.
func call(t *testing.T, s *mcp.ClientSession, tool string, args map[string]any) (string, bool) {
	t.Helper()
	r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return r.Content[0].(*mcp.TextContent).Text, r.IsError
}

func TestToolsAreDescribed(t *testing.T) {
	s := setup(t, 100).connect(t)
	r, err := s.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != 6 {
		t.Fatalf("%d tools, want 6", len(r.Tools))
	}
	for _, tool := range r.Tools {
		if knownTool(tool.Name) != tool.Name {
			t.Errorf("%s would be logged as unknown", tool.Name)
		}
		a := tool.Annotations
		if tool.Title == "" || tool.Description == "" || tool.OutputSchema == nil || !a.ReadOnlyHint || *a.DestructiveHint || !*a.OpenWorldHint {
			t.Errorf("%s is not fully described: %+v", tool.Name, a)
		}
		raw, _ := json.Marshal(tool.InputSchema)
		var schema struct {
			Properties map[string]struct{ Description string }
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		for name, p := range schema.Properties {
			if p.Description == "" {
				t.Errorf("%s.%s has no description", tool.Name, name)
			}
		}
	}
	if !strings.Contains(s.InitializeResult().Instructions, "Budapest time") {
		t.Error("the instructions are missing")
	}
}

// The title doesn't tell that the server isn't BKK's, so the instructions and the
// description must.
func TestServerTellsItsName(t *testing.T) {
	r := setup(t, 100).connect(t).InitializeResult()
	if r.ServerInfo.Name != "bp-tranzit" || r.ServerInfo.Title != "BP Tranzit" {
		t.Errorf("the server is called %q, %q", r.ServerInfo.Name, r.ServerInfo.Title)
	}
	for _, text := range []string{r.Instructions, r.ServerInfo.Description} {
		if !strings.Contains(text, "independent service: BKK doesn't make, run or endorse it") {
			t.Errorf("this doesn't tell that the server isn't BKK's: %s", text)
		}
	}
	if !strings.Contains(r.Instructions, r.ServerInfo.WebsiteURL) || r.ServerInfo.WebsiteURL == "" || r.ServerInfo.Description == "" {
		t.Errorf("the server is described as %q, at %q", r.ServerInfo.Description, r.ServerInfo.WebsiteURL)
	}
	if len(r.ServerInfo.Icons) != 1 {
		t.Fatalf("the server has %d icons", len(r.ServerInfo.Icons))
	}
	data, ok := strings.CutPrefix(r.ServerInfo.Icons[0].Source, "data:image/png;base64,")
	raw, err := base64.StdEncoding.DecodeString(data)
	if size, _, err2 := image.DecodeConfig(bytes.NewReader(raw)); !ok || err != nil || err2 != nil || fmt.Sprintf("%dx%d", size.Width, size.Height) != r.ServerInfo.Icons[0].Sizes[0] {
		t.Errorf("the icon isn't a PNG of the size it tells: %v, %v", err, err2)
	}
}

// From protocol version 2026-07-28 on, every answer tells who the server is. The
// icon is several times larger than most answers, so only an introduction has it.
func TestOnlyAnIntroductionHasTheIcon(t *testing.T) {
	web := httptest.NewServer(setup(t, 100).server.Handler(clouds))
	defer web.Close()
	const who = `"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}`
	for _, c := range []struct {
		version, method, name, params string
		icon                          bool
	}{
		{"2025-06-18", "initialize", "", `"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}`, true},
		{"2025-06-18", "tools/list", "", ``, false},
		{"2025-06-18", "tools/call", "find_stops", `"name":"find_stops","arguments":{"query":"Sz"}`, false},
		{"2026-07-28", "server/discover", "", ``, true},
		{"2026-07-28", "tools/list", "", ``, false},
		{"2026-07-28", "resources/list", "", ``, false},
		{"2026-07-28", "tools/call", "find_stops", `"name":"find_stops","arguments":{"query":"Sz"}`, false},
		{"2026-07-28", "tools/call", "find_stops", `"name":"find_stops","arguments":{"query":""}`, false}, // an error
	} {
		params := c.params
		if c.version == "2026-07-28" {
			params = strings.TrimPrefix(params+`,"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",`+who+`}`, ",")
		}
		req, err := http.NewRequest(http.MethodPost, web.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"`+c.method+`","params":{`+params+`}}`))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{
			"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
			"Mcp-Protocol-Version": c.version, "Mcp-Method": c.method, "Mcp-Name": c.name,
		} {
			if value != "" {
				req.Header.Set(name, value)
			}
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"result"`)) {
			t.Fatalf("%s %s: status %d, %v: %.200s", c.version, c.method, res.StatusCode, err, body)
		}
		if got := bytes.Contains(body, []byte("data:image/png")); got != c.icon {
			t.Errorf("%s %s: icon %v, want %v (%d bytes)", c.version, c.method, got, c.icon, len(body))
		}
		if c.version == "2026-07-28" && !bytes.Contains(body, []byte(`"io.modelcontextprotocol/serverInfo":{"name":"bp-tranzit"`)) {
			t.Errorf("%s %s: the answer doesn't tell who the server is: %.300s", c.version, c.method, body)
		}
	}
}

var update = flag.Bool("update", false, "rewrite testdata/tools.json")

// Assistants act on the names, descriptions and hints of tools, so a change to
// them must be seen in a review. Run the test with -update to accept one.
func TestToolDefinitionsAreReviewed(t *testing.T) {
	s := setup(t, 100).connect(t)
	r, err := s.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(map[string]any{"instructions": s.InitializeResult().Instructions, "tools": r.Tools}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	const file = "testdata/tools.json"
	if *update {
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the tools differ from %s; if that is intended, run: go test ./internal/mcpserver -update", file)
	}
}

func TestTripCard(t *testing.T) {
	s := setup(t, 100).connect(t)
	if _, ok := s.InitializeResult().Capabilities.Extensions[uiExtension]; !ok {
		t.Error("the server doesn't say that it has cards")
	}
	tools, err := s.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		ui, ok := tool.Meta["ui"].(map[string]any)
		if ok != (tool.Name == tripCardTool) || (ok && ui["resourceUri"] != tripCardURI) {
			t.Errorf("%s has the card %v", tool.Name, ui)
		}
	}
	// Clients that haven't loaded the tools again still ask for an earlier address.
	for _, uri := range []string{tripCardURI, "ui://an-earlier-name/trip-card.html", "ui://an-earlier-name/trip-card-3.html"} {
		r, err := s.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
		if err != nil {
			t.Fatal(err)
		}
		card := r.Contents[0]
		if card.URI != uri || card.MIMEType != "text/html;profile=mcp-app" || card.Text != tripCard {
			t.Errorf("card = %s, %s, %.50q", card.URI, card.MIMEType, card.Text)
		}
		meta, err := json.Marshal(card.Meta)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"ui":{"csp":{"connectDomains":[],"resourceDomains":[]},"prefersBorder":false}}`; string(meta) != want {
			t.Errorf("the card at %s asks for %s, want %s", uri, meta, want)
		}
	}
	if _, err := s.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "ui://bp-tranzit-mcp/another.html"}); err == nil {
		t.Error("an address that never was the card's has the card")
	}
	// Clients block what a card loads from elsewhere, and it could tell others
	// who looks at it.
	if m := regexp.MustCompile(`(?i)https?://|\bsrc=|@import|url\(|fetch\(`).FindString(tripCard); m != "" {
		t.Errorf("the card loads something: %s", m)
	}
}

// Both answers have the text and say what to do with it: plan_trip to show it as
// it is, the one for the card not to tell twice what a card shows.
func TestTripCardToolAnswersLikePlanTrip(t *testing.T) {
	f := setup(t, 100)
	s := f.connect(t)
	args := map[string]any{"from": "Széll Kálmán tér", "to": "47.4862,19.0703"}
	text := `"text":"**12:02–12:27 · 25 perc**\n🚶 12:02 **Széll Kálmán tér M** · 3 perc séta (180 m)\n🟥 **M2** metró`
	for tool, note := range map[string]string{"plan_trip": asTextNote, tripCardTool: onCardNote} {
		got, failed := call(t, s, tool, args)
		if failed || !strings.Contains(got, text) || !strings.Contains(got, note) {
			t.Errorf("%s answered: %s", tool, got)
		}
	}
	// What the person must know comes before that.
	f.api.AnswerArriveBy("plan_at_the_stop")
	late := map[string]any{"from": args["from"], "to": args["to"], "time": "12:03", "arrive_by": true}
	f.api.Replace("17980236", "17980230", "17980237", "17980231") // the rides to arrive in time have left
	for tool, note := range map[string]string{"plan_trip": asTextNote, tripCardTool: onCardNote} {
		got, failed := call(t, s, tool, late)
		quoted, _ := json.Marshal(messageNote + note)
		if failed || !strings.Contains(got, `"message":"`) || !strings.Contains(got, string(quoted)) {
			t.Errorf("%s answered: %s", tool, got)
		}
	}
	f.api.Replace()
	// The planner's reason for finding nothing stays.
	f.api.Answer("plan-trip", "plan_too_close")
	for _, tool := range []string{"plan_trip", tripCardTool} {
		if got, _ := call(t, s, tool, args); !strings.Contains(got, "too close") {
			t.Errorf("%s answered: %s", tool, got)
		}
	}
}

// The card tells apart by their words the errors that the person can mend with
// another question from those that they can't.
func TestCardKnowsTheErrorsOfTheServer(t *testing.T) {
	m := regexp.MustCompile(`SERVER_ERROR = /(.+)/i;`).FindStringSubmatch(tripCard)
	if m == nil {
		t.Fatal("the card has no SERVER_ERROR")
	}
	known := regexp.MustCompile("(?i)" + m[1])
	quiet := slog.New(slog.DiscardHandler)
	for _, err := range []error{
		quota.ErrExhausted, quota.ErrBusy, context.DeadlineExceeded, errors.New("other"),
		&futar.Error{Kind: futar.KindRateLimited}, &futar.Error{Kind: futar.KindUnauthorized},
		&futar.Error{Kind: futar.KindUnavailable}, &futar.Error{Kind: futar.KindBadResponse},
	} {
		if text := answerError(quiet, "plan_trip", err).Error(); !known.MatchString(text) {
			t.Errorf("the card takes %q for a mistake in the question", text)
		}
	}
	s := setup(t, 100).connect(t)
	for _, args := range []map[string]any{
		{"from": "47.5,19.0", "to": "47.5,19.0"},
		{"from": "47.5,19.0", "to": "47.6,19.1", "time": "2026-12-23T08:30"},
		{"from": "47.5,19.0", "to": "52.5,13.4"},
	} {
		if text, failed := call(t, s, "plan_trip", args); !failed || known.MatchString(text) {
			t.Errorf("the card takes %q for a fault of the server", text)
		}
	}
}

// The card tells the person why there is no answer. Only when BKK is the reason
// may it name BKK.
func TestCardTellsWhyThereIsNoAnswer(t *testing.T) {
	list := regexp.MustCompile(`const REASONS = (.+);`).FindStringSubmatch(tripCard)
	if list == nil {
		t.Fatal("the card has no REASONS")
	}
	reasons := regexp.MustCompile(`\['(\w+)', /([^/]+)/\]`).FindAllStringSubmatch(list[1], -1)
	for _, r := range reasons {
		if n := strings.Count(tripCard, "\n    "+r[1]+": ['"); n != 2 {
			t.Errorf("the card has %d texts for %s, want one in each language", n, r[1])
		}
	}
	quiet := slog.New(slog.DiscardHandler)
	said := func(err error) string { return answerError(quiet, tripCardTool, err).Error() }
	want := map[string]string{
		pausedText:                                       "paused",
		fmt.Sprintf(pausedNotice, "BKK?"):                "paused",
		said(quota.ErrExhausted):                         "day",
		said(quota.ErrBusy):                              "minute",
		said(context.DeadlineExceeded):                   "fault",
		said(errors.New("other")):                        "fault",
		said(&futar.Error{Kind: futar.KindRateLimited}):  "minute",
		said(&futar.Error{Kind: futar.KindUnauthorized}): "down",
		said(&futar.Error{Kind: futar.KindUnavailable}):  "down",
		said(&futar.Error{Kind: futar.KindBadResponse}):  "down",
	}
	for _, k := range []kind{address, person, assistant} {
		want[tooFastText[k]], want[overDayText[k]] = "minute", "day"
	}
	for text, reason := range want {
		i := slices.IndexFunc(reasons, func(r []string) bool { return regexp.MustCompile(r[2]).MatchString(text) })
		if i < 0 || reasons[i][1] != reason {
			t.Errorf("the card takes %q for another reason than %s", text, reason)
		}
	}
}

// In Hungarian the ending after a time often depends on how its last number is
// said: 22:43-as, but 22:25-ös. The card only writes endings that fit them all,
// or lets onto choose between -ra and -re, which TestSayTime checks.
func TestCardEndsEveryTimeTheSameWay(t *testing.T) {
	fits := map[string]bool{"ig": true, "kor": true}
	endings := regexp.MustCompile(`\$\{t\}-(\p{L}+)`).FindAllStringSubmatch(tripCard, -1)
	if len(endings) == 0 {
		t.Fatal("the card has no time with an ending")
	}
	for _, m := range endings {
		if !fits[m[1]] {
			t.Errorf("the card writes -%s after a time", m[1])
		}
	}
}

func TestEveryToolAnswers(t *testing.T) {
	s := setup(t, 100).connect(t)
	for tool, args := range map[string]map[string]any{
		"find_stops":     {"query": "Széll Kálmán tér"},
		"nearby_stops":   {"lat": 47.5074, "lon": 19.0241},
		"departures":     {"stop": "Széll Kálmán tér", "line": "6", "minutes": 60},
		"plan_trip":      {"from": "Széll Kálmán tér", "to": "47.4862,19.0703"},
		"plan_trip_card": {"from": "Széll Kálmán tér", "to": "47.4862,19.0703"},
		"service_alerts": {},
	} {
		text, failed := call(t, s, tool, args)
		if failed || !strings.Contains(text, transit.Attribution) || !strings.Contains(text, `"as_of":"2026-12-23T12:00+01:00"`) {
			t.Errorf("%s answered: %s", tool, text)
		}
	}
}

func TestErrorsAreClear(t *testing.T) {
	f := setup(t, 6)
	s := f.connect(t)
	expect := func(tool string, args map[string]any, want string) {
		t.Helper()
		text, failed := call(t, s, tool, args)
		if !failed || !strings.Contains(text, want) || strings.Contains(text, futartest.Key) {
			t.Errorf("%s answered %q, want an error with %q", tool, text, want)
		}
	}
	alerts := map[string]any{}
	for status, want := range map[int]string{
		401: "refused the API key",
		429: "try again in a minute",
		503: "isn't answering",
		404: "can't read",
	} {
		f.api.Fail(status)
		expect("service_alerts", alerts, want)
		f.now = f.now.Add(time.Minute) // the pause after a failure is over
	}
	f.api.Fail(0)
	expect("departures", map[string]any{"stop": "BKK_X", "time": "noon"}, "08:30")
	f.api.Answer("alert-search", "plan_not_found")
	expect("service_alerts", alerts, "can't read")
	f.api.Answer("search", "search_empty")
	expect("departures", map[string]any{"stop": "xyz"}, "no stop matches")
	expect("departures", map[string]any{"stop": "abc"}, "after midnight")
	if n := len(f.api.Requests()); n != 6 {
		t.Errorf("%d requests, want 6", n)
	}
	if strings.Contains(f.log.String(), futartest.Key) {
		t.Error("the key is in the log")
	}
}

func TestPause(t *testing.T) {
	f := setup(t, 100, func(o *Options) { o.Paused = true })
	s := f.connect(t)
	if text, failed := call(t, s, "service_alerts", nil); !failed || !strings.Contains(text, "paused") {
		t.Errorf("answer = %q", text)
	}
	if n := len(f.api.Requests()); n != 0 {
		t.Errorf("%d requests while paused", n)
	}
}

func post(t *testing.T, url, body string, header map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

const callDepartures = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"departures","arguments":{"stop":"Széll Kálmán tér","line":"6"}}}`

func TestHTTP(t *testing.T) {
	f := setup(t, 100)
	web := httptest.NewServer(f.server.Handler(HTTPOptions{Path: "/b/abc"}))
	defer web.Close()

	resp := post(t, web.URL+"/b/abc", callDepartures, map[string]string{"User-Agent": "Claude-User/1.0 (someone@example.com)"})
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") || !strings.Contains(string(body), "structuredContent") {
		t.Errorf("status %d, body %s", resp.StatusCode, body)
	}

	// The log tells which client used which tool, and nothing about the person.
	log := f.log.String()
	for _, want := range []string{`"tool":"departures"`, `"client":"Claude-User"`, `"outcome":"ok"`, `"api_requests_today":2`} {
		if !strings.Contains(log, want) {
			t.Errorf("%s isn't in the log: %s", want, log)
		}
	}
	for _, private := range []string{"Széll", "example.com", "127.0.0.1", futartest.Key, "/b/abc"} {
		if strings.Contains(log, private) {
			t.Errorf("%s is in the log: %s", private, log)
		}
	}

	if resp := post(t, web.URL+"/b/abc", strings.Repeat("x", maxBody+1), nil); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("a large body gave status %d", resp.StatusCode)
	}
	for path, want := range map[string]int{"/health": 200, "/": 404, "/mcp": 404, "/b/abc": 405, "/.well-known/oauth-protected-resource": 404} {
		resp, err := http.Get(web.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s gave status %d, want %d", path, resp.StatusCode, want)
		}
	}
}

func TestBatchesAreRefused(t *testing.T) {
	f := setup(t, 100)
	web := httptest.NewServer(f.server.Handler(HTTPOptions{Path: "/mcp"}))
	defer web.Close()
	for _, version := range []string{"", "2025-03-26", "2025-06-18"} {
		body := " \n[" + callDepartures + "," + strings.Replace(callDepartures, `"id":1`, `"id":2`, 1) + "]"
		resp := post(t, web.URL+"/mcp", body, map[string]string{"Mcp-Protocol-Version": version})
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("version %q: a batch gave status %d", version, resp.StatusCode)
		}
	}
	if resp := post(t, web.URL+"/mcp", strings.Repeat(" ", 2*maxBody), nil); resp.StatusCode < 400 {
		t.Errorf("a long empty body gave status %d", resp.StatusCode)
	}
	if n := len(f.api.Requests()); n != 0 {
		t.Errorf("%d requests were sent to BKK", n)
	}
}

func TestRequestLimit(t *testing.T) {
	f := setup(t, 100, func(o *Options) { o.Limits.RequestsPerMinute = 2 })
	web := httptest.NewServer(f.server.Handler(HTTPOptions{Path: "/mcp", BehindProxy: true}))
	defer web.Close()
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	send := func(forwarded string) int {
		return post(t, web.URL+"/mcp", list, map[string]string{"X-Forwarded-For": forwarded}).StatusCode
	}
	// The first entry is made up by the caller, to look like someone else.
	for i, want := range []int{200, 200, 429} {
		if got := send(string(rune('1'+i)) + ".1.1.1, 203.0.113.7"); got != want {
			t.Errorf("request %d gave status %d, want %d", i+1, got, want)
		}
	}
	if got := send("203.0.113.8"); got != 200 {
		t.Errorf("another caller got status %d", got)
	}
}

func TestCallLimits(t *testing.T) {
	now := futartest.Now
	f := setup(t, 100, func(o *Options) {
		o.Limits.CallsPerMinute, o.Limits.CallsPerDay = 2, 3
		o.Now = func() time.Time { return now }
	})
	web := httptest.NewServer(f.server.Handler(HTTPOptions{Path: "/mcp", BehindProxy: true}))
	defer web.Close()
	send := func(address string) string {
		t.Helper()
		resp := post(t, web.URL+"/mcp", callDepartures, map[string]string{
			"X-Forwarded-For": address,
			callerHeader:      "someone else", // must have no effect
			"User-Agent":      "Script/1.0",
		})
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	expect := func(address, want string) {
		t.Helper()
		if got := send(address); !strings.Contains(got, want) {
			t.Errorf("answer = %s, want %q", got, want)
		}
	}
	const ok, minute, day = `"departures":[`, "Wait a minute", "for today"
	expect("203.0.113.7", ok)
	expect("203.0.113.7", ok)
	expect("203.0.113.7", minute)
	expect("203.0.113.8", ok)
	now = now.Add(time.Minute)
	expect("203.0.113.7", ok)
	expect("203.0.113.7", day)
	expect("203.0.113.7", day)
	expect("203.0.113.8", ok)

	log := f.log.String()
	if n := strings.Count(log, "203.0.113.7"); n != 1 || !strings.Contains(log, `"msg":"caller over the daily limit"`) {
		t.Errorf("the address over the limit is %d times in the log, want 1: %s", n, log)
	}
	if strings.Contains(log, "203.0.113.8") || strings.Contains(log, "someone else") {
		t.Errorf("the log holds too much: %s", log)
	}

	now = now.Add(12 * time.Hour)
	expect("203.0.113.7", ok)
}

func TestRefusalsAreCounted(t *testing.T) {
	now := futartest.Now
	f := setup(t, 100, func(o *Options) {
		o.Limits = Limits{RequestsPerMinute: 6, CallsPerMinute: 2, CallsPerDay: 3}
		o.Now = func() time.Time { return now }
	})
	web := httptest.NewServer(f.server.Handler(HTTPOptions{Path: "/mcp", BehindProxy: true}))
	defer web.Close()
	send := func(address string, times int) {
		t.Helper()
		for range times {
			post(t, web.URL+"/mcp", callDepartures, map[string]string{"X-Forwarded-For": address})
		}
	}
	lines := func() []string {
		var found []string
		for l := range strings.Lines(f.log.String()) {
			if _, counts, ok := strings.Cut(l, `"msg":"refused by a limit",`); ok {
				found = append(found, strings.TrimSpace(counts))
			}
		}
		return found
	}
	expect := func(when string, want ...string) {
		t.Helper()
		if got := lines(); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}
	const (
		first  = `"calls_over_minute":1,"calls_over_day":0,"requests_over_minute":0}`
		second = `"calls_over_minute":3,"calls_over_day":0,"requests_over_minute":2}`
		last   = `"calls_over_minute":0,"calls_over_day":1,"requests_over_minute":0}`
	)
	send("203.0.113.7", 2)
	expect("nothing refused")
	send("203.0.113.7", 6) // four over the calls, then two over the requests
	expect("the first refusal is told at once, the rest later", first)
	now = now.Add(refusalsEvery)
	send("203.0.113.8", 1) // any request tells them
	expect("after a while", first, second)
	send("203.0.113.7", 2)
	f.server.Close()
	expect("at the end", first, second, last)
	f.server.Close()
	expect("nothing is told twice", first, second, last)
	if log := f.log.String(); strings.Contains(log, "203.0.113.8") || strings.Count(log, "203.0.113.7") != 1 {
		t.Errorf("only the line about the daily limit may hold an address: %s", log)
	}
}

func TestBlockedNetworks(t *testing.T) {
	f := setup(t, 100)
	web := httptest.NewServer(f.server.Handler(HTTPOptions{
		Path: "/mcp", BehindProxy: true, Blocked: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")},
	}))
	defer web.Close()
	for address, want := range map[string]int{
		"203.0.113.7": 403, "::ffff:203.0.113.7": 403, "198.51.100.1, 203.0.113.7": 403,
		"203.0.114.7": 200, "203.0.113.7, 198.51.100.1": 200,
	} {
		if resp := post(t, web.URL+"/mcp", callDepartures, map[string]string{"X-Forwarded-For": address}); resp.StatusCode != want {
			t.Errorf("%s got status %d, want %d", address, resp.StatusCode, want)
		}
	}
}

func TestWebsitesAreRefused(t *testing.T) {
	f := setup(t, 100)
	web := httptest.NewServer(f.server.Handler(HTTPOptions{Path: "/mcp", Origins: []string{"https://claude.ai"}}))
	defer web.Close()
	for origin, want := range map[string]int{
		"https://claude.ai": 200, "https://Claude.ai": 200,
		"https://evil.example": 403, "null": 403, "": 403, "http://claude.ai": 403, "https://claude.ai.evil.example": 403,
		web.URL: 403, // what a page sees that made its own name point at this server
	} {
		if resp := post(t, web.URL+"/mcp", callDepartures, map[string]string{"Origin": origin}); resp.StatusCode != want {
			t.Errorf("origin %q got status %d, want %d", origin, resp.StatusCode, want)
		}
	}
	if resp := post(t, web.URL+"/mcp", callDepartures, map[string]string{"Content-Type": "text/plain"}); resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("a plain text body got status %d", resp.StatusCode)
	}
}

func TestCrashIsSurvived(t *testing.T) {
	f := setup(t, 100)
	s := f.connect(t)
	mcp.AddTool(f.server.mcp, &mcp.Tool{Name: "crash"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		crashNear(nil, 47.4979, 19.0402)
		return nil, nil, nil
	})
	if text, failed := call(t, s, "crash", map[string]any{}); !failed || text != "internal error" {
		t.Errorf("answer = %q", text)
	}
	if _, failed := call(t, s, "service_alerts", map[string]any{}); failed {
		t.Error("the server stopped working")
	}
	log := f.log.String()
	if !strings.Contains(log, `"msg":"crash"`) || !strings.Contains(log, "mcpserver.crashNear ") || strings.Contains(log, "private") {
		t.Errorf("log = %s", log)
	}
	// Go's own stack trace has the bits of a position.
	for _, v := range []float64{47.4979, 19.0402} {
		if strings.Contains(log, strconv.FormatUint(math.Float64bits(v), 16)) {
			t.Errorf("the log holds the position: %s", log)
		}
	}
}

// crashNear crashes with a value and arguments that nobody may see.
//
//go:noinline
func crashNear(seen map[float64]float64, lat, lon float64) {
	if seen[lat] != lon {
		panic("private")
	}
}
