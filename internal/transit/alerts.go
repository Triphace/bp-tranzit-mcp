package transit

import (
	"cmp"
	"context"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
)

// Longer texts of alerts are cut.
const (
	maxAlertTitle = 200
	maxAlertText  = 600
	maxAlertURL   = 300
)

// maxName is the length at which the name of a stop, a line or a destination is
// cut. The real ones are much shorter.
const maxName = 120

// Alert is a disruption or a diversion.
type Alert struct {
	Title    string   `json:"title"`
	Details  string   `json:"details,omitempty"`
	Lines    []string `json:"lines"`
	From     string   `json:"from,omitempty"`
	Until    string   `json:"until,omitempty" jsonschema:"when it ends; missing if not known"`
	Upcoming bool     `json:"upcoming,omitempty" jsonschema:"true if it hasn't started yet"`
	URL      string   `json:"url,omitempty"`
}

// AlertsResult lists alerts.
type AlertsResult struct {
	Alerts []Alert `json:"alerts"`
	Total  int     `json:"total" jsonschema:"number of matching alerts, also those not listed"`
	Note   string  `json:"note,omitempty"`
	Meta
}

// AlertsQuery asks for alerts.
type AlertsQuery struct {
	Line     string // only this line, if set
	Language string // "hu" or "en"
	Upcoming bool   // also those that haven't started
	Limit    int
}

// ServiceAlerts returns the current disruptions.
func (s *Service) ServiceAlerts(ctx context.Context, q AlertsQuery) (*AlertsResult, error) {
	lang, err := language(q.Language)
	if err != nil {
		return nil, err
	}
	line, err := cleanLine(q.Line)
	if err != nil {
		return nil, err
	}
	q.Line = line
	r, err := s.alerts.Get(ctx, "all", alertsTTL, s.api.Alerts)
	if err != nil {
		return nil, err
	}
	now := s.now().Unix()
	refs := r.Value.References
	var found, unnamedNow []futar.Alert
	for _, id := range r.Value.Entry.AlertIDs {
		a, ok := refs.Alerts[id]
		if !ok || (a.End != 0 && a.End <= now) || (a.Start > now && !q.Upcoming) {
			continue
		}
		if len(a.RouteIDs) == 0 && a.Start <= now {
			unnamedNow = append(unnamedNow, a)
		}
		if q.Line != "" && !slices.ContainsFunc(a.RouteIDs, func(id string) bool { return sameLine(plainName(refs.Routes[id].ShortName), q.Line) }) {
			continue
		}
		found = append(found, a)
	}
	// Those under way first, then those that name a line, the latest at the top.
	// BKK also sends many train delays that say neither the line nor the train,
	// and they would push out the rest. So the notices that change nothing for
	// most travellers come before those delays, but after the other disruptions.
	minor := func(a futar.Alert) bool {
		title := plainText(a.Header.In("hu"))
		return festiveVehicle.MatchString(title) || noStepFreeAccess.MatchString(title)
	}
	slices.SortStableFunc(found, func(a, b futar.Alert) int {
		if up := cmp.Compare(btoi(a.Start > now), btoi(b.Start > now)); up != 0 {
			return up
		}
		if un := cmp.Compare(btoi(len(a.RouteIDs) == 0), btoi(len(b.RouteIDs) == 0)); un != 0 {
			return un
		}
		if m := cmp.Compare(btoi(minor(a)), btoi(minor(b))); m != 0 {
			return m
		}
		return cmp.Compare(b.Start, a.Start)
	})

	res := &AlertsResult{Alerts: []Alert{}, Total: len(found), Meta: s.meta(r.Loaded)}
	for _, a := range head(found, clamp(q.Limit, 10, 1, 30)) {
		res.Alerts = append(res.Alerts, Alert{
			Title:    shorten(plainText(a.Header.In(lang)), maxAlertTitle),
			Details:  shorten(plainText(a.Description.In(lang)), maxAlertText),
			Lines:    lineNames(a.RouteIDs, refs.Routes),
			From:     s.formatUnix(a.Start),
			Until:    s.formatUnix(a.End),
			Upcoming: a.Start > now,
			URL:      webAddress(a.URL.In(lang)),
		})
	}
	unnamed := 0
	for _, a := range found {
		unnamed += btoi(len(a.RouteIDs) == 0)
	}
	if unnamed > 0 {
		res.Note = fmt.Sprintf("%d of all matching alerts don't say which line they are about. They come after those that do.", unnamed)
	}
	if len(found) == 0 {
		res.Note = "No alert at the moment."
		if q.Line != "" {
			res.Note = fmt.Sprintf("No alert for line %s at the moment.", q.Line)
			if n := len(unnamedNow); n > 0 && trainLine.MatchString(q.Line) {
				res.Note += " " + unnamedNote(unnamedNow)
			}
		}
	}
	return res, nil
}

// trainLine matches the names of the lines of trains, such as S70, Z30, G43 and
// IC. An alert that names no route gives no type of vehicle either.
var trainLine = regexp.MustCompile(`(?i)^(s|[szg]\d+|(ic|ir|ec|en|ex|gy|sz|rjx?)\s*\d*)$`)

// unnamedNote tells how many alerts don't say which line they are about. BKK
// passes on the delays of trains without the line, so for a train "no alert"
// alone would say more than is known.
func unnamedNote(unnamed []futar.Alert) string {
	delays := 0
	for _, a := range unnamed {
		delays += btoi(strings.Contains(strings.ToLower(plainText(a.Header.In("hu"))), "késés"))
	}
	about := ""
	if delays*2 > len(unnamed) {
		about = ", mostly about train delays,"
	}
	if len(unnamed) == 1 {
		return "But 1 alert under way doesn't say which line it is about, so tell the person that too."
	}
	return fmt.Sprintf("But %d alerts under way%s don't say which line they are about, so tell the person that too.", len(unnamed), about)
}

// language checks the language for the texts of alerts, Hungarian if empty.
func language(v string) (string, error) {
	v = cmp.Or(v, "hu")
	if v != "hu" && v != "en" {
		return "", inputErrorf(`language must be "hu" or "en"`)
	}
	return v, nil
}

var (
	breakTag = regexp.MustCompile(`(?i)<(?:br|/p|/div|/li|/h[1-6])\b[^>]*>`)
	anyTag   = regexp.MustCompile(`<[^>]*>`)
)

// plainName cleans a name in the same way as the text of an alert, and keeps it
// on one short line.
func plainName(v string) string {
	return shorten(strings.ReplaceAll(plainText(v), "\n", " "), maxName)
}

// plainText turns the HTML of an alert into lines of text, without characters
// that can't be seen.
func plainText(v string) string {
	v = breakTag.ReplaceAllString(v, "\n")
	v = html.UnescapeString(anyTag.ReplaceAllString(v, ""))
	v = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || (unicode.IsControl(r) && !unicode.IsSpace(r)) {
			return -1
		}
		return r
	}, v)
	var lines []string
	for l := range strings.Lines(v) {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// webAddress returns v if it is an ordinary web address, or else nothing.
func webAddress(v string) string {
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || len(v) > maxAlertURL {
		return ""
	}
	return u.String()
}

func shorten(v string, n int) string {
	if utf8.RuneCountInString(v) <= n {
		return v
	}
	return strings.TrimSpace(string([]rune(v)[:n])) + "…"
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
