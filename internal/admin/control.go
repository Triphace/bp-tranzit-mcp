package admin

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/netaddr"
	"github.com/Triphace/bp-tranzit-mcp/internal/settings"
)

// Store keeps what the operator changes about the server, as one text. The
// server reads the same text.
type Store interface {
	// Read returns the text and when it was written. Both are empty if nothing
	// was written yet.
	Read(ctx context.Context) (text string, written time.Time, err error)
	Write(ctx context.Context, text string) error
}

const (
	storeTimeout = 10 * time.Second
	maxForm      = 16 << 10
	// How long the page that changes the settings waits for the log. It only
	// looks up there how the server was started, and must open without it too.
	logWait = 5 * time.Second
)

// stored returns what the operator has set, and when. Without a store that is
// nothing.
func (s *server) stored(ctx context.Context) (settings.Settings, time.Time, error) {
	if s.o.Settings == nil {
		return settings.Settings{}, time.Time{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	text, written, err := s.o.Settings.Read(ctx)
	if err != nil {
		return settings.Settings{}, time.Time{}, err
	}
	set, err := settings.Parse(text)
	if err != nil {
		// The server works without settings that it can't use, so the page shows
		// none. The next change puts good ones in their place.
		s.o.Logger.Warn("the stored settings can't be used", "error", err.Error())
		return settings.Settings{}, written, nil
	}
	return set, written, nil
}

// formToken ties a form to the session that it was shown in. Another website
// can't read it, so it can't make the browser send a form that counts.
func (s *server) formToken(expires string) string {
	mac := hmac.New(sha256.New, s.o.SessionKey)
	mac.Write([]byte("form\n" + expires + "\n" + s.o.Subject))
	return hex.EncodeToString(mac.Sum(nil))
}

// The values of the forms, and the states that they stand for.
var states = map[string]string{"fut": settings.Running, "uzenettel": settings.Notice, "szunet": settings.Paused}

const savedText = "Elmentve."

var controlErrors = map[string]string{
	"uzenet":  "Nem mentettem el. Az üzenet legfeljebb 300 karakter lehet, és a válaszok mellé csak akkor mehet, ha nem üres.",
	"keret":   "Nem mentettem el. A napi keret egész szám legyen, legalább 1. Üresen hagyva a szerver saját kerete érvényes.",
	"halozat": "Nem mentettem el. A hálózat így nézzen ki: 203.0.113.7, 203.0.113.0/24 vagy 2001:db8::/64. Legfeljebb 100 lehet tiltva.",
	"tarolo":  "Nem sikerült elmenteni, mert a beállítások tárolója nem válaszolt, vagy az oldal nem írhat bele. A szerver a korábbi beállítással megy tovább.",
}

type control struct {
	Off     bool   // the pages have no store for settings
	Failure string // why the settings can't be read
	Flash   string // what the last change came to
	Failed  bool   // it came to nothing
	Token   string
	State   string
	Message string
	Max     int    // characters of a message
	Limit   string // the operator's daily limit; empty if there is none
	Started string // the limit that the server was started with; empty if the log doesn't tell it
	Fixed   bool   // the server was started paused, which the settings can't undo
	Blocked []string
	Written string
}

func (s *server) control(w http.ResponseWriter, r *http.Request) {
	v := control{Off: s.o.Settings == nil, Max: settings.MaxMessage}
	status := http.StatusOK
	if !v.Off {
		set, written, err := s.stored(r.Context())
		if err != nil {
			s.o.Logger.Error("the settings can't be read", "error", err.Error())
			v.Failure, status = err.Error(), http.StatusBadGateway
		}
		expires, _ := s.session(r)
		v.Token, v.State, v.Message, v.Blocked = s.formToken(expires), set.State, set.Message, set.Blocked
		if set.DailyLimit > 0 {
			v.Limit = strconv.Itoa(set.DailyLimit)
		}
		if !written.IsZero() {
			v.Written = when(written.In(s.o.Location), s.now())
		}
		// The page doesn't wait for a read of the whole log, because it is the one
		// that pauses the server.
		ctx, cancel := context.WithTimeout(r.Context(), logWait)
		if started, err := s.o.Log.Started(ctx, since(s.now(), logDays)); err == nil && started != nil {
			v.Fixed = started.Paused
			if started.DailyLimit > 0 {
				v.Started = count(int(started.DailyLimit))
			}
		}
		cancel()
		q := r.URL.Query()
		if text, ok := controlErrors[q.Get("hiba")]; ok {
			v.Flash, v.Failed = text, true
		} else if q.Has("mentve") {
			v.Flash = savedText
		}
	}
	s.show(w, status, "control", view{Title: "Vezérlés", Current: "control", Page: v})
}

// change takes a form of the control page. Each form changes one thing, and
// leaves the rest of the settings as they are stored.
func (s *server) change(w http.ResponseWriter, r *http.Request) {
	expires, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	// Browsers name the page that sends a form. Another website's form is refused.
	if origin := r.Header.Get("Origin"); origin != s.o.URL {
		http.Error(w, "this form is from another website", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "the form can't be read", http.StatusBadRequest)
		return
	}
	if !hmac.Equal([]byte(r.PostForm.Get("jel")), []byte(s.formToken(expires))) {
		http.Error(w, "this form is from another session; open the page again", http.StatusForbidden)
		return
	}
	if s.o.Settings == nil {
		http.NotFound(w, r)
		return
	}
	back := func(failure string) { http.Redirect(w, r, "/vezerles?hiba="+failure, http.StatusSeeOther) }

	set, _, err := s.stored(r.Context())
	if err != nil {
		s.o.Logger.Error("the settings can't be read", "error", err.Error())
		back("tarolo")
		return
	}
	what, failure := r.PostForm.Get("mit"), ""
	switch what {
	case "allapot":
		state, known := states[r.PostForm.Get("allapot")]
		if !known {
			http.Error(w, "unknown state", http.StatusBadRequest)
			return
		}
		set.State, set.Message, failure = state, settings.Tidy(r.PostForm.Get("uzenet")), "uzenet"
	case "keret":
		set.DailyLimit, failure = 0, "keret"
		if v := strings.TrimSpace(r.PostForm.Get("keret")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				back(failure)
				return
			}
			set.DailyLimit = n
		}
	case "tilt":
		p, err := netaddr.ParseNetwork(strings.TrimSpace(r.PostForm.Get("halozat")))
		if err != nil {
			back("halozat")
			return
		}
		set.Blocked, failure = append(set.Blocked, p.String()), "halozat"
	case "felold":
		gone := r.PostForm.Get("halozat")
		set.Blocked, failure = slices.DeleteFunc(set.Blocked, func(v string) bool { return v == gone }), "halozat"
	default:
		http.Error(w, "unknown form", http.StatusBadRequest)
		return
	}
	set, err = set.Check()
	if err != nil {
		back(failure)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	if err := s.o.Settings.Write(ctx, set.Text()); err != nil {
		s.o.Logger.Error("the settings can't be written", "error", err.Error())
		back("tarolo")
		return
	}
	// The message is the operator's own text, and the log of who was told what.
	s.o.Logger.Info("settings saved", "change", what, "state", set.State, "message", set.Message, "daily_limit", set.DailyLimit, "blocked", len(set.Blocked))
	http.Redirect(w, r, "/vezerles?mentve", http.StatusSeeOther)
}
