// Package admin serves pages about the transit server for the one person who
// runs it: how much of the day's limit is used, who calls, and what went wrong.
// They show what the server wrote to its log, so they hold nothing about what
// was asked. One page changes the server: it stores the operator's settings,
// which the server reads (see package settings).
//
// The person signs in with their Claude account. Nothing is behind the sign-in
// but this package's own checks, so every page except the sign-in asks for a
// session.
package admin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/Triphace/bp-tranzit-mcp/internal/claudelogin"
)

//go:embed templates static
var files embed.FS

// SignIn is the sign-in with Claude, as claudelogin.Client does it.
type SignIn interface {
	Start() (claudelogin.Attempt, string)
	Finish(ctx context.Context, a claudelogin.Attempt, query url.Values) (subject string, err error)
}

// Source is the log of the transit server.
type Source interface {
	Read(ctx context.Context, since time.Time) (*Snapshot, error)
	Started(ctx context.Context, since time.Time) (*Line, error)
}

// Options configures the pages.
type Options struct {
	// URL is where browsers reach the pages, such as https://admin.example.com.
	URL string
	// Subject is the name that Anthropic gives this app for the one Claude
	// account that may enter. Nobody may enter while it is empty.
	Subject string
	// SessionKey signs the sessions. Changing it ends them all.
	SessionKey []byte
	SignIn     SignIn
	Log        Source
	Location   *time.Location // Europe/Budapest
	Now        func() time.Time
	Logger     *slog.Logger

	// Settings keeps what the operator changes about the server. The page that
	// changes them is off while it is nil.
	Settings Store
}

const (
	sessionCookie = "__Host-session"
	attemptCookie = "__Host-login"
	sessionLife   = 12 * time.Hour
	attemptLife   = 10 * time.Minute
	logDays       = 30               // what Cloud Logging keeps by default
	fresh         = time.Minute      // how long a read of the log is shown
	readTimeout   = 40 * time.Second // for one read of the log
)

type server struct {
	o         Options
	host      string
	pages     map[string]*template.Template
	callbacks callbackLimits
	strays    rate.Sometimes // for the log

	mu   sync.Mutex
	snap *Snapshot
	read time.Time
}

