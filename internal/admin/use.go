package admin

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/settings"
)

// assistants are those whose use the server counts, by their names in its log.
// Whoever else calls is the last one.
var assistants = []struct{ name, label string }{
	{"ChatGPT", "ChatGPT és dot"}, {"Claude", "Claude"}, {"Gemini", "Gemini"}, {"Muse", "Muse"}, {"Grok", "Grok"}, {others, "Egyéb"},
}

const others = "other"

// assistantOf tells whose calls a call was counted with. The server logs what
// kind of caller it was, and the client's name tells the rest.
func assistantOf(c Line) string {
	switch c.CountedAs {
	case "person":
		return "ChatGPT"
	case "assistant", "": // older versions didn't log the kind
	default:
		return others
	}
	switch c.Client {
	case "openai-mcp":
		return "ChatGPT"
	case "Google":
		return "Gemini"
	case "Python-urllib":
		return "Muse"
	case "grok-connectors-manager":
		return "Grok"
	}
	if c.Client == "Claude-User" || c.CountedAs == "assistant" {
		return "Claude"
	}
	return others
}

// usedByDay returns the requests to BKK by day. Both numbers that the log has can
// be too low: the count that the last call of a day logged, if the line of that
// call wasn't read, and the sum of what the assistants used up, which comes later.
func usedByDay(snap *Snapshot, loc *time.Location) map[string]int {
	used, sums := map[string]int{}, map[string]int{}
	for _, c := range snap.Calls {
		d := c.Time.In(loc).Format(dayKey)
		used[d] = max(used[d], int(c.Used))
	}
	for _, l := range snap.Use {
		for _, n := range l.BKKRequests {
			sums[l.Day] += int(n)
		}
	}
	for d, n := range sums {
		used[d] = max(used[d], n)
	}
	return used
}

// dayUse is what was used up on a day, by assistant.
type dayUse struct {
	calls, requests, refusals map[string]int
	told                      bool // the server logged requests and refusals
}

// useByDay adds up the use of each day. The calls come from the line of each
// call too, which is there at once, and for days before the server counted them.
func useByDay(snap *Snapshot, loc *time.Location) map[string]*dayUse {
	days := map[string]*dayUse{}
	of := func(day string) *dayUse {
		if days[day] == nil {
			days[day] = &dayUse{calls: map[string]int{}, requests: map[string]int{}, refusals: map[string]int{}}
		}
		return days[day]
	}
	add := func(to map[string]int, counts map[string]float64) {
		for name, n := range counts {
			if !slices.ContainsFunc(assistants, func(a struct{ name, label string }) bool { return a.name == name }) {
				name = others
			}
			to[name] += int(n)
		}
	}
	for _, l := range snap.Use {
		d := of(l.Day)
		d.told = true
		add(d.calls, l.Calls)
		add(d.requests, l.BKKRequests)
		add(d.refusals, l.Refusals)
	}
	lines := map[string]map[string]int{}
	for _, c := range snap.Calls {
		if c.Outcome == "paused" {
			continue // it used nothing up
		}
		day := c.Time.In(loc).Format(dayKey)
		if lines[day] == nil {
			lines[day] = map[string]int{}
		}
		lines[day][assistantOf(c)]++
	}
	for day, counts := range lines {
		for name, n := range counts {
			d := of(day)
			d.calls[name] = max(d.calls[name], n)
		}
	}
	return days
}

func sum(counts map[string]int) (n int) {
	for _, c := range counts {
		n += c
	}
	return n
}

// amount is a number with the part of its limit that it is.
type amount struct {
	N       string
	Limit   string // empty if there is none, or the log doesn't tell it
	Percent string // of the limit; empty without one
	Width   int    // of the meter, at most 100
	Low     bool   // little is left
}

const lowPercent = 80

func amountOf(n, limit int) amount {
	a := amount{N: count(n)}
	if limit > 0 {
		percent := n * 100 / limit
		a.Limit, a.Percent, a.Width, a.Low = count(limit), strconv.Itoa(percent)+"%", min(percent, 100), percent >= lowPercent
	}
	return a
}

type useRow struct {
	Label    string
	Calls    amount
	Note     string // whose limit it is, if it isn't shared
	Requests string
	Refusals string
}

