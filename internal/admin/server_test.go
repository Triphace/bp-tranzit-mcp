package admin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/claudelogin"
)

const (
	site    = "https://admin.example"
	subject = "subject-of-the-operator"
)

// claude stands for the sign-in with Claude.
type claude struct {
	subject  string // of the account that signs in
	err      error
	finished []claudelogin.Attempt
}

var attempt = claudelogin.Attempt{State: "STATE", Nonce: "NONCE", Verifier: "VERIFIER"}

func (c *claude) Start() (claudelogin.Attempt, string) {
	return attempt, "https://auth.claude.com/oauth/authorize?state=STATE"
}

func (c *claude) Finish(_ context.Context, a claudelogin.Attempt, query url.Values) (string, error) {
	c.finished = append(c.finished, a)
	if a.State == "" || query.Get("state") != a.State {
		return "", errors.New("the callback doesn't belong to this sign-in")
	}
	return c.subject, c.err
}

// source stands for the log.
type source struct {
	snap  *Snapshot
	err   error
	reads int
	since time.Time
	// A read tells that it has begun, and waits until block is closed.
	reading, block chan struct{}
}

func (s *source) Read(_ context.Context, since time.Time) (*Snapshot, error) {
	s.reads++
	s.since = since
	if s.block != nil {
		close(s.reading)
		<-s.block
	}
	return s.snap, s.err
}

func (s *source) Started(context.Context, time.Time) (*Line, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.snap.Started, nil
}

type fixture struct {
	t       *testing.T
	handler http.Handler
	claude  *claude
	source  *source
	log     *bytes.Buffer
	now     time.Time
}

func newFixture(t *testing.T, change func(*Options)) *fixture {
	t.Helper()
	s := &fixture{t: t, claude: &claude{subject: subject}, source: &source{snap: sample()}, log: &bytes.Buffer{}, now: at(24, 15, 40)}
	o := Options{
		URL: site, Subject: subject, SessionKey: []byte("key of the sessions"), SignIn: s.claude, Log: s.source,
		Location: budapest, Now: func() time.Time { return s.now }, Logger: slog.New(slog.NewJSONHandler(s.log, nil)),
	}
	if change != nil {
		change(&o)
	}
	handler, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	s.handler = handler
	return s
}

