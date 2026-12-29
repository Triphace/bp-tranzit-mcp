package mcpserver

import (
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Limits bounds what one caller can do.
type Limits struct {
	RequestsPerMinute int // HTTP requests of any kind, from a network address
	CallsPerMinute    int // tool calls
	CallsPerDay       int // tool calls, with days starting at midnight in Budapest
	// The people whom an assistant doesn't tell apart have these together. Grok,
	// Muse and Gemini, which only a name tells, have their own.
	SharedPerMinute, SharedPerDay int
	GrokPerMinute, GrokPerDay     int
	MusePerMinute, MusePerDay     int
	GeminiPerMinute, GeminiPerDay int
}

// kind tells what is behind a caller's name, and so which limits hold for it.
type kind int

const (
	address kind = iota
	// cloudAddress is an address of an assistant's cloud. Many people send
	// requests from it, but their tool calls count for them or their assistant.
	cloudAddress
	// claimedAddress is the same for an assistant that only a name tells. Any
	// program can send that name.
	claimedAddress
	person    // someone whom an assistant tells apart from others
	assistant // everyone who uses an assistant that doesn't tell them apart
)

// String names the kind in the log.
func (k kind) String() string {
	return [...]string{"address", "cloud address", "claimed address", "person", "assistant"}[k]
}

// cloudRequests is how many times the requests of an ordinary address one address
// of an assistant's cloud may send.
const cloudRequests = 10

const (
	// maxCallers bounds the memory that callers can take, to about 30 MB for each
	// of two groups: those whom the network of an assistant proves, and all others.
	// So nobody outside can take the places of the people who use ChatGPT.
	maxCallers = 100_000
	// maxPerSite is how many callers of one /48 network have a place of their own.
	// More of them share one, because whoever rents a server often gets a whole
	// /48, which has 65,536 of the networks that count as one caller.
	maxPerSite = 32
)

// counted is someone whom requests or tool calls count for.
type counted struct {
	name string
	kind kind
	from string // the assistant, if one is known or claimed
}

// key is the name that a caller is known by.
func (w counted) key() string {
	if w.kind == claimedAddress {
		return w.from + " at " + w.name
	}
	return w.name
}

// proven tells whether the network of an assistant stands behind the caller.
func (w counted) proven() bool { return w.kind == cloudAddress || w.kind == person }

// site returns the /48 network that a caller's IPv6 network is in, or nothing.
func (w counted) site() string {
	if w.kind != address && w.kind != claimedAddress {
		return ""
	}
	p, err := netip.ParsePrefix(w.name)
	if err != nil {
		return ""
	}
	return netip.PrefixFrom(p.Addr(), 48).Masked().String()
}

// callers counts what each caller does. Names stay in memory only, and only while
// a limit needs them: at most until the end of the day.
type callers struct {
	limits Limits
	loc    *time.Location
	now    func() time.Time

	mu     sync.Mutex
	known  map[string]*caller
	proven int            // how many of them the network of an assistant proves
	sites  map[string]int // how many of them each /48 network has
	// others is shared by all new callers while there is no place, but those of
	// each assistant have their own. Forgetting old callers instead would let
	// someone with many addresses reset the counts.
	others map[string]*caller
	swept  time.Time
}

type caller struct {
	proven   bool
	site     string
	requests *rate.Limiter
	calls    *rate.Limiter
	perDay   int
	day      string
	today    int
	reported bool // that today's limit was reached
}

func newCallers(limits Limits, loc *time.Location, now func() time.Time) *callers {
	return &callers{limits: limits, loc: loc, now: now, known: map[string]*caller{}, sites: map[string]int{}, others: map[string]*caller{}}
}

func (c *callers) newCaller(name string, k kind) *caller {
	perMinute := func(n int) *rate.Limiter { return rate.NewLimiter(rate.Limit(float64(n)/60), n) }
	requests, calls, perDay := c.limits.RequestsPerMinute, c.limits.CallsPerMinute, c.limits.CallsPerDay
	switch k {
	case cloudAddress, claimedAddress:
		requests *= cloudRequests
	case assistant:
		requests *= cloudRequests // for those of its callers who share a place
		switch name {
		case grok:
			calls, perDay = c.limits.GrokPerMinute, c.limits.GrokPerDay
		case muse:
			calls, perDay = c.limits.MusePerMinute, c.limits.MusePerDay
		case gemini:
			calls, perDay = c.limits.GeminiPerMinute, c.limits.GeminiPerDay
		default:
			calls, perDay = c.limits.SharedPerMinute, c.limits.SharedPerDay
		}
	}
	return &caller{requests: perMinute(requests), calls: perMinute(calls), perDay: perDay}
}

// allowRequest counts an HTTP request from an address.
func (c *callers) allowRequest(w counted) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	return c.find(w, now).requests.AllowN(now, 1)
}

