package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/settings"
)

// store stands for the document that keeps the settings.
type store struct {
	text     string
	written  time.Time
	readErr  error
	writeErr error
	writes   int
}

func (s *store) Read(context.Context) (string, time.Time, error) {
	return s.text, s.written, s.readErr
}

func (s *store) Write(_ context.Context, text string) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	s.text, s.writes = text, s.writes+1
	return nil
}

// operator is a fixture with a store, and someone signed in.
type operator struct {
	*fixture
	store   *store
	session *http.Cookie
}

func newOperator(t *testing.T, stored string) *operator {
	t.Helper()
	o := &operator{store: &store{text: stored}}
	o.fixture = newFixture(t, func(options *Options) { options.Settings = o.store })
	o.session = cookie(o.signIn(), sessionCookie)
	return o
}

var tokenField = regexp.MustCompile(`name="jel" value="([0-9a-f]{64})"`)

// token returns what the page puts into its forms for a session.
func (o *operator) token(session *http.Cookie) string {
	o.t.Helper()
	found := tokenField.FindStringSubmatch(o.do("GET", "/vezerles", session).Body.String())
	if found == nil {
		o.t.Fatal("the page has no form with a token")
	}
	return found[1]
}

// send posts a form as given.
func (o *operator) send(form url.Values, origin string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	o.t.Helper()
	r := httptest.NewRequest("POST", site+"/vezerles", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	o.handler.ServeHTTP(w, r)
	return w
}

// change posts a form the way the page does, and returns where it leads.
func (o *operator) change(pairs ...string) string {
	o.t.Helper()
	form := url.Values{"jel": {o.token(o.session)}}
	for i := 0; i < len(pairs); i += 2 {
		form.Set(pairs[i], pairs[i+1])
	}
	w := o.send(form, site, o.session)
	if w.Code != http.StatusSeeOther {
		o.t.Fatalf("change %v = %d %s", pairs, w.Code, w.Body)
	}
	return w.Header().Get("Location")
}

func TestControlNeedsASession(t *testing.T) {
	o := newOperator(t, "")
	if w := o.do("GET", "/vezerles"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" || w.Body.Len() > 100 {
		t.Errorf("page = %d to %q, %d bytes", w.Code, w.Header().Get("Location"), w.Body.Len())
	}
	form := url.Values{"jel": {o.token(o.session)}, "mit": {"allapot"}, "allapot": {"szunet"}}
	if w := o.send(form, site); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Errorf("a form without a session = %d to %q", w.Code, w.Header().Get("Location"))
	}
	o.now = o.now.Add(sessionLife)
	if w := o.send(form, site, o.session); w.Header().Get("Location") != "/login" {
		t.Errorf("a form after the session ended = %d to %q", w.Code, w.Header().Get("Location"))
	}
	if o.store.writes != 0 {
		t.Error("the settings changed without a session")
	}
}

