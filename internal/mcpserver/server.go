package mcpserver

import (
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Triphace/bp-tranzit-mcp/internal/crash"
	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
	"github.com/Triphace/bp-tranzit-mcp/internal/quota"
	"github.com/Triphace/bp-tranzit-mcp/internal/settings"
	"github.com/Triphace/bp-tranzit-mcp/internal/transit"
)

// Options configures a server.
type Options struct {
	Version string
	Paused  bool // answer every call with a notice instead of data
	Limits  Limits
	// ChatGPTCardDomain is the domain that the card names on the path for ChatGPT,
	// such as "https://example.com". There is no such path if it is empty.
	ChatGPTCardDomain string
	Location          *time.Location // Europe/Budapest
	Now               func() time.Time
	Logger            *slog.Logger
	Used              func() int // API requests made today, for the log
	// Settings returns what the operator has changed while the server runs: a
	// notice, a pause and blocked networks. Nothing is changed if it is nil.
	Settings func(context.Context) settings.Current
	// MeasureUntil is the last day of the measurement, such as "2027-01-10". There
	// is none if it is empty. MeasureKey makes the marks in its log.
	MeasureUntil string
	MeasureKey   []byte
}

// Server is the MCP server with its limits.
type Server struct {
	options Options
	mcp     *mcp.Server
	chatGPT *mcp.Server // the same but for the card's domain and locationNote; nil without a domain
	callers *callers
	// refusals counts what the limits refuse, for the log.
	refusals *refusals
	people   *people // who called from ChatGPT today, as a number
	use      *use    // what each assistant used up today
}

// New returns a server with the tools and the card for trips.
func New(svc *transit.Service, o Options) *Server {
	s := &Server{
		options:  o,
		callers:  newCallers(o.Limits, o.Location, o.Now),
		refusals: &refusals{log: o.Logger, now: o.Now},
		people:   &people{log: o.Logger, loc: o.Location, now: o.Now},
		use:      &use{log: o.Logger, loc: o.Location, now: o.Now},
	}
	s.mcp = s.newMCP(svc, "")
	if o.ChatGPTCardDomain != "" {
		s.chatGPT = s.newMCP(svc, o.ChatGPTCardDomain)
	}
	return s
}

//go:embed icon.png
var icon []byte

// implementation tells who the server is, without its icon: from protocol version
// 2026-07-28 on, this comes along in every answer.
func implementation(version string) *mcp.Implementation {
	return &mcp.Implementation{
		Name:        "bp-tranzit",
		Title:       "BP Tranzit",
		Description: "Live public transport data for Budapest and its surroundings: stops, departures, trips and disruptions. An independent service: BKK doesn't make, run or endorse it.",
		Version:     version,
		WebsiteURL:  website,
	}
}

// introduce adds the icon to the answers that introduce the server, and to no
// other: it is many times larger than most answers. The answer holds the image
// itself, so it doesn't depend on a website. Not every assistant shows it: Claude,
// for one, is said to take the icon of the domain.
func introduce(version string) mcp.Middleware {
	who := implementation(version)
	who.Icons = []mcp.Icon{{
		Source:   "data:image/png;base64," + base64.StdEncoding.EncodeToString(icon),
		MIMEType: "image/png",
		Sizes:    []string{"192x192"},
	}}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if err != nil {
				return res, err
			}
			switch r := res.(type) {
			case *mcp.InitializeResult:
				r.ServerInfo = who
			case *mcp.DiscoverResult:
				if r.Meta == nil {
					r.Meta = mcp.Meta{}
				}
				r.Meta[mcp.MetaKeyServerInfo] = who
			}
			return res, nil
		}
	}
}

