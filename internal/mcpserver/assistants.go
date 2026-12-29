package mcpserver

import (
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Hosted assistants call from their own cloud, where an address says nothing
// about the person: one person's calls come from many addresses, and one address
// serves many people. Their tool calls are counted another way.
const (
	chatGPT = "ChatGPT"
	claude  = "Claude"
	grok    = "Grok"
	muse    = "Muse"
	gemini  = "Gemini"
)

// assistantHeader carries the name of the assistant from the HTTP handler to the
// tools, like callerHeader.
const assistantHeader = "X-Bp-Tranzit-Assistant"

// assistantAt returns the assistant that calls from an address, if one does. Only
// the network proves it, because anyone can send the User-Agent of an assistant.
func (o *HTTPOptions) assistantAt(ip netip.Addr) string {
	in := func(p netip.Prefix) bool { return p.Contains(ip) }
	switch {
	case slices.ContainsFunc(o.ChatGPT, in):
		return chatGPT
	case slices.ContainsFunc(o.Claude, in):
		return claude
	}
	return ""
}

// assistantNamed returns the assistant that a program says it is, for those whose
// networks aren't known. Any program can say the same, but all of a name share its
// limits, so that a false name takes calls only from that assistant. Muse calls
// with the name of Python's own HTTP client.
func assistantNamed(userAgent string) string {
	switch product.FindString(userAgent) {
	case "grok-connectors-manager":
		return grok
	case "Python-urllib":
		return muse
	case "Google":
		return gemini
	}
	return ""
}

// subjectField is an anonymous id of the person that ChatGPT sends with a tool
// call, for limits: https://developers.openai.com/apps-sdk/reference
const subjectField = "openai/subject"

// callersOf returns all that a tool call counts for, or nothing if it has no limit.
func callersOf(call *mcp.CallToolRequest) []counted {
	if call.Extra == nil || call.Extra.Header.Get(callerHeader) == "" {
		return nil
	}
	from := call.Extra.Header.Get(assistantHeader)
	at := counted{call.Extra.Header.Get(callerHeader), address, from}
	switch from {
	case "":
		return []counted{at}
	case muse:
		// Nearly every call of Muse comes from another address, so the limits of
		// the address don't touch it. They hold back other programs of that name.
		return []counted{at, {muse, assistant, muse}}
	}
	// An id from anywhere else could be made up, and a new one for each call would
	// get around the limits.
	if subject, _ := call.Params.Meta[subjectField].(string); from == chatGPT && subject != "" {
		sum := sha256.Sum256([]byte(subject))
		return []counted{{from + " " + hex.EncodeToString(sum[:16]), person, from}}
	}
	return []counted{{from, assistant, from}}
}