type dayRow struct {
	Label    string
	Query    string
	Current  bool
	Calls    []amount // in the order of assistants
	Requests amount
	Refusals string
}

type limitsPage struct {
	Headline  string
	Day       string
	Today     bool
	NoLimits  bool // the log doesn't tell the limits of the assistants
	Untold    bool // the server hasn't logged requests and refusals for the day
	Rows      []useRow
	Calls     string
	Requests  amount
	Refusals  string
	Names     []string
	Days      []dayRow
	Threshold int
}

// makeLimits tells how much of its limits each assistant used up on a day, and
// the same for all days that the log has. Without a day that it can show, it
// shows today.
func makeLimits(snap *Snapshot, now time.Time, set settings.Settings, chosen string) limitsPage {
	total, perDay := 0, map[string]float64{}
	if s := snap.Started; s != nil {
		perDay = s.CallsPerDay
		if s.DailyLimit > 0 {
			total = set.Limit(int(s.DailyLimit))
		}
	}
	days, used := useByDay(snap, now.Location()), usedByDay(snap, now.Location())
	dash := func(told bool, n int) string {
		if !told {
			return "–"
		}
		return count(n)
	}

	shown := now
	from := since(now, logDays)
	if d, err := time.ParseInLocation(dayKey, chosen, now.Location()); err == nil && !d.Before(from) && d.Before(now) {
		shown = d
	}
	key := shown.Format(dayKey)
	v := limitsPage{Day: day(shown, now), Today: key == now.Format(dayKey), NoLimits: len(perDay) == 0, Threshold: lowPercent}
	d := days[key]
	if d == nil {
		d = &dayUse{}
	}
	v.Untold = !d.told
	var low, out []string
	judge := func(label string, a amount) {
		switch {
		case a.Width == 100:
			out = append(out, label)
		case a.Low:
			low = append(low, label+" "+a.Percent)
		}
	}
	for _, a := range assistants {
		v.Names = append(v.Names, a.label)
		row := useRow{
			Label: a.label, Calls: amountOf(d.calls[a.name], int(perDay[a.name])),
			Requests: dash(d.told, d.requests[a.name]), Refusals: dash(d.told, d.refusals[a.name]),
		}
		if each := count(int(perDay["each"])); perDay["each"] > 0 {
			switch a.name {
			case "ChatGPT":
				row.Note = "fejenként " + each
			case others:
				row.Note = "hálózatonként " + each
			}
		}
		judge(a.label, row.Calls)
		v.Rows = append(v.Rows, row)
	}
	v.Calls, v.Requests, v.Refusals = count(sum(d.calls)), amountOf(used[key], total), dash(d.told, sum(d.refusals))
	judge("összes BKK-kérés", v.Requests)
	switch {
	case len(out) > 0:
		v.Headline = "Elfogyott: " + strings.Join(out, ", ")
	case len(low) > 0 && v.Today:
		v.Headline = "Fogytán: " + strings.Join(low, ", ")
	case len(low) > 0:
		v.Headline = "Majdnem elfogyott: " + strings.Join(low, ", ")
	case v.NoLimits:
		v.Headline = "Napi keretek"
	case v.Today:
		v.Headline = "Ma egyik keret sincs fogytán"
	default:
		v.Headline = "Egyik keret sem volt fogytán"
	}

	// Down to the oldest day with a call.
	oldest := now
	for t := now; !t.Before(from); t = t.AddDate(0, 0, -1) {
		if days[t.Format(dayKey)] != nil {
			oldest = t
		}
	}
	for t := now; !t.Before(oldest); t = t.AddDate(0, 0, -1) {
		k := t.Format(dayKey)
		d := days[k]
		if d == nil {
			d = &dayUse{}
		}
		row := dayRow{Label: day(t, now), Query: "?nap=" + k, Current: k == key, Requests: amountOf(used[k], total), Refusals: dash(d.told, sum(d.refusals))}
		for _, a := range assistants {
			row.Calls = append(row.Calls, amountOf(d.calls[a.name], int(perDay[a.name])))
		}
		v.Days = append(v.Days, row)
	}
	return v
}