// newMCP returns the tools and the card, behind the guard.
func (s *Server) newMCP(svc *transit.Service, cardDomain string) *mcp.Server {
	log := s.options.Logger
	capabilities := &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}, Resources: &mcp.ResourceCapabilities{}}
	capabilities.AddExtension(uiExtension, nil)
	guide, aboutPositions := instructions, ""
	if cardDomain != "" { // for ChatGPT
		guide, aboutPositions = instructionsStart+locationNote+"\n"+instructionsRest, " "+locationNote
	}
	server := mcp.NewServer(
		implementation(s.options.Version),
		&mcp.ServerOptions{Instructions: guide, Capabilities: capabilities},
	)
	addTools(server, svc, aboutPositions, func(tool string, err error) error { return answerError(log, tool, err) })
	addTripCard(server, svc, cardDomain, aboutPositions, func(err error) error { return answerError(log, tripCardTool, err) })
	server.AddReceivingMiddleware(introduce(s.options.Version))
	server.AddReceivingMiddleware(s.guard)
	server.AddReceivingMiddleware(s.measure) // around the guard
	return server
}

// Close writes what is left for the log. It is called when no more requests come.
func (s *Server) Close() {
	s.refusals.flush()
	s.people.flush()
	s.use.flush()
}

// current returns the operator's settings.
func (s *Server) current(ctx context.Context) settings.Current {
	if s.options.Settings == nil {
		return settings.Current{}
	}
	return s.options.Settings(ctx)
}

// RunStdio serves standard input and output, without limits for the caller.
func (s *Server) RunStdio(ctx context.Context) error {
	return s.mcp.Run(ctx, &mcp.StdioTransport{})
}

// noticeKey carries the operator's notice from the guard to the tools.
type noticeKey struct{}

// The operator's message stands in quotes, apart from the server's own words.
const (
	pausedText   = "BP Tranzit is paused for now. Try again later."
	pausedNotice = "BP Tranzit is paused for now, try again later. Message from its operator: %q"
	failedNotice = "Message from the operator of BP Tranzit: %q"
)

// What a caller over a limit is told, by what the calls are counted for.
var (
	tooFastText = map[kind]string{
		address:   "Too many calls in a minute from your network. Wait a minute, then go on.",
		person:    "Too many calls in a minute. Wait a minute, then go on.",
		assistant: "Too many people are using BP Tranzit from this assistant right now. Wait a minute, then go on.",
	}
	overDayText = map[kind]string{
		address:   "Your network has used up its calls for today. They start again after midnight, Budapest time.",
		person:    "You have used up your calls for today. They start again after midnight, Budapest time.",
		assistant: "The people who use BP Tranzit from this assistant have together used up its calls for today. They start again after midnight, Budapest time.",
	}
)

