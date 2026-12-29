package settings

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCheck(t *testing.T) {
	good := Settings{State: Notice, Message: "A 4-es és a 6-os villamos adatai ma hiányosak.", DailyLimit: 300,
		Blocked: []string{"203.0.113.7", "2001:db8::1/64", "203.0.113.7/32"}}
	got, err := good.Check()
	if err != nil {
		t.Fatal(err)
	}
	// Networks are stored in one form, and once.
	if want := "203.0.113.7/32 2001:db8::/64"; strings.Join(got.Blocked, " ") != want {
		t.Errorf("blocked = %v, want %s", got.Blocked, want)
	}
	if got.State != Notice || got.Message != good.Message || got.DailyLimit != 300 {
		t.Errorf("checked settings = %+v", got)
	}

	for name, bad := range map[string]Settings{
		"an unknown state":         {State: "off"},
		"a notice without message": {State: Notice},
		"a line break":             {State: Notice, Message: "one\ntwo"},
		"a character unseen":       {State: Notice, Message: "one\u200btwo"},
		"a broken character":       {State: Notice, Message: "one\xfftwo"},
		"a long message":           {State: Paused, Message: strings.Repeat("é", MaxMessage+1)},
		"a limit below zero":       {DailyLimit: -1},
		"a limit too high":         {DailyLimit: maxLimit + 1},
		"a name for a network":     {Blocked: []string{"example.com"}},
		"too many networks":        {Blocked: many(MaxBlocked + 1)},
	} {
		if _, err := bad.Check(); err == nil {
			t.Errorf("%s passed the check", name)
		}
	}
	for name, fine := range map[string]Settings{
		"nothing":                  {},
		"a pause without words":    {State: Paused},
		"the longest message":      {State: Paused, Message: strings.Repeat("é", MaxMessage)},
		"a message kept for later": {Message: "Karbantartás 14 óráig."},
		"the most networks":        {Blocked: many(MaxBlocked)},
	} {
		if _, err := fine.Check(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func many(n int) []string {
	var list []string
	for i := range n {
		list = append(list, netip.AddrFrom4([4]byte{198, 51, byte(i / 256), byte(i % 256)}).String())
	}
	return list
}

func TestTidy(t *testing.T) {
	if got := Tidy("  A BKK adatai\r\n\takadoznak.\u00a0 Türelmet!  "); got != "A BKK adatai akadoznak. Türelmet!" {
		t.Errorf("Tidy = %q", got)
	}
}

func TestTextCanBeParsed(t *testing.T) {
	s := Settings{State: Paused, Message: `A BKK azt írja: "karbantartás".`, DailyLimit: 250, Blocked: []string{"203.0.113.0/24"}}
	got, err := Parse(s.Text())
	if err != nil || got.Text() != s.Text() {
		t.Errorf("Parse(%s) = %+v, %v", s.Text(), got, err)
	}
	if got, err := Parse(""); err != nil || got.Text() != "{}" {
		t.Errorf("no text gave %+v, %v", got, err)
	}
	// A newer program may store more than this one knows.
	if got, err := Parse(`{"state":"paused","later":1}`); err != nil || got.State != Paused {
		t.Errorf("a field from later gave %+v, %v", got, err)
	}
	for _, bad := range []string{"paused", `{"state":"gone"}`, `{"daily_limit":"many"}`} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%s was read as settings", bad)
		}
	}
}

func TestLimitOnlyGetsLower(t *testing.T) {
	for _, c := range []struct{ set, started, want int }{{0, 500, 500}, {200, 500, 200}, {900, 500, 500}} {
		if got := (Settings{DailyLimit: c.set}).Limit(c.started); got != c.want {
			t.Errorf("a limit of %d on a server started with %d gives %d, want %d", c.set, c.started, got, c.want)
		}
	}
}

// store is what a source reads.
type store struct {
	mu    sync.Mutex
	text  string
	err   error
	reads int
}

func (s *store) read(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return s.text, s.err
}

func (s *store) set(text string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text, s.err = text, err
}

func TestSource(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	kept := &store{}
	var failures, loads []string
	src := NewSource(kept.read, func() time.Time { return now },
		func(err error) { failures = append(failures, err.Error()) },
		func(s Settings) { loads = append(loads, s.Text()) })
	blocked := netip.MustParseAddr("203.0.113.9")

	// The first request reads, also when nothing is stored yet.
	if got := src.Get(t.Context()); got.State != Running || got.Blocks(blocked) || kept.reads != 1 || len(loads) != 1 {
		t.Fatalf("first: %+v, %d reads, loads %v", got, kept.reads, loads)
	}
	// What is stored later is seen when the settings have got old, not before.
	kept.set(`{"state":"notice","message":"Lassabb ma.","blocked":["203.0.113.0/24"]}`, nil)
	now = now.Add(every - time.Second)
	if got := src.Get(t.Context()); got.State != Running || kept.reads != 1 {
		t.Errorf("before the time: %+v, %d reads", got, kept.reads)
	}
	now = now.Add(time.Second)
	got := src.Get(t.Context())
	if got.State != Notice || got.Message != "Lassabb ma." || !got.Blocks(blocked) || got.Blocks(netip.MustParseAddr("203.0.114.9")) {
		t.Errorf("after the time: %+v", got)
	}
	if kept.reads != 2 || len(loads) != 2 {
		t.Errorf("%d reads and loads %v, want 2 and 2", kept.reads, loads)
	}
	// The same settings again are not news.
	now = now.Add(every)
	src.Get(t.Context())
	if kept.reads != 3 || len(loads) != 2 {
		t.Errorf("%d reads and %d loads, want 3 and 2", kept.reads, len(loads))
	}

	// A read that fails, and settings that can't be used, leave the last ones.
	kept.set("", errors.New("firestore: status 503"))
	now = now.Add(every)
	if got := src.Get(t.Context()); got.State != Notice || !got.Blocks(blocked) {
		t.Errorf("after a failed read: %+v", got)
	}
	kept.set(`{"state":"everything off"}`, nil)
	now = now.Add(every)
	if got := src.Get(t.Context()); got.State != Notice {
		t.Errorf("after settings that can't be used: %+v", got)
	}
	if len(failures) != 2 || !strings.Contains(failures[0], "503") || !strings.Contains(failures[1], "state") {
		t.Errorf("failures = %v", failures)
	}
	// A failure is tried again after the same time, not at once.
	src.Get(t.Context())
	if kept.reads != 5 {
		t.Errorf("%d reads, want 5", kept.reads)
	}
	// Settings that were removed are none.
	kept.set("", nil)
	now = now.Add(every)
	if got := src.Get(t.Context()); got.State != Running || got.Blocks(blocked) || len(loads) != 3 {
		t.Errorf("after the settings were removed: %+v, loads %v", got, loads)
	}
}

// While one request reads, the others go on with what there is.
func TestSourceDoesNotMakeRequestsWait(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	reading, release := make(chan struct{}), make(chan struct{})
	src := NewSource(func(context.Context) (string, error) {
		close(reading)
		<-release
		return `{"state":"paused"}`, nil
	}, func() time.Time { return now }, func(error) {}, func(Settings) {})

	done := make(chan Current)
	go func() { done <- src.Get(context.Background()) }()
	<-reading
	if got := src.Get(t.Context()); got.State != Running {
		t.Errorf("a request beside the read got %+v", got)
	}
	close(release)
	if got := <-done; got.State != Paused {
		t.Errorf("the request that read got %+v", got)
	}
}

// A caller that gives up doesn't take the settings from the others.
func TestSourceReadsForEveryone(t *testing.T) {
	src := NewSource(func(ctx context.Context) (string, error) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return `{"state":"paused"}`, nil
	}, time.Now, func(err error) { t.Errorf("failed: %v", err) }, func(Settings) {})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := src.Get(ctx); got.State != Paused {
		t.Errorf("got %+v", got)
	}
}
