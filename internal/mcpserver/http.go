package mcpserver

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Triphace/bp-tranzit-mcp/internal/netaddr"
)

// HTTPOptions configures the HTTP handler.
type HTTPOptions struct {
	Path string // where MCP is served
	// ChatGPTPath is a second path with the same tools, where the card names its
	// domain. It needs Options.ChatGPTCardDomain. There is none if it is empty.
	ChatGPTPath string
	// ChatGPT and Claude are the networks that these assistants call from.
	ChatGPT, Claude []netip.Prefix
	// BehindProxy says that a trusted proxy adds the caller's address at the end
	// of X-Forwarded-For, as Cloud Run does.
	BehindProxy bool
	Blocked     []netip.Prefix // networks that get no answer, besides those in the operator's settings
	// Origins are the websites whose pages may call the server from a browser,
	// such as "https://claude.ai". Requests from anywhere else than a browser
	// have no origin, and don't need to be listed.
	Origins []string
}

const maxBody = 64 << 10

// callerHeader carries the caller's name from the HTTP handler to the tools. The
// handler always overwrites it, so a caller can't choose a name.
const callerHeader = "X-Bp-Tranzit-Caller"

// Handler serves MCP over Streamable HTTP, and a health check at /health.
func (s *Server) Handler(o HTTPOptions) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, `{"status":"ok","version":"`+s.options.Version+`"}`+"\n")
	})
	mux.HandleFunc(o.Path, s.serve(s.mcp, &o))
	if o.ChatGPTPath != "" && s.chatGPT != nil {
		mux.HandleFunc(o.ChatGPTPath, s.serve(s.chatGPT, &o))
	}
	return mux
}

// serve answers the requests for one path. The limits hold for all paths together.
func (s *Server) serve(server *mcp.Server, o *HTTPOptions) http.HandlerFunc {
	stream := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{
			Stateless:           true,
			JSONResponse:        true,
			MaxRequestBodyBytes: maxBody,
			// The check compares the Host header with a local address, which
			// fails for a proxy on the same machine.
			DisableLocalhostProtection: o.BehindProxy,
		})
	return func(w http.ResponseWriter, r *http.Request) {
		sender := counted{name: "unknown", kind: address} // whose requests are counted
		if ip, ok := netaddr.Caller(r, o.BehindProxy); ok {
			if slices.ContainsFunc(o.Blocked, func(p netip.Prefix) bool { return p.Contains(ip) }) || s.current(r.Context()).Blocks(ip) {
				http.Error(w, "blocked", http.StatusForbidden)
				return
			}
			sender.name = netaddr.Name(ip)
			if sender.from = o.assistantAt(ip); sender.from != "" {
				sender.kind = cloudAddress
			} else if sender.from = assistantNamed(r.UserAgent()); sender.from == grok || sender.from == gemini {
				// All of Grok comes from one address, which others may have too. We
				// don't know the addresses of Gemini, so many people may share one.
				sender.kind = claimedAddress
			}
		}
		s.refusals.report()
		s.people.report()
		s.use.report()
		if !s.callers.allowRequest(sender) {
			s.refusals.add(refusedRequest)
			s.use.add(sender.from, usedRefusal)
			w.Header().Set("Retry-After", "60")
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		if origin := r.Header.Values("Origin"); len(origin) > 0 && !slices.Contains(o.Origins, strings.ToLower(origin[0])) {
			s.options.Logger.Warn("website refused", "origin", fmt.Sprintf("%.100q", origin[0]))
			http.Error(w, "this website may not use the server", http.StatusForbidden)
			return
		}
		// A batch is one request with many calls. Newer versions of MCP have no
		// batches, and the older ones would let a caller multiply the answers.
		body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxBody))
		if isBatch(body) {
			http.Error(w, "batches aren't supported", http.StatusBadRequest)
			return
		}
		r.Body = struct {
			io.Reader
			io.Closer
		}{body, r.Body}
		r.Header.Set(callerHeader, sender.name)
		r.Header.Set(assistantHeader, sender.from)
		stream.ServeHTTP(w, r)
	}
}

// isBatch reports whether a JSON text is a list. It reads only the spaces before
// it, which have no meaning.
func isBatch(body *bufio.Reader) bool {
	for {
		c, err := body.ReadByte()
		if err != nil {
			return false
		}
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			_ = body.UnreadByte()
			return c == '['
		}
	}
}