func TestChangesNeedThePageOfTheSession(t *testing.T) {
	o := newOperator(t, "")
	token := o.token(o.session)
	form := func(token string) url.Values {
		return url.Values{"jel": {token}, "mit": {"allapot"}, "allapot": {"szunet"}}
	}
	for name, origin := range map[string]string{"another website": "https://evil.example", "no origin": "", "null origin": "null"} {
		if w := o.send(form(token), origin, o.session); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	// A later session has another token, and the token of this one is of no use
	// with it.
	o.now = o.now.Add(time.Hour)
	later := cookie(o.signIn(), sessionCookie)
	if o.token(later) == token {
		t.Error("two sessions share a token")
	}
	for name, token := range map[string]string{"no token": "", "token of another session": token, "made up": strings.Repeat("0", 64)} {
		if w := o.send(form(token), site, later); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if o.store.writes != 0 {
		t.Fatal("the settings changed by a form that isn't the page's")
	}
	if w := o.send(form(o.token(later)), site, later); w.Code != http.StatusSeeOther || o.store.writes != 1 {
		t.Errorf("the page's own form = %d, %d writes", w.Code, o.store.writes)
	}
}

func TestStateAndMessageAreSaved(t *testing.T) {
	o := newOperator(t, "")
	if to := o.change("mit", "allapot", "allapot", "uzenettel", "uzenet", "  A BKK adatai\r\n most   akadoznak. "); to != "/vezerles?mentve" {
		t.Fatalf("leads to %q", to)
	}
	if want := `{"state":"notice","message":"A BKK adatai most akadoznak."}`; o.store.text != want {
		t.Errorf("stored %s, want %s", o.store.text, want)
	}
	if log := o.log.String(); !strings.Contains(log, `"msg":"settings saved"`) || !strings.Contains(log, `"state":"notice"`) {
		t.Errorf("the change isn't in the log: %s", log)
	}

	o.store.written = at(24, 15, 39)
	body := o.do("GET", "/vezerles?mentve", o.session).Body.String()
	for _, want := range []string{"Elmentve.", `value="uzenettel" checked`, ">A BKK adatai most akadoznak.</textarea>", "Utolsó mentés: ma, 15:39."} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(body, `value="fut" checked`) || strings.Contains(body, `value="szunet" checked`) {
		t.Error("another state is chosen too")
	}

	// A pause needs no message, and a server that only runs keeps one for later.
	o.change("mit", "allapot", "allapot", "szunet", "uzenet", "")
	if want := `{"state":"paused"}`; o.store.text != want {
		t.Errorf("stored %s, want %s", o.store.text, want)
	}
	o.change("mit", "allapot", "allapot", "fut", "uzenet", "Karbantartás 22 órától.")
	if want := `{"message":"Karbantartás 22 órától."}`; o.store.text != want {
		t.Errorf("stored %s, want %s", o.store.text, want)
	}
}

func TestAChangeKeepsTheRest(t *testing.T) {
	o := newOperator(t, `{"state":"notice","message":"m","daily_limit":300,"blocked":["203.0.113.0/24"]}`)
	o.change("mit", "allapot", "allapot", "szunet", "uzenet", "m")
	if want := `{"state":"paused","message":"m","daily_limit":300,"blocked":["203.0.113.0/24"]}`; o.store.text != want {
		t.Errorf("stored %s, want %s", o.store.text, want)
	}
	o.change("mit", "keret", "keret", "")
	if want := `{"state":"paused","message":"m","blocked":["203.0.113.0/24"]}`; o.store.text != want {
		t.Errorf("stored %s, want %s", o.store.text, want)
	}
}

func TestTheLimitIsSetAndCleared(t *testing.T) {
	o := newOperator(t, "")
	if to := o.change("mit", "keret", "keret", " 2000 "); to != "/vezerles?mentve" || o.store.text != `{"daily_limit":2000}` {
		t.Errorf("leads to %q, stored %s", to, o.store.text)
	}
	body := o.do("GET", "/vezerles", o.session).Body.String()
	if !strings.Contains(body, `name="keret" min="1" max="1000000" inputmode="numeric" value="2000"`) || !strings.Contains(body, "A szerver saját kerete 500.") {
		t.Error("the page doesn't show the limits")
	}
	if to := o.change("mit", "keret", "keret", ""); to != "/vezerles?mentve" || o.store.text != `{}` {
		t.Errorf("leads to %q, stored %s", to, o.store.text)
	}
}

func TestNetworksAreBlockedAndFreed(t *testing.T) {
	o := newOperator(t, "")
	o.change("mit", "tilt", "halozat", " 203.0.113.7 ")
	o.change("mit", "tilt", "halozat", "2001:db8::1234/64")
	o.change("mit", "tilt", "halozat", "203.0.113.7/32") // the same once more
	if want := `{"blocked":["203.0.113.7/32","2001:db8::/64"]}`; o.store.text != want {
		t.Fatalf("stored %s, want %s", o.store.text, want)
	}
	body := o.do("GET", "/vezerles", o.session).Body.String()
	if !strings.Contains(body, "<td>203.0.113.7/32</td>") || !strings.Contains(body, `name="halozat" value="2001:db8::/64"`) {
		t.Error("the page doesn't list the blocked networks")
	}
	if to := o.change("mit", "felold", "halozat", "203.0.113.7/32"); to != "/vezerles?mentve" || o.store.text != `{"blocked":["2001:db8::/64"]}` {
		t.Errorf("leads to %q, stored %s", to, o.store.text)
	}
}

func TestWhatCannotBeSavedIsTold(t *testing.T) {
	stored := `{"daily_limit":300}`
	o := newOperator(t, stored)
	full := `{"blocked":["` + strings.Join(manyNetworks(settings.MaxBlocked), `","`) + `"]}`
	tests := []struct {
		name   string
		stored string
		pairs  []string
		want   string
	}{
		{"a notice without a message", stored, []string{"mit", "allapot", "allapot", "uzenettel", "uzenet", " \n "}, "uzenet"},
		{"a long message", stored, []string{"mit", "allapot", "allapot", "szunet", "uzenet", strings.Repeat("á", settings.MaxMessage+1)}, "uzenet"},
		{"a character that can't be seen", stored, []string{"mit", "allapot", "allapot", "szunet", "uzenet", "a\u200bb"}, "uzenet"},
		{"a limit that isn't a number", stored, []string{"mit", "keret", "keret", "sok"}, "keret"},
		{"a limit of nothing", stored, []string{"mit", "keret", "keret", "0"}, "keret"},
		{"a limit below nothing", stored, []string{"mit", "keret", "keret", "-5"}, "keret"},
		{"a limit beyond any use", stored, []string{"mit", "keret", "keret", "1000001"}, "keret"},
		{"something that is no network", stored, []string{"mit", "tilt", "halozat", "example.com"}, "halozat"},
		{"no network", stored, []string{"mit", "tilt", "halozat", ""}, "halozat"},
		{"one network too many", full, []string{"mit", "tilt", "halozat", "198.51.100.1"}, "halozat"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			o.store.text = test.stored
			if to := o.change(test.pairs...); to != "/vezerles?hiba="+test.want {
				t.Errorf("leads to %q", to)
			}
			if o.store.writes != 0 || o.store.text != test.stored {
				t.Errorf("stored %s after %d writes", o.store.text, o.store.writes)
			}
			if body := o.do("GET", "/vezerles?hiba="+test.want, o.session).Body.String(); !strings.Contains(body, `class="note warn" role="status">Nem mentettem el.`) {
				t.Error("the page doesn't tell")
			}
		})
	}
	// The page only sends what it knows, so the rest get a plain refusal.
	for name, pairs := range map[string][]string{"an unknown form": {"mit", "torol"}, "an unknown state": {"mit", "allapot", "allapot", "ki"}} {
		form := url.Values{"jel": {o.token(o.session)}}
		for i := 0; i < len(pairs); i += 2 {
			form.Set(pairs[i], pairs[i+1])
		}
		if w := o.send(form, site, o.session); w.Code != http.StatusBadRequest || o.store.writes != 0 {
			t.Errorf("%s: %d, %d writes", name, w.Code, o.store.writes)
		}
	}
	big := url.Values{"jel": {o.token(o.session)}, "mit": {"allapot"}, "allapot": {"szunet"}, "uzenet": {strings.Repeat("a", maxForm)}}
	if w := o.send(big, site, o.session); w.Code != http.StatusBadRequest || o.store.writes != 0 {
		t.Errorf("a form that is too big: %d, %d writes", w.Code, o.store.writes)
	}
}

func manyNetworks(n int) []string {
	var list []string
	for i := range n {
		list = append(list, fmt.Sprintf("10.0.0.%d/32", i))
	}
	return list
}

func TestAStoreThatFailsIsTold(t *testing.T) {
	o := newOperator(t, `{"state":"paused"}`)
	token := o.token(o.session)
	form := url.Values{"jel": {token}, "mit": {"allapot"}, "allapot": {"fut"}}

	o.store.writeErr = errors.New("firestore: status 403 (PERMISSION_DENIED)")
	if w := o.send(form, site, o.session); w.Header().Get("Location") != "/vezerles?hiba=tarolo" {
		t.Errorf("a failed write leads to %q", w.Header().Get("Location"))
	}
	if !strings.Contains(o.log.String(), "the settings can't be written") {
		t.Error("the failed write isn't in the log")
	}
	o.store.writeErr = nil

	// What can't be read isn't written over: the change would drop the rest.
	o.store.readErr = errors.New("firestore: status 503 (UNAVAILABLE)")
	if w := o.send(form, site, o.session); w.Header().Get("Location") != "/vezerles?hiba=tarolo" || o.store.writes != 0 {
		t.Errorf("a failed read leads to %q, %d writes", w.Header().Get("Location"), o.store.writes)
	}
	w := o.do("GET", "/vezerles", o.session)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "status 503 (UNAVAILABLE)") || !strings.Contains(w.Body.String(), "Ne ments") {
		t.Errorf("page = %d", w.Code)
	}
	// The other pages are about the log, and show it.
	if w := o.do("GET", "/", o.session); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Rendben megy") {
		t.Errorf("overview = %d", w.Code)
	}
}

