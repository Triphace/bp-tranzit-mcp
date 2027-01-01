package mcpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Triphace/bp-tranzit-mcp/internal/futartest"
)

// clouds has addresses for documentation in place of the real ones.
var clouds = HTTPOptions{
	Path: "/mcp", BehindProxy: true,
	ChatGPT: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/25"), netip.MustParsePrefix("192.0.2.128/28")},
	Claude:  []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")},
}

const (
	answered  = `"departures":[`
	tooFast   = "Wait a minute"
	overDay   = "They start again after midnight"
	stranger  = "203.0.113.7"
	noSubject = ""
)

// asker sends a tool call from an address, with the id that ChatGPT gives.
func asker(t *testing.T, url string) func(address, subject string) string {
	return func(address, subject string) string {
		t.Helper()
		meta := ""
		if subject != noSubject {
			meta = fmt.Sprintf(`,"_meta":{"openai/subject":%q}`, subject)
		}
		resp := post(t, url, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"departures","arguments":{"stop":"Széll Kálmán tér"}`+meta+`}}`,
			map[string]string{"X-Forwarded-For": address, assistantHeader: chatGPT, "User-Agent": "openai-mcp/1.0.0"}) // the header must have no effect
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
}

func TestCallsOfAssistantsAreCountedFairly(t *testing.T) {
	now := futartest.Now
	f := setup(t, 100, func(o *Options) {
		o.Limits = Limits{RequestsPerMinute: 100, CallsPerMinute: 2, CallsPerDay: 3, SharedPerMinute: 4, SharedPerDay: 6}
		o.Now = func() time.Time { return now }
	})
	web := httptest.NewServer(f.server.Handler(clouds))
	defer web.Close()
	ask := asker(t, web.URL+"/mcp")
	expect := func(who, address, subject, want string) {
		t.Helper()
		if got := ask(address, subject); !strings.Contains(got, want) {
			t.Errorf("%s: answer = %s, want %q", who, got, want)
		}
	}

	// ChatGPT: each person has their own limits, whatever address the call has.
	expect("Anna", "192.0.2.1", "private-anna", answered)
	expect("Anna", "192.0.2.2", "private-anna", answered)
	expect("Anna, from a third address", "192.0.2.130", "private-anna", tooFast)
	expect("Béla, from Anna's address", "192.0.2.1", "private-bela", answered)
	now = now.Add(time.Minute)
	expect("Anna", "192.0.2.1", "private-anna", answered)
	expect("Anna", "192.0.2.4", "private-anna", "You have used up your calls for today. They start again after midnight")
	expect("Béla", "192.0.2.4", "private-bela", answered)

	// Claude: nothing tells people apart, so they share more, and an id has no effect.
	for i := range 4 {
		expect("someone in Claude", fmt.Sprintf("198.51.100.%d", i), fmt.Sprintf("made-up-%d", i), answered)
	}
	expect("someone in Claude", "198.51.100.9", "made-up-9", tooFast)
	now = now.Add(time.Minute)
	expect("someone in Claude", "198.51.100.1", noSubject, answered)
	expect("someone in Claude", "198.51.100.1", noSubject, answered)
	expect("someone in Claude", "198.51.100.1", noSubject, "from this assistant have together used up")
	expect("someone in Claude", "198.51.100.2", noSubject, overDay)

	// Calls from ChatGPT's cloud without an id share too, apart from Claude.
	for range 4 {
		expect("a call without an id", "192.0.2.1", noSubject, answered)
	}
	expect("a call without an id", "192.0.2.1", noSubject, tooFast)

	// Elsewhere an id is made up, and can't get around the limits of the address.
	for i, want := range []string{answered, answered, tooFast} {
		expect("a stranger", stranger, fmt.Sprintf("made-up-%d", i), want)
	}

	log := f.log.String()
	for as, want := range map[string]int{"person": 5, "assistant": 10, "address": 2} { // the calls that were answered
		if n := strings.Count(log, fmt.Sprintf(`"counted_as":%q`, as)); n != want {
			t.Errorf("%d calls are logged as counted for the %s, want %d", n, as, want)
		}
	}
	if strings.Contains(log, "private") || strings.Contains(log, "made-up") || strings.Contains(log, "192.0.2.") || strings.Contains(log, "198.51.100.") {
		t.Errorf("the log tells who called: %s", log)
	}
	if n := strings.Count(log, `"msg":"shared limit reached","assistant":"Claude"`); n != 1 || strings.Contains(log, "caller over the daily limit") {
		t.Errorf("the shared limit is told %d times, want 1: %s", n, log)
	}
	for name := range f.server.callers.known {
		if strings.Contains(name, "private") {
			t.Errorf("the id is in memory as it came: %s", name)
		}
	}
}

// Grok and Muse are told by their name only. All of Grok comes from one address,
// and each call of Muse from another one.
func TestCallsOfNamedAssistantsAreCountedTogether(t *testing.T) {
	now := futartest.Now
	f := setup(t, 100, func(o *Options) {
		o.Limits = Limits{RequestsPerMinute: 2, CallsPerMinute: 2, CallsPerDay: 2, SharedPerMinute: 1, SharedPerDay: 1,
			GrokPerMinute: 4, GrokPerDay: 6, MusePerMinute: 4, MusePerDay: 5}
		o.Now = func() time.Time { return now }
	})
	web := httptest.NewServer(f.server.Handler(clouds))
	defer web.Close()
	const (
		grokAgent = "grok-connectors-manager/0.1.0"
		museAgent = "Python-urllib/3.12"
		grokAt    = "0.0.0.0"
	)
	expect := func(agent, address, want string) {
		t.Helper()
		resp := post(t, web.URL+"/mcp", callDepartures, map[string]string{"X-Forwarded-For": address, "User-Agent": agent})
		body, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(body), want) {
			t.Errorf("%s at %s: answer = %s, want %q", agent, address, body, want)
		}
	}
	at := func(i int) string { return fmt.Sprintf("2001:db8:0:%d::1", i) }

	// Someone else at Grok's address has the limits of the address, and takes
	// nothing from Grok.
	expect("curl/8", grokAt, answered)
	expect("curl/8", grokAt, answered)
	expect("curl/8", grokAt, "too many requests")
	for range 4 {
		expect(grokAgent, grokAt, answered)
	}
	expect(grokAgent, grokAt, tooFast)
	for i := range 4 {
		expect(museAgent, at(i), answered)
	}
	expect(museAgent, at(4), tooFast)
	now = now.Add(time.Minute)
	expect(grokAgent, grokAt, answered)
	expect(grokAgent, "203.0.113.8", answered) // the name counts, wherever it comes from
	expect(grokAgent, grokAt, "from this assistant have together used up")
	expect(museAgent, at(5), answered)
	expect(museAgent, at(6), "from this assistant have together used up")
	expect(museAgent, at(7), overDay)

	// The name of an assistant gives nothing to a caller whose network is known.
	expect(grokAgent, "198.51.100.1", answered)
	expect(grokAgent, "198.51.100.2", overDay)

	log := f.log.String()
	for _, name := range []string{grok, muse} {
		if n := strings.Count(log, `"msg":"shared limit reached","assistant":"`+name+`"`); n != 1 {
			t.Errorf("the limit of %s is told %d times, want 1: %s", name, n, log)
		}
	}
	if n := strings.Count(log, `"counted_as":"assistant"`); n != 12 {
		t.Errorf("%d calls are logged as counted for an assistant, want 12", n)
	}
}

// Muse calls with the name of Python's own HTTP client. One program of that name
// can't use up what the users of Muse have.
func TestAProgramNamedLikeMuseHasTheLimitsOfItsAddress(t *testing.T) {
	f := setup(t, 100, func(o *Options) {
		o.Limits = Limits{RequestsPerMinute: 100, CallsPerMinute: 100, CallsPerDay: 2, MusePerMinute: 100, MusePerDay: 3}
	})
	web := httptest.NewServer(f.server.Handler(clouds))
	defer web.Close()
	for i, c := range []struct{ address, want string }{
		{stranger, answered}, {stranger, answered}, {stranger, "Your network has used up"}, {stranger, "Your network has used up"},
		{"2001:db8::1", answered}, {"2001:db8:1::1", "from this assistant have together used up"},
	} {
		resp := post(t, web.URL+"/mcp", callDepartures, map[string]string{"X-Forwarded-For": c.address, "User-Agent": "Python-urllib/3.12"})
		if body, _ := io.ReadAll(resp.Body); !strings.Contains(string(body), c.want) {
			t.Errorf("call %d, from %s: answer = %s, want %q", i+1, c.address, body, c.want)
		}
	}
}

// Gemini has calls of its own, and those who share its address have theirs.
func TestCallsOfGeminiAreCountedTogether(t *testing.T) {
	f := setup(t, 100, func(o *Options) {
		o.Limits = Limits{RequestsPerMinute: 1, CallsPerMinute: 1, CallsPerDay: 1, GeminiPerMinute: 100, GeminiPerDay: 3}
	})
	web := httptest.NewServer(f.server.Handler(clouds))
	defer web.Close()
	for i, c := range []struct{ agent, address, want string }{
		{"curl/8", stranger, answered}, {"curl/8", stranger, "too many requests"},
		{"Google", stranger, answered}, {"Google", stranger, answered}, {"Google/1.0", "203.0.113.8", answered},
		{"Google", stranger, "from this assistant have together used up"},
		{"Google-Other/1.0", "203.0.113.9", answered}, {"Google-Other/1.0", "203.0.113.9", "too many requests"},
	} {
		resp := post(t, web.URL+"/mcp", callDepartures, map[string]string{"X-Forwarded-For": c.address, "User-Agent": c.agent})
		if body, _ := io.ReadAll(resp.Body); !strings.Contains(string(body), c.want) {
			t.Errorf("call %d, of %s: answer = %s, want %q", i+1, c.agent, body, c.want)
		}
	}
	if log := f.log.String(); !strings.Contains(log, `"msg":"shared limit reached","assistant":"Gemini"`) {
		t.Errorf("the shared limit isn't told: %s", log)
	}
}

// Gemini draws no card, so it is told to show the trips as text. A program can't
// ask for that with the header that carries the name of the assistant.
func TestGeminiGetsTextInPlaceOfTheCard(t *testing.T) {
	f := setup(t, 100, func(o *Options) { o.Limits.GeminiPerMinute, o.Limits.GeminiPerDay = 100, 100 })
	web := httptest.NewServer(f.server.Handler(clouds))
	defer web.Close()
	for agent, want := range map[string]string{"Google": noCardNote + asTextNote, "openai-mcp/1.0.0": onCardNote} {
		resp := post(t, web.URL+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"plan_trip_card","arguments":{"from":"Széll Kálmán tér","to":"47.4862,19.0703"}}}`,
			map[string]string{"X-Forwarded-For": stranger, "User-Agent": agent, assistantHeader: gemini})
		var answer struct {
			Result struct {
				StructuredContent struct {
					Note  string
					Trips []struct{ Text string }
				}
			}
		}
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
			t.Fatal(err)
		}
		got := answer.Result.StructuredContent
		if got.Note != want || len(got.Trips) == 0 || got.Trips[0].Text == "" {
			t.Errorf("%s was answered %+v, want the note %q", agent, got, want)
		}
	}
}