// do sends a request as a browser at the site's address would.
func (s *fixture) do(method, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	s.t.Helper()
	r := httptest.NewRequest(method, site+path, nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	if method == http.MethodPost {
		r.Header.Set("Origin", site)
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	return w
}

func cookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// signIn goes through the sign-in, and returns the answer to the callback.
func (s *fixture) signIn() *httptest.ResponseRecorder {
	s.t.Helper()
	start := s.do("GET", "/login/start")
	if start.Code != http.StatusFound || !strings.HasPrefix(start.Header().Get("Location"), "https://auth.claude.com/") {
		s.t.Fatalf("start = %d to %q", start.Code, start.Header().Get("Location"))
	}
	return s.do("GET", "/login/callback?state=STATE&code=CODE", cookie(start, attemptCookie))
}

func TestPagesNeedASession(t *testing.T) {
	s := newFixture(t, nil)
	for _, path := range []string{"/", "/keretek", "/forgalom", "/esemenyek", "/vezerles", "/forgalom?napok=30"} {
		if w := s.do("GET", path); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" || w.Body.Len() > 100 {
			t.Errorf("%s = %d to %q, %d bytes", path, w.Code, w.Header().Get("Location"), w.Body.Len())
		}
	}
	if s.source.reads != 0 {
		t.Error("the log was read for someone who isn't signed in")
	}
	if w := s.do("GET", "/login"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `href="/login/start"`) {
		t.Errorf("/login = %d", w.Code)
	}
	if w := s.do("POST", "/"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST / = %d", w.Code)
	}
	if w := s.do("GET", "/templates/layout.html"); w.Code != http.StatusNotFound {
		t.Errorf("a template is served: %d", w.Code)
	}
}

func TestSignInOpensThePages(t *testing.T) {
	s := newFixture(t, nil)
	start := s.do("GET", "/login/start")
	kept := cookie(start, attemptCookie)
	if kept == nil || kept.Value != "STATE.NONCE.VERIFIER" {
		t.Fatalf("the attempt isn't kept: %+v", kept)
	}
	back := s.do("GET", "/login/callback?state=STATE&code=CODE", kept)
	if back.Code != http.StatusSeeOther || back.Header().Get("Location") != "/" {
		t.Fatalf("callback = %d to %q", back.Code, back.Header().Get("Location"))
	}
	if len(s.claude.finished) != 1 || s.claude.finished[0] != attempt {
		t.Errorf("the sign-in ended with %+v", s.claude.finished)
	}
	if gone := cookie(back, attemptCookie); gone == nil || gone.MaxAge >= 0 {
		t.Errorf("the attempt can be used again: %+v", gone)
	}
	session := cookie(back, sessionCookie)
	if session == nil {
		t.Fatal("no session")
	}
	for _, c := range []*http.Cookie{kept, session} {
		if !strings.HasPrefix(c.Name, "__Host-") || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" || c.MaxAge <= 0 {
			t.Errorf("cookie %s isn't locked to the site: %+v", c.Name, c)
		}
	}

	for path, want := range map[string]string{
		"/":                     "Rendben megy, a mai keret 42%‑a fogyott el",
		"/forgalom":             "9 hívás 14 nap alatt",
		"/forgalom?napok=7":     "8 hívás 7 nap alatt",
		"/forgalom?napok=x":     "9 hívás 14 nap alatt",
		"/esemenyek":            "Elfogyott a napi BKK-keret. 2 hívás kapott emiatt hibát.",
		"/esemenyek?szint=WARN": "Egy hálózat elérte a napi hívásszámát: 203.0.113.7.",
	} {
		w := s.do("GET", path, session)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s = %d, without %q", path, w.Code, want)
		}
		if !strings.Contains(w.Body.String(), "15:40-kor frissítve") {
			t.Errorf("%s doesn't tell when the log was read", path)
		}
	}
	if w := s.do("GET", "/login", session); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Errorf("/login with a session = %d", w.Code)
	}
	if !strings.Contains(s.log.String(), `"msg":"signed in"`) || strings.Contains(s.log.String(), subject) {
		t.Errorf("log = %s", s.log)
	}
}

func TestOnlyOneAccountMayEnter(t *testing.T) {
	tests := []struct {
		name    string
		change  func(*fixture)
		options func(*Options)
		failure string
		logged  string
	}{
		{"another account", func(s *fixture) { s.claude.subject = "subject-of-a-stranger" }, nil, "fiok", `"subject":"subject-of-a-stranger"`},
		{"an account that starts the same", func(s *fixture) { s.claude.subject = subject + "2" }, nil, "fiok", ""},
		{"nobody is set", nil, func(o *Options) { o.Subject = "" }, "fiok", `"subject":"` + subject + `"`},
		{"nobody is set, and Claude names nobody", func(s *fixture) { s.claude.subject = "" }, func(o *Options) { o.Subject = "" }, "fiok", ""},
		{"not approved", func(s *fixture) { s.claude.err = claudelogin.ErrNotApproved }, nil, "jovahagyas", ""},
		{"failed", func(s *fixture) { s.claude.err = errors.New("token endpoint: status 400 (invalid_grant)") }, nil, "sikertelen", "invalid_grant"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s := newFixture(t, test.options)
			if test.change != nil {
				test.change(s)
			}
			back := s.signIn()
			if back.Code != http.StatusSeeOther || back.Header().Get("Location") != "/login?hiba="+test.failure {
				t.Errorf("callback = %d to %q", back.Code, back.Header().Get("Location"))
			}
			if c := cookie(back, sessionCookie); c != nil {
				t.Errorf("a session started: %+v", c)
			}
			if !strings.Contains(s.log.String(), test.logged) {
				t.Errorf("log = %s", s.log)
			}
			if w := s.do("GET", "/login?hiba="+test.failure); !strings.Contains(w.Body.String(), `role="alert"`) {
				t.Error("the sign-in page doesn't tell what happened")
			}
		})
	}
}