func TestSettingsThatCannotBeUsedGiveWayToNewOnes(t *testing.T) {
	o := newOperator(t, `{"state":"gone"}`)
	if w := o.do("GET", "/vezerles", o.session); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `value="fut" checked`) {
		t.Errorf("page = %d", w.Code)
	}
	if !strings.Contains(o.log.String(), "the stored settings can't be used") {
		t.Error("the log doesn't tell")
	}
	o.change("mit", "keret", "keret", "100")
	if o.store.text != `{"daily_limit":100}` {
		t.Errorf("stored %s", o.store.text)
	}
}

func TestControlIsOffWithoutAStore(t *testing.T) {
	s := newFixture(t, nil)
	session := cookie(s.signIn(), sessionCookie)
	w := s.do("GET", "/vezerles", session)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "nincs bekapcsolva") || strings.Contains(w.Body.String(), "<form method=\"post\" action=\"/vezerles\"") {
		t.Errorf("page = %d %s", w.Code, w.Body)
	}
	if w := s.do("GET", "/", session); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `>Fut</span>`) {
		t.Errorf("overview = %d", w.Code)
	}
}

func TestControlOpensWithoutTheLog(t *testing.T) {
	o := newOperator(t, "")
	o.source.err = errors.New("cloud logging: status 403 (PERMISSION_DENIED)")
	w := o.do("GET", "/vezerles", o.session)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Állapot mentése") || strings.Contains(w.Body.String(), "A szerver saját kerete") {
		t.Errorf("page = %d", w.Code)
	}
	if to := o.change("mit", "allapot", "allapot", "szunet"); to != "/vezerles?mentve" {
		t.Errorf("leads to %q", to)
	}
}

