package mcpserver

import (
	"context"
	_ "embed"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Triphace/bp-tranzit-mcp/internal/transit"
)

// The card for trips follows MCP Apps: a client that knows it shows the answer
// of plan_trip_card in this page, in a closed frame. A client can't leave the
// card of a tool out for one call, so the card has a tool of its own, and
// plan_trip stays text for those who want that.
// https://github.com/modelcontextprotocol/ext-apps
const (
	uiExtension  = "io.modelcontextprotocol/ui"
	cardMIMEType = "text/html;profile=mcp-app"
	// Clients keep a card by its address, ChatGPT for up to an hour. A card that
	// doesn't understand the answers before or after a change needs a new number.
	tripCardURI = "ui://bp-tranzit-mcp/trip-card.html"
	// Until clients load the tools again, they ask for the card at the address that
	// it had. They get the same card there.
	earlierTripCardURIs = "ui://{name}/trip-card{number}.html"
	tripCardTool        = "plan_trip_card"
	// onCardNote keeps the assistant from telling twice what the card shows. The
	// server answers each request on its own, so it can't know whether the
	// client shows cards, but for the one that is known not to: see cardNote.
	onCardNote = "If the person sees a card with these trips, don't list them again: say in a sentence which one you recommend. Without a card, show them as text."
	noCardNote = "The person sees no card, because this app can't show one: don't mention a card as if there were one. "
)

// cardNote returns what to do with the trips of a call. Gemini draws no card (seen
// on 2026-12-29), but told people to look at one and left out the details.
func cardNote(call *mcp.CallToolRequest) string {
	if call.Extra != nil && call.Extra.Header.Get(assistantHeader) == gemini {
		return noCardNote + asTextNote
	}
	return onCardNote
}

//go:embed trip_card.html
var tripCard string

// addTripCard adds the card and its tool. ChatGPT wants a plugin's card to name a
// domain of its own. Claude shows an error in place of a card that names a domain
// other than the one Claude gives it, so for all others the domain is empty.
func addTripCard(s *mcp.Server, svc *transit.Service, domain, aboutPositions string, answerError func(error) error) {
	// Some clients show the title above the card, whatever the language of the
	// conversation is, so it is a name.
	tool := readOnly(tripCardTool, "BP Tranzit",
		"Plan a trip like plan_trip, and show the options to the person on a card that counts down to each departure and can be refreshed. "+
			"Use it only when the person asks for a card or to see the options at a glance; otherwise use plan_trip."+aboutPositions)
	tool.Meta = mcp.Meta{"ui": map[string]any{"resourceUri": tripCardURI}}
	mcp.AddTool(s, tool, func(ctx context.Context, call *mcp.CallToolRequest, in planTripInput) (*mcp.CallToolResult, *transit.TripsResult, error) {
		out, err := svc.PlanTrip(ctx, transit.TripQuery(in))
		if err != nil {
			noteFailure(ctx, err)
			return nil, nil, answerError(err)
		}
		noteEmpty(ctx, out)
		noteForTrips(out, cardNote(call))
		withNotice(ctx, out)
		return nil, out, nil
	})
	// The card draws its own border. It loads nothing, so no website is allowed:
	// that is the default too, but ChatGPT wants it in writing.
	ui := map[string]any{
		"prefersBorder": false,
		"csp":           map[string]any{"connectDomains": []string{}, "resourceDomains": []string{}},
	}
	if domain != "" {
		ui["domain"] = domain
	}
	read := func(_ context.Context, r *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
			URI:      r.Params.URI,
			MIMEType: cardMIMEType,
			Text:     tripCard,
			Meta:     mcp.Meta{"ui": ui},
		}}}, nil
	}
	const name, title, description = "trip_card", "Trip card", "Shows the answer of plan_trip_card as a card."
	s.AddResource(&mcp.Resource{URI: tripCardURI, Name: name, Title: title, Description: description, MIMEType: cardMIMEType}, read)
	s.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: earlierTripCardURIs, Name: name, Title: title, Description: description, MIMEType: cardMIMEType}, read)
}