func TestCallbackNeedsTheBrowserThatStarted(t *testing.T) {
	s := newFixture(t, nil)
	for name, kept := range map[string]*http.Cookie{
		"no cookie":      nil,
		"another state":  {Name: attemptCookie, Value: "OTHER.NONCE.VERIFIER"},
		"a broken value": {Name: attemptCookie, Value: "STATE"},
	} {
		var cookies []*http.Cookie
		if kept != nil {
			cookies = append(cookies, kept)
		}
		back := s.do("GET", "/login/callback?state=STATE&code=CODE", cookies...)
		if back.Header().Get("Location") != "/login?hiba=sikertelen" || cookie(back, sessionCookie) != nil {
			t.Errorf("%s: callback to %q", name, back.Header().Get("Location"))
		}
	}
}

func TestSessionsEndAndCannotBeForged(t *testing.T) {
	s := newFixture(t, nil)
	session := cookie(s.signIn(), sessionCookie)
	enters := func(s *fixture, c *http.Cookie) bool { return s.do("GET", "/", c).Code == http.StatusOK }
	if !enters(s, session) {
		t.Fatal("the session doesn't work")
	}

	expires, seal, _ := strings.Cut(session.Value, ".")
	forged := map[string]string{
		"a later end":    "9999999999." + seal,
		"no seal":        expires + ".",
		"a changed seal": expires + "." + strings.Repeat("0", len(seal)),
		"empty":          "",
	}
	for name, value := range forged {
		if enters(s, &http.Cookie{Name: sessionCookie, Value: value}) {
			t.Errorf("a session with %s is accepted", name)
		}
	}
	if enters(newFixture(t, func(o *Options) { o.SessionKey = []byte("another key") }), session) {
		t.Error("a session of another key is accepted")
	}
	if enters(newFixture(t, func(o *Options) { o.Subject = "subject-of-the-next-operator" }), session) {
		t.Error("a session outlives the account that may enter")
	}
	if enters(newFixture(t, func(o *Options) { o.Subject = "" }), session) {
		t.Error("a session is accepted while nobody may enter")
	}

	s.now = s.now.Add(sessionLife - time.Second)
	if !enters(s, session) {
		t.Error("the session ended early")
	}
	s.now = s.now.Add(time.Second)
	if enters(s, session) {
		t.Error("the session didn't end")
	}
}

func TestLogoutEndsTheSession(t *testing.T) {
	s := newFixture(t, nil)
	session := cookie(s.signIn(), sessionCookie)

	r := httptest.NewRequest("POST", site+"/logout", nil)
	r.AddCookie(session)
	r.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || cookie(w, sessionCookie) != nil {
		t.Errorf("another website's form: %d", w.Code)
	}

	out := s.do("POST", "/logout", session)
	if gone := cookie(out, sessionCookie); out.Code != http.StatusSeeOther || gone == nil || gone.MaxAge >= 0 || gone.Value != "" {
		t.Errorf("logout = %d, %+v", out.Code, gone)
	}
	if w := s.do("GET", "/logout", session); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /logout = %d", w.Code)
	}
}