// verdict is the answer to a tool call.
type verdict int

const (
	callAllowed      verdict = iota
	callAllowedFirst         // the first call of a person on this day
	callTooFast
	callOverDay
	callOverDayFirst // the first refusal of the day, which is worth a line in the log
)

// allowCall counts a tool call. Refused calls don't count.
func (c *callers) allowCall(w counted) verdict {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	who := c.find(w, now)
	if day := now.In(c.loc).Format(time.DateOnly); day != who.day {
		who.day, who.today, who.reported = day, 0, false
	}
	if who.today >= who.perDay {
		if who.reported {
			return callOverDay
		}
		who.reported = true
		return callOverDayFirst
	}
	if !who.calls.AllowN(now, 1) {
		return callTooFast
	}
	who.today++
	if w.kind == person && who.today == 1 {
		return callAllowedFirst
	}
	return callAllowed
}

// newShared returns a caller that stands for many: all of an assistant, or all of
// no assistant, with the limits of one address.
func (c *callers) newShared(from string) *caller {
	if from == "" {
		return c.newCaller("", address)
	}
	return c.newCaller(from, assistant)
}

func (c *callers) find(w counted, now time.Time) *caller {
	c.sweep(now)
	key := w.key()
	if who, ok := c.known[key]; ok {
		return who
	}
	site := w.site()
	shared := site != "" && c.sites[site] >= maxPerSite
	if shared {
		// The rest of this network shares a place, or one for each assistant.
		key, site = w.from+" in "+site, ""
		if who, ok := c.known[key]; ok {
			return who
		}
	}
	taken := len(c.known) - c.proven
	if w.proven() {
		taken = c.proven
	}
	// There are only a few assistants, so they always get a place.
	if taken >= maxCallers && w.kind != assistant {
		if c.others[w.from] == nil {
			c.others[w.from] = c.newShared(w.from)
		}
		return c.others[w.from]
	}
	who := c.newCaller(w.name, w.kind)
	if shared {
		who = c.newShared(w.from)
	}
	who.proven, who.site = w.proven(), site
	c.known[key] = who
	if who.proven {
		c.proven++
	}
	if site != "" {
		c.sites[site]++
	}
	return who
}

// sweep forgets the callers that lose no count by it. It runs at most once a
// minute, because it looks at all callers.
func (c *callers) sweep(now time.Time) {
	if now.Sub(c.swept) < time.Minute {
		return
	}
	c.swept = now
	today := now.In(c.loc).Format(time.DateOnly)
	for name, who := range c.known {
		rested := who.requests.TokensAt(now) >= float64(who.requests.Burst()) &&
			who.calls.TokensAt(now) >= float64(who.calls.Burst())
		if rested && (who.day != today || who.today == 0) {
			delete(c.known, name)
			if who.proven {
				c.proven--
			}
			if who.site != "" {
				if c.sites[who.site]--; c.sites[who.site] == 0 {
					delete(c.sites, who.site)
				}
			}
		}
	}
}
