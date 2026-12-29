package mcpserver

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This file is a measurement for a limited time. It finds out which programs
// call, which of the fields they send could tell their users apart, and how many
// requests to BKK each call causes.

// measured collects what happens during one MCP request.
type measured struct {
	api     atomic.Int64 // requests sent to BKK
	refused string       // the limit that refused a tool call, if one did
}

type measuredKey struct{}

// CountAPIRequest adds a request to BKK to the MCP request that caused it. When
// several wait for the same answer from BKK, it counts for the first.
func CountAPIRequest(ctx context.Context) {
	if m, ok := ctx.Value(measuredKey{}).(*measured); ok {
		m.api.Add(1)
	}
}

func noteRefusal(ctx context.Context, limit string) {
	if m, ok := ctx.Value(measuredKey{}).(*measured); ok {
		m.refused = limit
	}
}

// measure writes a line for every MCP request until the day MeasureUntil is over.
func (s *Server) measure(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		day := s.options.Now().In(s.options.Location).Format(time.DateOnly)
		if day > s.options.MeasureUntil {
			return next(ctx, method, req)
		}
		m := &measured{}
		start := time.Now()
		res, err := next(context.WithValue(ctx, measuredKey{}, m), method, req)

		tool := ""
		if call, ok := req.(*mcp.CallToolRequest); ok {
			tool = knownTool(call.Params.Name)
		}
		network, headers, meta := "", map[string]string{}, map[string]string{}
		agent := ""
		if extra := req.GetExtra(); extra != nil {
			agent = agentName.FindString(extra.Header.Get("User-Agent"))
			network = s.mark(day, extra.Header.Get(callerHeader))
			for name, values := range extra.Header {
				if name != callerHeader && name != assistantHeader {
					s.putMark(headers, day, name, values)
				}
			}
		}
		for name, value := range req.GetParams().GetMeta() {
			s.putMark(meta, day, name, value)
		}
		s.options.Logger.Info("measured", "method", knownMethod(method), "tool", tool, "agent", agent, "client_info", clientInfo(req),
			"network", network, "headers", headers, "meta", meta, "refused", m.refused,
			"api_requests", m.api.Load(), "ms", time.Since(start).Milliseconds())
		return res, err
	}
}

// mark returns a short sign in place of a value. It is the same for the same
// value on one day only, so that nobody can be followed from day to day, and
// can't be turned back without the key.
func (s *Server) mark(day, value string) string {
	h := hmac.New(sha256.New, s.options.MeasureKey)
	h.Write([]byte(day + "\n" + value))
	return hex.EncodeToString(h.Sum(nil)[:4])
}

var fieldName = regexp.MustCompile(`^[A-Za-z0-9._/\-]{1,64}$`)

const maxFields = 60 // of one kind in a line

func (s *Server) putMark(marks map[string]string, day, name string, value any) {
	if len(marks) >= maxFields {
		return
	}
	if !fieldName.MatchString(name) {
		name = "(odd name)"
	}
	raw, _ := json.Marshal(value)
	marks[name] = s.mark(day, string(raw))
}

// agentName matches the start of a User-Agent, such as "openai-mcp/1.0.0 (Codex)".
// A remark that could hold an address of a person or a website is left out.
var agentName = regexp.MustCompile(`^[A-Za-z0-9._\-]{1,40}(/[A-Za-z0-9._\-]{1,20})?( \([A-Za-z0-9 ._;\-]{1,60}\))?`)

var infoVersion = regexp.MustCompile(`^[A-Za-z0-9._\-]{1,20}`)

// clientInfo returns the name and version that the client gives itself in MCP.
func clientInfo(req mcp.Request) string {
	var info *mcp.Implementation
	switch r := req.(type) {
	case *mcp.ServerRequest[*mcp.InitializeParams]:
		info = r.Params.ClientInfo
	case interface{ ClientInfo() *mcp.Implementation }:
		info = r.ClientInfo()
	}
	if info == nil {
		return ""
	}
	return product.FindString(info.Name) + "/" + infoVersion.FindString(info.Version)
}

var methodName = regexp.MustCompile(`^[a-z]{1,20}(/[a-zA-Z_]{1,30}){0,2}$`)

// knownMethod keeps odd method names out of the log.
func knownMethod(method string) string {
	if methodName.MatchString(method) {
		return method
	}
	return "unknown"
}