func TestAnAddressOfACloudSendsMoreRequests(t *testing.T) {
	f := setup(t, 100, func(o *Options) { o.Limits.RequestsPerMinute = 1 })
	web := httptest.NewServer(f.server.Handler(clouds))
	defer web.Close()
	for from, want := range map[string]int{stranger: 1, "192.0.2.1": cloudRequests, "198.51.100.1": cloudRequests} {
		n := 0
		for range cloudRequests + 5 {
			if post(t, web.URL+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, map[string]string{"X-Forwarded-For": from}).StatusCode == 200 {
				n++
			}
		}
		if n != want {
			t.Errorf("%s: %d requests were answered, want %d", from, n, want)
		}
	}
}

// The card tells the person to wait, not to ask another way.
func TestCardKnowsTheLimits(t *testing.T) {
	known := regexp.MustCompile("(?i)" + regexp.MustCompile(`SERVER_ERROR = /(.+)/i;`).FindStringSubmatch(tripCard)[1])
	for _, k := range []kind{address, person, assistant} {
		for _, text := range []string{tooFastText[k], overDayText[k]} {
			if text == "" || !known.MatchString(text) {
				t.Errorf("the card takes %q for a mistake in the question", text)
			}
		}
	}
}

func TestThePathForChatGPT(t *testing.T) {
	const domain = "https://example.com"
	f := setup(t, 100, func(o *Options) {
		o.ChatGPTCardDomain = domain
		o.Limits.CallsPerDay = 2
	})
	options := clouds
	options.ChatGPTPath = "/chatgpt"
	web := httptest.NewServer(f.server.Handler(options))
	defer web.Close()

	send := func(path, method, params string) string {
		t.Helper()
		resp := post(t, web.URL+path, `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`, map[string]string{"X-Forwarded-For": stranger})
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("%s at %s gave status %d: %s", method, path, resp.StatusCode, body)
		}
		return string(body)
	}
	// Everything is the same at both paths but the domain of the card and what is
	// said about the location of the person.
	for method, params := range map[string]string{
		"initialize":     `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}`,
		"tools/list":     `{}`,
		"resources/list": `{}`,
	} {
		a, b := send("/mcp", method, params), send("/chatgpt", method, params)
		if strings.Contains(a, "GPS") {
			t.Errorf("%s at /mcp has the note for ChatGPT: %s", method, a)
		}
		want := map[string]int{"initialize": 1, "tools/list": 3}[method]
		if n := strings.Count(b, locationNote); n != want {
			t.Errorf("%s at /chatgpt has the note about the location %d times, want %d", method, n, want)
		}
		b = strings.NewReplacer(" "+locationNote, "", locationNote+`\n`, "").Replace(b)
		if a != b {
			t.Errorf("%s differs:\n%s\n%s", method, a, b)
		}
	}
	// ChatGPT may read only the start of the instructions, and every tool that
	// takes a position has the note too.
	// https://developers.openai.com/plugins/build/mcp-server
	if n := len(instructionsStart + locationNote); n > 512 {
		t.Errorf("the note about the location ends at character %d of the instructions, want 512 at most", n)
	}
	var list struct{ Result mcp.ListToolsResult }
	if err := json.Unmarshal([]byte(send("/chatgpt", "tools/list", `{}`)), &list); err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Result.Tools {
		schema, _ := json.Marshal(tool.InputSchema)
		takes := strings.Contains(string(schema), `"lat"`) || strings.Contains(string(schema), "lat,lon")
		if noted := strings.Contains(tool.Description, locationNote); noted != takes {
			t.Errorf("%s takes a position: %v, has the note about it: %v", tool.Name, takes, noted)
		}
	}
	for _, uri := range []string{tripCardURI, "ui://an-earlier-name/trip-card-3.html"} {
		for path, want := range map[string]any{"/mcp": nil, "/chatgpt": domain} {
			var answer struct{ Result mcp.ReadResourceResult }
			if err := json.Unmarshal([]byte(send(path, "resources/read", `{"uri":"`+uri+`"}`)), &answer); err != nil {
				t.Fatal(err)
			}
			card := answer.Result.Contents[0]
			ui := card.Meta["ui"].(map[string]any)
			if ui["domain"] != want || ui["prefersBorder"] != false || ui["csp"] == nil || card.Text != tripCard {
				t.Errorf("%s at %s has the metadata %v, want the domain %v", uri, path, ui, want)
			}
		}
	}
	// The limits hold for both paths together.
	for i, c := range []struct{ path, want string }{{"/mcp", answered}, {"/chatgpt", answered}, {"/mcp", overDay}, {"/chatgpt", overDay}} {
		if got := asker(t, web.URL+c.path)(stranger, noSubject); !strings.Contains(got, c.want) {
			t.Errorf("call %d, at %s: %s", i+1, c.path, got)
		}
	}
}

func TestNoPathForChatGPTByDefault(t *testing.T) {
	f := setup(t, 100)
	options := clouds
	options.ChatGPTPath = "/chatgpt" // without a domain for the card
	web := httptest.NewServer(f.server.Handler(options))
	defer web.Close()
	if resp := post(t, web.URL+"/chatgpt", callDepartures, nil); resp.StatusCode != 404 {
		t.Errorf("status %d, want 404", resp.StatusCode)
	}
}
