package mcpserver

import (
	"context"
	"errors"

	"github.com/Triphace/bp-tranzit-mcp/internal/transit"
)

// tooSlow stands in the log for a call that ran out of time.
const tooSlow transit.Why = "too_slow"

// whyKey carries a place for the reason from the guard to the tools.
type whyKey struct{}

// noteWhy tells the guard why a call got no result, for its line in the log.
func noteWhy(ctx context.Context, why transit.Why) {
	if p, ok := ctx.Value(whyKey{}).(*transit.Why); ok {
		*p = why
	}
}

// noteEmpty does that for an answer that may have found nothing.
func noteEmpty(ctx context.Context, out any) {
	if o, ok := out.(interface{ WhyEmpty() transit.Why }); ok {
		noteWhy(ctx, o.WhyEmpty())
	}
}

// noteFailure does that for a call that failed. What has a line of its own in
// the log, such as an error of BKK's API, isn't told here.
func noteFailure(ctx context.Context, err error) {
	switch {
	case transit.IsInputError(err):
		noteWhy(ctx, transit.WhyNot(err))
	case ranOut(err):
		noteWhy(ctx, tooSlow)
	}
}

func ranOut(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