// The page that pauses the server must open while a long log is read.
func TestControlDoesNotWaitForTheLog(t *testing.T) {
	o := newOperator(t, "")
	o.source.block, o.source.reading = make(chan struct{}), make(chan struct{})
	reading := make(chan struct{})
	go func() {
		defer close(reading)
		o.do("GET", "/", o.session)
	}()
	defer func() { <-reading }()
	defer close(o.source.block)
	<-o.source.reading
	opened := make(chan int)
	go func() { opened <- o.do("GET", "/vezerles", o.session).Code }()
	select {
	case code := <-opened:
		if code != http.StatusOK {
			t.Errorf("page = %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Error("the page waits for the log")
	}
}

func TestControlTellsAPauseThatItCannotEnd(t *testing.T) {
	o := newOperator(t, "")
	const note = "Ezt innen nem lehet feloldani"
	if strings.Contains(o.do("GET", "/vezerles", o.session).Body.String(), note) {
		t.Error("a server that runs is called paused")
	}
	o.source.snap.Started.Paused = true
	o.now = o.now.Add(fresh)
	if !strings.Contains(o.do("GET", "/vezerles", o.session).Body.String(), note) {
		t.Error("the pause of the server's own setting isn't told")
	}
}

func TestOverviewShowsWhatTheOperatorSet(t *testing.T) {
	tests := []struct {
		name   string
		stored string
		want   []string
	}{
		{"nothing", ``, []string{`<span class="state">Fut</span>`, "/ 500"}},
		{"a notice", `{"state":"notice","message":"A 4-es metró adatai hiányosak."}`,
			[]string{`<span class="state">Fut, üzenettel</span>`, "Minden válasz mellé ez az üzenet megy: „A 4-es metró adatai hiányosak.”", "Rendben megy"}},
		{"a pause", `{"state":"paused","message":"A BKK rendszere áll."}`,
			[]string{`<span class="state paused">Szünetel</span>`, "A válaszok helyett ez az üzenet megy: „A BKK rendszere áll.”", "A szerver szünetel"}},
		{"a lower limit", `{"daily_limit":250}`, []string{"/ 250", "Fogytán a mai keret, 85% már elment"}},
		{"a limit above the server's", `{"daily_limit":9000}`, []string{"/ 500"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			o := newOperator(t, test.stored)
			body := o.do("GET", "/", o.session).Body.String()
			for _, want := range test.want {
				if !strings.Contains(body, want) {
					t.Errorf("the overview lacks %q", want)
				}
			}
		})
	}
}

func TestTheOperatorsTextIsShownAsText(t *testing.T) {
	const harm = `</textarea><img src=x onerror=alert(1)>"'`
	o := newOperator(t, "")
	o.change("mit", "allapot", "allapot", "uzenettel", "uzenet", harm)
	for _, path := range []string{"/", "/vezerles"} {
		body := o.do("GET", path, o.session).Body.String()
		if strings.Contains(body, "<img") || !strings.Contains(body, "&lt;img src=x") {
			t.Errorf("%s shows the message as markup", path)
		}
		for _, banned := range []string{"<script", "<style", " style=", "onclick", "javascript:"} {
			if strings.Contains(strings.ToLower(body), banned) {
				t.Errorf("%s holds %q", path, banned)
			}
		}
	}
}