// guard stands before the tools: it pauses them, applies the caller's limits,
// adds the operator's notice, survives their crashes and writes the log. The log
// never holds what was asked.
func (s *Server) guard(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok {
			return next(ctx, method, req)
		}
		log := s.options.Logger
		tool, client := knownTool(call.Params.Name), clientName(call.Extra)
		set := s.current(ctx)
		if s.options.Paused || set.State == settings.Paused {
			log.Info("tool call", "tool", tool, "client", client, "outcome", "paused")
			if set.State == settings.Paused && set.Message != "" {
				return refusal(fmt.Sprintf(pausedNotice, set.Message)), nil
			}
			return refusal(pausedText), nil
		}
		countedAs, from := "nobody", "" // the program was started by its only user
		for _, caller := range callersOf(call) {
			k := caller.kind
			countedAs, from = k.String(), caller.from
			switch s.callers.allowCall(caller) {
			case callAllowedFirst:
				s.people.add()
			case callTooFast:
				noteRefusal(ctx, "minute")
				s.refusals.add(refusedMinute)
				s.use.add(from, usedRefusal)
				return refusal(tooFastText[k]), nil
			case callOverDayFirst:
				switch k {
				case address:
					// The only place where an address gets into the log, so that the
					// operator can block it.
					log.Warn("caller over the daily limit", "client", client, "network", caller.name)
				case assistant:
					log.Warn("shared limit reached", "assistant", caller.name)
				}
				fallthrough
			case callOverDay:
				noteRefusal(ctx, "day")
				s.refusals.add(refusedDay)
				s.use.add(from, usedRefusal)
				return refusal(overDayText[k]), nil
			}
		}

		s.use.add(from, usedCall)
		ctx = context.WithValue(ctx, spenderKey{}, spender{s.use, from})

		var why transit.Why
		ctx = context.WithValue(ctx, whyKey{}, &why)
		start := time.Now()
		defer func() {
			outcome := "ok"
			if p := recover(); p != nil {
				// The value and Go's own stack trace can hold what was asked, so neither
				// is logged.
				log.Error("crash", "tool", tool, "type", fmt.Sprintf("%T", p), "stack", crash.Stack())
				outcome, res, err = "crash", refusal("internal error"), nil
			} else if err != nil {
				outcome = "protocol_error"
			} else if r, ok := res.(*mcp.CallToolResult); ok && r.IsError {
				outcome = "error"
			}
			line := []any{"tool", tool, "client", client, "counted_as", countedAs, "outcome", outcome,
				"ms", time.Since(start).Milliseconds(), "api_requests_today", s.options.Used()}
			if why != "" {
				line = append(line, "why", why)
			}
			log.Info("tool call", line...)
		}()
		if set.State != settings.Notice {
			return next(ctx, method, req)
		}
		res, err = next(context.WithValue(ctx, noticeKey{}, set.Message), method, req)
		// An answer with data has a field for the notice. One that failed is only text.
		if r, ok := res.(*mcp.CallToolResult); ok && r.IsError {
			r.Content = append(r.Content, &mcp.TextContent{Text: fmt.Sprintf(failedNotice, set.Message)})
		}
		return res, err
	}
}

// withNotice puts the operator's notice into an answer.
func withNotice(ctx context.Context, out any) {
	notice, _ := ctx.Value(noticeKey{}).(string)
	if o, ok := out.(interface{ SetServiceNotice(string) }); ok && notice != "" {
		o.SetServiceNotice(notice)
	}
}

func refusal(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// knownTool keeps made-up tool names out of the log.
func knownTool(name string) string {
	switch name {
	case "find_stops", "nearby_stops", "departures", "plan_trip", tripCardTool, "service_alerts":
		return name
	}
	return "unknown"
}

var product = regexp.MustCompile(`^[A-Za-z0-9._\-]{1,40}`)

// clientName returns the first word of the User-Agent, such as "Claude-User".
func clientName(extra *mcp.RequestExtra) string {
	if extra == nil || extra.Header == nil {
		return "local"
	}
	if name := product.FindString(extra.Header.Get("User-Agent")); name != "" {
		return name
	}
	return "unknown"
}

// answerError turns an error into one that says what the caller can do.
func answerError(log *slog.Logger, tool string, err error) error {
	var api *futar.Error
	switch {
	case transit.IsInputError(err):
		return err
	case errors.Is(err, quota.ErrExhausted):
		log.Warn("daily limit reached", "tool", tool)
		return errors.New("BP Tranzit has used up its BKK requests for today; it works again after midnight, Budapest time")
	case errors.Is(err, quota.ErrBusy), futar.IsKind(err, futar.KindRateLimited):
		log.Warn("too many requests", "tool", tool, "error", err)
		return errors.New("too many requests right now; try again in a minute")
	case ranOut(err):
		return errors.New("the request took too long; try again")
	case errors.As(err, &api):
		log.Error("BKK API error", "tool", tool, "error", err)
		switch api.Kind {
		case futar.KindUnauthorized:
			return errors.New("BKK refused the API key of BP Tranzit; only its operator can fix this")
		case futar.KindInvalid:
			return errors.New("BKK refused the request; check the stop, the position and the time")
		case futar.KindUnavailable:
			return errors.New("BKK's live data service isn't answering; try again in a few minutes")
		}
		return errors.New("BKK's live data service sent an answer that BP Tranzit can't read")
	}
	log.Error("internal error", "tool", tool, "error", err)
	return errors.New("internal error")
}