// callback sends the end of a sign-in as a network behind the proxy would, and
// returns where it leads.
func (s *fixture) callback(forwarded, kept string) string {
	s.t.Helper()
	r := httptest.NewRequest("GET", site+"/login/callback?state=STATE&code=CODE", nil)
	r.Header.Set("X-Forwarded-For", forwarded)
	if kept != "" {
		r.AddCookie(&http.Cookie{Name: attemptCookie, Value: kept})
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	return w.Header().Get("Location")
}

func TestAFloodOfCallbacksIsRefused(t *testing.T) {
	s := newFixture(t, nil)
	const kept = "STATE.NONCE.VERIFIER"
	refused := 0
	for i := range 30 {
		// The first entry is made up by the caller, to look like someone else.
		if s.callback(fmt.Sprintf("198.51.100.%d, 203.0.113.7", i), kept) == "/login?hiba=sok" {
			refused++
		}
	}
	if refused != 20 || len(s.claude.finished) != 10 {
		t.Errorf("%d of 30 refused, %d reached Claude", refused, len(s.claude.finished))
	}
	// The operator, on another network, can still sign in.
	if to := s.callback("203.0.113.8", kept); to != "/" {
		t.Errorf("the flood keeps others out: callback to %q", to)
	}
	s.now = s.now.Add(callbackEvery)
	if to := s.callback("203.0.113.7", kept); to != "/" {
		t.Errorf("after a rest: callback to %q", to)
	}
}

// A page of any website can make the operator's browser send callbacks, but not
// with the cookie of an attempt.
func TestStrayCallbacksDontCount(t *testing.T) {
	s := newFixture(t, nil)
	for i := range 30 {
		kept := ""
		if i%2 == 0 {
			kept = "OTHER.NONCE.VERIFIER"
		}
		if to := s.callback("203.0.113.7", kept); to != "/login?hiba=sikertelen" {
			t.Fatalf("a stray callback leads to %q", to)
		}
	}
	if len(s.claude.finished) != 0 {
		t.Errorf("%d stray callbacks reached Claude", len(s.claude.finished))
	}
	if n := strings.Count(s.log.String(), "sign-in failed"); n != 1 {
		t.Errorf("%d lines about them in the log, want 1", n)
	}
	if to := s.callback("203.0.113.7", "STATE.NONCE.VERIFIER"); to != "/" {
		t.Errorf("a real callback leads to %q", to)
	}
}

func TestNetworksAreBounded(t *testing.T) {
	var c callbackLimits
	now := at(24, 12, 0)
	from := func(i int) bool {
		r := httptest.NewRequest("GET", site, nil)
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("10.%d.%d.%d", i>>16, i>>8&255, i&255))
		return c.allow(r, now)
	}
	for i := range maxNetworks + 50 {
		from(i)
	}
	if len(c.known) != maxNetworks {
		t.Errorf("%d networks are kept, want %d", len(c.known), maxNetworks)
	}
	if from(maxNetworks + 50) {
		t.Error("newcomers don't share one limit while the list is full")
	}
	now = now.Add(time.Minute)
	if !from(maxNetworks+51) || len(c.known) != 1 {
		t.Errorf("%d networks after a rest, want 1", len(c.known))
	}
}

func TestEveryAnswerHasTheProtections(t *testing.T) {
	s := newFixture(t, nil)
	session := cookie(s.signIn(), sessionCookie)
	for _, path := range []string{"/", "/login", "/login/start", "/static/admin.css", "/health", "/nothing"} {
		h := s.do("GET", path, session).Header()
		csp := h.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe") {
			t.Errorf("%s: Content-Security-Policy = %q", path, csp)
		}
		// With no-referrer a browser hides the origin of the pages' own forms, and
		// the pages would refuse them.
		if h.Get("Cache-Control") != "no-store" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "same-origin" || h.Get("Strict-Transport-Security") == "" || h.Get("X-Robots-Tag") != "noindex" {
			t.Errorf("%s: headers = %v", path, h)
		}
	}
	if w := s.do("GET", "/static/admin.css"); w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") {
		t.Errorf("stylesheet = %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	// The pages keep to the policy: no scripts, and no styles of their own.
	for _, path := range []string{"/", "/keretek", "/forgalom", "/esemenyek", "/login"} {
		body := s.do("GET", path, session).Body.String()
		for _, banned := range []string{"<script", "<style", " style=", "onclick", "javascript:"} {
			if strings.Contains(strings.ToLower(body), banned) {
				t.Errorf("%s holds %q", path, banned)
			}
		}
	}
}

func TestOtherHostsLeadToTheSite(t *testing.T) {
	s := newFixture(t, nil)
	ask := func(method, address string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.handler.ServeHTTP(w, httptest.NewRequest(method, address, nil))
		return w
	}
	if w := ask("GET", "https://other.example/forgalom?napok=7"); w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != site+"/forgalom?napok=7" {
		t.Errorf("GET = %d to %q", w.Code, w.Header().Get("Location"))
	} else if w.Header().Get("X-Robots-Tag") != "noindex" {
		t.Errorf("GET: headers = %v", w.Header())
	}
	if w := ask("GET", "https://other.example//evil.example/"); !strings.HasPrefix(w.Header().Get("Location"), site+"/") {
		t.Errorf("redirect to %q", w.Header().Get("Location"))
	}
	if w := ask("POST", "https://other.example/logout"); w.Code != http.StatusMisdirectedRequest {
		t.Errorf("POST = %d", w.Code)
	}
	if w := ask("GET", "http://127.0.0.1:8080/health"); w.Code != http.StatusOK || w.Body.String() != "{\"status\":\"ok\"}\n" {
		t.Errorf("health = %d %q", w.Code, w.Body)
	}
}

