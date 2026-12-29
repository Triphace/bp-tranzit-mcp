package admin

import (
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/Triphace/bp-tranzit-mcp/internal/netaddr"
)

const (
	callbackEvery = 6 * time.Second // for one network, after the first few
	callbackBurst = 10
	maxNetworks   = 10_000 // bounds the memory that they can take
)

// callbackLimits limits the callbacks of the sign-in for each network address,
// so that a stranger who sends many uses up only their own. One limit for all
// would let them keep the operator out. The zero value is ready to use.
type callbackLimits struct {
	mu    sync.Mutex
	known map[string]*rate.Limiter
	// others is shared by new networks while known is full.
	others *rate.Limiter
}

// allow counts a callback. The pages run on Cloud Run, whose proxy adds the
// caller's address at the end of X-Forwarded-For.
func (c *callbackLimits) allow(r *http.Request, now time.Time) bool {
	name := "unknown"
	if ip, ok := netaddr.Caller(r, true); ok {
		name = netaddr.Name(ip)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.known == nil {
		c.known, c.others = map[string]*rate.Limiter{}, newCallbackLimit()
	}
	limit, ok := c.known[name]
	if !ok {
		if len(c.known) >= maxNetworks {
			c.forget(now)
		}
		if limit = c.others; len(c.known) < maxNetworks {
			limit = newCallbackLimit()
			c.known[name] = limit
		}
	}
	return limit.AllowN(now, 1)
}

// forget drops the networks that have rested, which lose no count by it.
func (c *callbackLimits) forget(now time.Time) {
	for name, limit := range c.known {
		if limit.TokensAt(now) >= callbackBurst {
			delete(c.known, name)
		}
	}
}

func newCallbackLimit() *rate.Limiter {
	return rate.NewLimiter(rate.Every(callbackEvery), callbackBurst)
}