// New returns the handler of the pages.
func New(o Options) (http.Handler, error) {
	u, err := url.Parse(o.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || o.URL != "https://"+u.Host {
		return nil, errors.New("the address of the pages must look like https://admin.example.com, without a path")
	}
	s := &server{o: o, host: u.Host, pages: map[string]*template.Template{}, strays: rate.Sometimes{Interval: time.Minute}}
	for _, name := range []string{"login", "overview", "limits", "traffic", "events", "control", "failure"} {
		s.pages[name], err = template.ParseFS(files, "templates/layout.html", "templates/"+name+".html")
		if err != nil {
			return nil, err
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`+"\n")
	})
	mux.Handle("GET /static/", http.FileServerFS(files))
	mux.HandleFunc("GET /login", s.login)
	mux.HandleFunc("GET /login/start", s.start)
	mux.HandleFunc("GET /login/callback", s.callback)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /{$}", s.signedIn(s.overview))
	mux.HandleFunc("GET /keretek", s.signedIn(s.limits))
	mux.HandleFunc("GET /forgalom", s.signedIn(s.traffic))
	mux.HandleFunc("GET /esemenyek", s.signedIn(s.events))
	mux.HandleFunc("GET /vezerles", s.signedIn(s.control))
	mux.HandleFunc("POST /vezerles", s.change)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// No scripts at all, and styles only from the server itself.
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		// Not no-referrer: browsers then send "Origin: null" with the forms of the
		// pages too, and those would be refused as another website's.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Strict-Transport-Security", "max-age=31536000")
		h.Set("Cache-Control", "no-store")
		// Here and not in the pages alone, so redirects and errors have it too. A
		// robots.txt would keep search engines from ever reading it.
		h.Set("X-Robots-Tag", "noindex")
		// Cookies and the sign-in belong to one host. A platform can give the
		// program more names than that.
		if r.Host != s.host && r.URL.Path != "/health" {
			if r.Method != http.MethodGet {
				http.Error(w, "wrong host", http.StatusMisdirectedRequest)
				return
			}
			http.Redirect(w, r, s.o.URL+r.URL.RequestURI(), http.StatusPermanentRedirect)
			return
		}
		mux.ServeHTTP(w, r)
	}), nil
}

// view is what every page gets.
type view struct {
	Title     string
	Current   string // the page in the menu; none before the sign-in
	Refreshed string
	Partial   bool // the log held more lines than were read
	Page      any
}

func (s *server) show(w http.ResponseWriter, status int, name string, v view) {
	var page bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&page, "layout", v); err != nil {
		s.o.Logger.Error("page", "name", name, "error", err.Error())
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = page.WriteTo(w)
}

func (s *server) cookie(name, value string, life time.Duration) *http.Cookie {
	c := &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: int(life.Seconds())}
	if value == "" {
		c.MaxAge = -1 // delete it
	}
	return c
}

// seal signs the time when a session ends. The subject is part of what is
// signed, so a session ends when another account becomes the one that may enter.
func (s *server) seal(expires string) string {
	mac := hmac.New(sha256.New, s.o.SessionKey)
	mac.Write([]byte("session\n" + expires + "\n" + s.o.Subject))
	return hex.EncodeToString(mac.Sum(nil))
}

// session returns when the session of a request ends, as its cookie holds it,
// and whether the request has a session at all.
func (s *server) session(r *http.Request) (expires string, ok bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return "", false
	}
	expires, seal, _ := strings.Cut(c.Value, ".")
	end, err := strconv.ParseInt(expires, 10, 64)
	return expires, err == nil && hmac.Equal([]byte(seal), []byte(s.seal(expires))) && s.o.Now().Unix() < end
}

func (s *server) hasSession(r *http.Request) bool {
	_, ok := s.session(r)
	return ok
}

func (s *server) signedIn(page http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.hasSession(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		page(w, r)
	}
}

var loginErrors = map[string]string{
	"jovahagyas": "A belépés nem jött létre, mert a Claude nem adott jóváhagyást. Lehet, hogy elutasítottad, vagy ez a fiók nem hagyhat jóvá belépést.",
	"fiok":       "Ez a Claude-fiók nem léphet be erre az oldalra.",
	"sikertelen": "A belépés nem sikerült. Próbáld újra. Ha megint nem megy, az oldal naplója megmondja az okát.",
	"sok":        "Túl sok belépési kísérlet érkezett. Várj egy percet, aztán próbáld újra.",
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if s.hasSession(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.show(w, http.StatusOK, "login", view{Title: "Belépés", Page: loginErrors[r.URL.Query().Get("hiba")]})
}

func (s *server) start(w http.ResponseWriter, r *http.Request) {
	a, address := s.o.SignIn.Start()
	// The values stay in this browser, where pages of other websites can't read
	// or set them. The cookie must arrive with the redirect from Claude, which
	// SameSite=Lax allows.
	http.SetCookie(w, s.cookie(attemptCookie, a.State+"."+a.Nonce+"."+a.Verifier, attemptLife))
	http.Redirect(w, r, address, http.StatusFound)
}

func (s *server) callback(w http.ResponseWriter, r *http.Request) {
	// Every outcome ends in a redirect, so that the code doesn't stay in the
	// address bar.
	back := func(failure string) { http.Redirect(w, r, "/login?hiba="+failure, http.StatusSeeOther) }
	var a claudelogin.Attempt
	if c, err := r.Cookie(attemptCookie); err == nil {
		if parts := strings.Split(c.Value, "."); len(parts) == 3 {
			a = claudelogin.Attempt{State: parts[0], Nonce: parts[1], Verifier: parts[2]}
		}
	}
	http.SetCookie(w, s.cookie(attemptCookie, "", 0)) // an attempt is good for one callback

	// A callback that doesn't belong to an attempt of this browser goes no
	// further, and doesn't count: any website can make a browser send one.
	if a.State == "" || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("state")), []byte(a.State)) != 1 {
		s.strays.Do(func() {
			s.o.Logger.Warn("sign-in failed", "error", "the callback doesn't belong to a sign-in of this browser")
		})
		back("sikertelen")
		return
	}
	// The rest make the server call Claude, so a flood of them is refused.
	if !s.callbacks.allow(r, s.o.Now()) {
		back("sok")
		return
	}
	subject, err := s.o.SignIn.Finish(r.Context(), a, r.URL.Query())
	switch {
	case errors.Is(err, claudelogin.ErrNotApproved):
		s.o.Logger.Info("sign-in not approved at Claude")
		back("jovahagyas")
	case err != nil:
		s.o.Logger.Warn("sign-in failed", "error", err.Error())
		back("sikertelen")
	case s.o.Subject == "" || subtle.ConstantTimeCompare([]byte(subject), []byte(s.o.Subject)) != 1:
		// The subject is logged so that the operator can make it the one that
		// may enter. It names an account only to this app.
		s.o.Logger.Warn("sign-in refused: not the account that may enter", "subject", subject)
		back("fiok")
	default:
		expires := strconv.FormatInt(s.o.Now().Add(sessionLife).Unix(), 10)
		http.SetCookie(w, s.cookie(sessionCookie, expires+"."+s.seal(expires), sessionLife))
		s.o.Logger.Info("signed in")
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	// Browsers name the page that sends a form. Another website's form is refused.
	if origin := r.Header.Get("Origin"); origin != s.o.URL {
		http.Error(w, "this form is from another website", http.StatusForbidden)
		return
	}
	http.SetCookie(w, s.cookie(sessionCookie, "", 0))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// now returns the time in Budapest.
func (s *server) now() time.Time { return s.o.Now().In(s.o.Location) }

// snapshot reads the log, at most once in a while.
func (s *server) snapshot(ctx context.Context) (*Snapshot, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.snap != nil && now.Sub(s.read) < fresh {
		return s.snap, s.read, nil
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	snap, err := s.o.Log.Read(ctx, since(now, logDays))
	if err != nil {
		return nil, now, err
	}
	s.snap, s.read = snap, now
	return snap, now, nil
}

// page shows a page about a snapshot of the log.
func (s *server) page(w http.ResponseWriter, r *http.Request, name, title string, build func(*Snapshot, time.Time) any) {
	snap, read, err := s.snapshot(r.Context())
	if err != nil {
		s.o.Logger.Error("the log can't be read", "error", err.Error())
		s.show(w, http.StatusBadGateway, "failure", view{Title: "A napló most nem olvasható", Current: name, Page: err.Error()})
		return
	}
	s.show(w, http.StatusOK, name, view{Title: title, Current: name, Refreshed: read.Format("15:04"), Partial: !snap.Complete, Page: build(snap, s.now())})
}

func (s *server) overview(w http.ResponseWriter, r *http.Request) {
	// The page is about the log. It is shown without the operator's settings if
	// those can't be read.
	set, _, err := s.stored(r.Context())
	if err != nil {
		s.o.Logger.Error("the settings can't be read", "error", err.Error())
	}
	s.page(w, r, "overview", "Áttekintés", func(snap *Snapshot, now time.Time) any { return makeOverview(snap, now, set) })
}

func (s *server) limits(w http.ResponseWriter, r *http.Request) {
	set, _, err := s.stored(r.Context())
	if err != nil {
		s.o.Logger.Error("the settings can't be read", "error", err.Error())
	}
	day := r.URL.Query().Get("nap")
	s.page(w, r, "limits", "Keretek", func(snap *Snapshot, now time.Time) any { return makeLimits(snap, now, set, day) })
}

func (s *server) traffic(w http.ResponseWriter, r *http.Request) {
	days := 14
	switch r.URL.Query().Get("napok") {
	case "7":
		days = 7
	case "30":
		days = 30
	}
	s.page(w, r, "traffic", "Forgalom", func(snap *Snapshot, now time.Time) any { return makeTraffic(snap, now, days) })
}

func (s *server) events(w http.ResponseWriter, r *http.Request) {
	level := r.URL.Query().Get("szint")
	if level != "WARN" && level != "ERROR" {
		level = ""
	}
	s.page(w, r, "events", "Események", func(snap *Snapshot, now time.Time) any { return makeEvents(snap, now, level) })
}