func TestTheAddressMustBeASiteWithTLS(t *testing.T) {
	for _, address := range []string{"", "admin.example", "http://admin.example", "https://admin.example/", "https://admin.example/admin", "https://"} {
		if _, err := New(Options{URL: address}); err == nil {
			t.Errorf("%q is accepted", address)
		}
	}
}

func TestTheLogIsReadOnceInAWhile(t *testing.T) {
	s := newFixture(t, nil)
	session := cookie(s.signIn(), sessionCookie)
	s.do("GET", "/", session)
	s.do("GET", "/forgalom", session)
	if s.source.reads != 1 {
		t.Errorf("%d reads for two pages", s.source.reads)
	}
	if want := at(24, 0, 0).AddDate(0, 0, -29); !s.source.since.Equal(want) {
		t.Errorf("read since %v, want %v", s.source.since, want)
	}
	s.now = s.now.Add(fresh)
	if w := s.do("GET", "/", session); s.source.reads != 2 || !strings.Contains(w.Body.String(), "15:41-kor frissítve") {
		t.Errorf("%d reads after a minute", s.source.reads)
	}
}

func TestAFailedReadIsTold(t *testing.T) {
	s := newFixture(t, nil)
	session := cookie(s.signIn(), sessionCookie)
	s.source.err = errors.New("cloud logging: status 403 (PERMISSION_DENIED)")
	w := s.do("GET", "/", session)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "status 403 (PERMISSION_DENIED)") || !strings.Contains(w.Body.String(), "A napló most nem olvasható") {
		t.Errorf("page = %d %s", w.Code, w.Body)
	}
	s.source.err = nil
	if w := s.do("GET", "/", session); w.Code != http.StatusOK {
		t.Errorf("after the log is back: %d", w.Code)
	}
}

func TestPagesTellWhenLinesAreLeftOut(t *testing.T) {
	s := newFixture(t, nil)
	session := cookie(s.signIn(), sessionCookie)
	const notice = "több sor volt"
	if w := s.do("GET", "/", session); strings.Contains(w.Body.String(), notice) {
		t.Error("a complete log is called incomplete")
	}
	s.source.snap.Complete = false
	s.now = s.now.Add(fresh)
	if w := s.do("GET", "/", session); !strings.Contains(w.Body.String(), notice) {
		t.Error("an incomplete log isn't told")
	}
}

func TestTextFromTheLogIsShownAsText(t *testing.T) {
	s := newFixture(t, nil)
	session := cookie(s.signIn(), sessionCookie)
	const harm = `<img src=x onerror=alert(1)>"'`
	s.source.snap.Events[0].Network, s.source.snap.Events[0].Client = harm, harm
	s.source.snap.Calls[0].Client, s.source.snap.Started.Version = harm, harm
	for _, path := range []string{"/", "/forgalom", "/esemenyek"} {
		body := s.do("GET", path, session).Body.String()
		if strings.Contains(body, "<img") || !strings.Contains(body, "&lt;img src=x") {
			t.Errorf("%s shows text from the log as markup", path)
		}
	}
}

func TestTrafficShowsPeopleAndEmptyAnswers(t *testing.T) {
	s := newFixture(t, nil)
	session := cookie(s.signIn(), sessionCookie)
	const people, empty = "Hányan használják ChatGPT-ből?", "Mikor nem volt találat?"
	if page := s.do("GET", "/forgalom", session).Body.String(); strings.Contains(page, people) || strings.Contains(page, empty) {
		t.Error("the page has a heading with nothing under it")
	}
	s.now = s.now.Add(time.Hour) // the log is read again
	s.source.snap.People = []Line{{Day: "2026-12-23", People: 7}, {Day: "2026-12-23", People: 4}}
	s.source.snap.Calls[0].Why = "no_departure"
	page := s.do("GET", "/forgalom", session).Body.String()
	for _, want := range []string{people, "7–11", empty, "semmi sem indul a kért időben"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page doesn't have %q", want)
		}
	}
}
