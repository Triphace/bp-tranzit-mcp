// Package settings holds what the operator can change while the server runs: a
// notice for the people who use it, a pause, a lower daily limit and blocked
// networks. The admin pages write them, and the server reads them.
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Triphace/bp-tranzit-mcp/internal/netaddr"
)

// The states of the server.
const (
	Running = ""       // answers as usual
	Notice  = "notice" // answers carry the message
	Paused  = "paused" // the message goes out instead of answers, and nothing is asked from BKK
)

const (
	// Document is the name of the document that keeps the settings, in the
	// collection of the counts by day.
	Document = "settings"

	MaxMessage = 300 // characters
	MaxBlocked = 100 // networks
	maxLimit   = 1_000_000
)

// Settings are kept as JSON. The zero value changes nothing about the server.
type Settings struct {
	State   string `json:"state,omitempty"`
	Message string `json:"message,omitempty"`
	// DailyLimit is the number of requests to BKK in a day. It can only lower the
	// limit that the server was started with. 0 leaves that one.
	DailyLimit int `json:"daily_limit,omitempty"`
	// Blocked lists networks that get no answer, such as 203.0.113.0/24.
	Blocked []string `json:"blocked,omitempty"`
}

// Tidy makes one line of a message: it trims it, and turns each run of spaces
// and line breaks into a space.
func Tidy(message string) string {
	return strings.Join(strings.Fields(message), " ")
}

// Check returns the settings in the form that is stored, or what is wrong with
// them. The message goes to assistants as it is, so it must be short and hold
// only characters that can be seen.
func (s Settings) Check() (Settings, error) {
	switch s.State {
	case Running, Notice, Paused:
	default:
		return Settings{}, errors.New("the state must be notice, paused or empty")
	}
	if !utf8.ValidString(s.Message) || strings.ContainsFunc(s.Message, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return Settings{}, errors.New("the message holds a character that can't be shown")
	}
	if utf8.RuneCountInString(s.Message) > MaxMessage {
		return Settings{}, fmt.Errorf("the message is longer than %d characters", MaxMessage)
	}
	if s.State == Notice && s.Message == "" {
		return Settings{}, errors.New("a notice needs a message")
	}
	if s.DailyLimit < 0 || s.DailyLimit > maxLimit {
		return Settings{}, fmt.Errorf("the daily limit must be from 0 to %d", maxLimit)
	}
	var blocked []string
	for _, v := range s.Blocked {
		p, err := netaddr.ParseNetwork(v)
		if err != nil {
			return Settings{}, errors.New("a blocked network must look like 203.0.113.7, 203.0.113.0/24 or 2001:db8::/64")
		}
		if name := p.String(); !slices.Contains(blocked, name) {
			blocked = append(blocked, name)
		}
	}
	if len(blocked) > MaxBlocked {
		return Settings{}, fmt.Errorf("more than %d networks are blocked", MaxBlocked)
	}
	s.Blocked = blocked
	return s, nil
}

// Parse reads the settings as Text wrote them. An empty text holds none.
func Parse(text string) (Settings, error) {
	var s Settings
	if text == "" {
		return s, nil
	}
	if err := json.Unmarshal([]byte(text), &s); err != nil {
		return Settings{}, errors.New("the settings aren't JSON of the expected shape")
	}
	return s.Check()
}

// Text returns the settings as they are stored.
func (s Settings) Text() string {
	text, _ := json.Marshal(s) // strings and numbers always can be written
	return string(text)
}

// Limit returns the daily limit that is in force for a server that was started
// with a limit.
func (s Settings) Limit(started int) int {
	if s.DailyLimit == 0 {
		return started
	}
	return min(s.DailyLimit, started)
}

// Current is the settings that a server works by.
type Current struct {
	Settings
	blocked []netip.Prefix
}

// Blocks reports whether an address is in a blocked network.
func (c Current) Blocks(ip netip.Addr) bool {
	return slices.ContainsFunc(c.blocked, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// How old the settings may get before they are read again, and how long a read
// may take. A read that failed is tried again after the same time.
const (
	every       = 30 * time.Second
	readTimeout = 2 * time.Second
)

// Source hands the settings to a server. It reads them when a request comes and
// they have got old, because a timer may not run while the platform gives the
// program no processor. It is safe for concurrent use.
type Source struct {
	read   func(context.Context) (string, error)
	now    func() time.Time
	failed func(error)
	loaded func(Settings)

	mu      sync.Mutex
	cur     Current
	text    string    // of cur, as stored
	known   bool      // the settings were read at least once
	again   time.Time // when they are read next
	reading bool
}

// NewSource returns a source that reads the stored text with read. It tells
// failed when the settings can't be read or used: the server then goes on with
// the last ones, or with none if there were none yet. It tells loaded the
// settings when they are first read, and each time they have changed.
func NewSource(read func(context.Context) (string, error), now func() time.Time, failed func(error), loaded func(Settings)) *Source {
	return &Source{read: read, now: now, failed: failed, loaded: loaded}
}

// Get returns the settings. While one request reads them, the others get the
// last ones without waiting.
func (s *Source) Get(ctx context.Context) Current {
	s.mu.Lock()
	if s.reading || s.now().Before(s.again) {
		cur := s.cur
		s.mu.Unlock()
		return cur
	}
	s.reading = true
	s.mu.Unlock()

	// A caller that gives up must not end the read for the others.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readTimeout)
	defer cancel()
	text, err := s.read(ctx)
	var next Settings
	if err == nil {
		next, err = Parse(text)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.reading, s.again = false, s.now().Add(every)
	switch {
	case err != nil:
		s.failed(err)
	case !s.known || text != s.text:
		var blocked []netip.Prefix
		for _, v := range next.Blocked {
			p, _ := netaddr.ParseNetwork(v) // Check has read it
			blocked = append(blocked, p)
		}
		s.cur, s.text, s.known = Current{Settings: next, blocked: blocked}, text, true
		s.loaded(next)
	}
	return s.cur
}
