package admin

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/settings"
)

// The pages are in Hungarian, the language of the person who runs the server.

var months = [...]string{"jan.", "febr.", "márc.", "ápr.", "máj.", "jún.", "júl.", "aug.", "szept.", "okt.", "nov.", "dec."}

const dayKey = time.DateOnly

// count writes a number the Hungarian way: from five digits on, groups of three
// with a space that doesn't break.
func count(n int) string {
	s := strconv.Itoa(n)
	if len(s) < 5 {
		return s
	}
	var b strings.Builder
	for i, digit := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteString("\u00a0")
		}
		b.WriteRune(digit)
	}
	return b.String()
}

// day writes a day such as "dec. 23.", or "ma" for today.
func day(t, now time.Time) string {
	if t.Format(dayKey) == now.Format(dayKey) {
		return "ma"
	}
	return fmt.Sprintf("%s %d.", months[t.Month()-1], t.Day())
}

func when(t, now time.Time) string {
	return day(t, now) + ", " + t.Format("15:04")
}

var tools = map[string]string{
	"departures": "Indulások", "plan_trip": "Útvonal", "plan_trip_card": "Útvonal kártyán", "find_stops": "Megállókereső",
	"service_alerts": "Zavarok", "nearby_stops": "Közeli megállók",
}

func toolName(tool string) string {
	if name, ok := tools[tool]; ok {
		return name
	}
	return "Ismeretlen eszköz"
}

// clientName names the client that calls, by the first word of its User-Agent.
// Only the names that were seen in the log and matched to a product are
// replaced.
func clientName(client string) string {
	switch client {
	case "Claude-User":
		return "Claude"
	case "openai-mcp":
		return "ChatGPT és dot"
	case "acceptance-test":
		return "Saját próba"
	case "", "unknown", "local":
		return "Ismeretlen"
	}
	return client
}

type bar struct {
	X, Y, Height string // in the chart, which is 700 wide and 200 high
	Class        string
	Day, N       string
	Text         string // for a pointer and a screen reader
}

type overview struct {
	Paused   bool
	Notice   bool   // answers carry the operator's message
	Message  string // what the page tells about that message; empty if none goes out
	Version  string
	Headline string
	Used     string
	Limit    string // empty if the log doesn't tell it
	Percent  int    // of the limit that is used, at most 100
	Low      bool   // little is left of the limit
	Outlook  string
	Calls    string
	Success  string
	Failed   string
	Median   string
	Alerts   []string
	Bars     []bar
	LimitY   string // where the chart draws the limit; empty if unknown
}

const chartDays = 14

// makeOverview tells about the day. set is what the operator has set; the
// server takes it over within half a minute.
func makeOverview(snap *Snapshot, now time.Time, set settings.Settings) overview {
	loc := now.Location()
	today := now.Format(dayKey)
	used := map[string]int{} // requests to BKK by day: the highest count that a call of the day logged
	var ok, all, empty int
	var ms []float64
	for _, c := range snap.Calls {
		d := c.Time.In(loc).Format(dayKey)
		used[d] = max(used[d], int(c.Used))
		if d != today {
			continue
		}
		all++
		if c.Outcome == "ok" {
			ok++
			ms = append(ms, c.Ms)
			if c.Why != "" {
				empty++
			}
		}
	}

	v := overview{Used: count(used[today]), Calls: count(all), Success: "–", Median: "–"}
	limit := 0
	if s := snap.Started; s != nil {
		v.Paused, v.Version, limit = s.Paused, s.Version, int(s.DailyLimit)
	}
	if limit > 0 {
		limit = set.Limit(limit)
	}
	switch {
	case set.State == settings.Paused:
		v.Paused = true
		if set.Message != "" {
			v.Message = "A válaszok helyett ez az üzenet megy: „" + set.Message + "”"
		}
	case set.State == settings.Notice && !v.Paused:
		v.Notice, v.Message = true, "Minden válasz mellé ez az üzenet megy: „"+set.Message+"”"
	}
	if all > 0 {
		v.Success = strconv.Itoa(ok*100/all) + "%"
		v.Failed = "hibás nem volt"
		if all > ok {
			v.Failed = count(all-ok) + " hibás volt"
		}
		if empty > 0 {
			v.Failed += ", " + count(empty) + " találat nélkül"
		}
	}
	if len(ms) > 0 {
		slices.Sort(ms)
		v.Median = strings.Replace(strconv.FormatFloat(ms[len(ms)/2]/1000, 'f', 1, 64), ".", ",", 1) + " mp"
	}

	percent := 0
	if limit > 0 {
		v.Limit = count(limit)
		percent = used[today] * 100 / limit
		v.Percent, v.Low = min(percent, 100), percent >= 80
	}
	switch {
	case v.Paused:
		v.Headline = "A szerver szünetel, a BKK-hoz nem megy kérés"
	case limit == 0:
		v.Headline = "Ma eddig " + v.Used + " kérés ment a BKK-hoz"
	case percent >= 100:
		v.Headline = "A mai keret elfogyott"
	case percent >= 80:
		v.Headline = fmt.Sprintf("Fogytán a mai keret, %d%% már elment", percent)
	default:
		v.Headline = fmt.Sprintf("Rendben megy, a mai keret %d%%\u2011a fogyott el", percent)
	}
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	v.Outlook = "Éjfélkor indul újra."
	if passed := now.Sub(midnight); passed >= time.Hour && used[today] > 0 && percent < 100 {
		v.Outlook += fmt.Sprintf(" Ezzel a tempóval kb. %s lesz a nap végére.", count(int(float64(used[today])*float64(24*time.Hour)/float64(passed))))
	}

	for _, e := range snap.Events {
		if e.Msg == "caller over the daily limit" && e.Time.In(loc).Format(dayKey) == today {
			v.Alerts = append(v.Alerts, fmt.Sprintf("egy hálózat %s\u2011kor elérte a napi hívásszámát (%s, kliens: %s).",
				e.Time.In(loc).Format("15:04"), e.Network, clientName(e.Client)))
		}
		if e.Msg == "shared limit reached" && e.Time.In(loc).Format(dayKey) == today {
			v.Alerts = append(v.Alerts, fmt.Sprintf("a(z) %s felhasználóinak közös napi hívásszáma %s\u2011kor elfogyott.",
				e.Assistant, e.Time.In(loc).Format("15:04")))
		}
	}

	top := limit
	for i := range chartDays {
		top = max(top, used[midnight.AddDate(0, 0, -i).Format(dayKey)])
	}
	top = max(top, 1)
	const width, height, room = 700.0, 200.0, 180.0 // room is the height of the highest bar
	pixel := func(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) }
	if limit > 0 {
		v.LimitY = pixel(height - float64(limit)/float64(top)*room)
	}
	for i := range chartDays {
		d := midnight.AddDate(0, 0, i-chartDays+1)
		n := used[d.Format(dayKey)]
		h := float64(n) / float64(top) * room
		b := bar{
			X: pixel(float64(i)*width/chartDays + 4), Y: pixel(height - h), Height: pixel(h),
			Class: "bar", Day: day(d, now), N: count(n), Text: day(d, now) + ": " + count(n) + " kérés",
		}
		switch {
		case limit > 0 && n >= limit:
			b.Class, b.Text = "bar full", b.Text+", a keret elfogyott"
		case i == chartDays-1:
			b.Class, b.Text = "bar today", "ma eddig "+count(n)+" kérés"
		}
		v.Bars = append(v.Bars, b)
	}
	return v
}

type share struct {
	Label   string
	N       string
	Width   string // of a bar, out of 100
	Percent string
}

type choice struct {
	Label   string
	Query   string
	Current bool
}

type traffic struct {
	Title   string
	Periods []choice
	Tools   []share
	Clients []share
	Fails   []share
	Empty   []share // answers without a stop, a departure or a trip
	People  []share // in ChatGPT, by day
}

// since returns the start of the day that began days-1 days before today.
func since(now time.Time, days int) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day()-days+1, 0, 0, 0, 0, now.Location())
}

// whys tells why a call got no result, for the words that the server logs.
var whys = []struct{ why, label string }{
	{"no_stop", "nincs ilyen megálló"},
	{"no_stop_near", "nincs megálló a közelben"},
	{"no_departure", "semmi sem indul a kért időben"},
	{"all_cancelled", "minden indulás kimarad"},
	{"no_trip", "nincs útvonal"},
	{"too_close", "az indulás és a cél ugyanott vagy túl közel van"},
	{"outside_area", "a tervező területén kívüli hely"},
	{"time_passed", "elmúlt időpont"},
	{"bad_input", "hibás adat a hívásban"},
	{"too_slow", "túl sokáig tartott a válasz"},
}

// whyShares counts reasons, in the order of whys. It returns their sum too.
func whyShares(counts map[string]int) (list []share, sum int) {
	for _, w := range whys {
		if n := counts[w.why]; n > 0 {
			list = append(list, share{Label: w.label, N: count(n)})
			sum += n
		}
	}
	return list, sum
}

// peopleByDay returns the number of people for each day since a time that the
// log has one for, newest first. The server counts from the start again when it
// restarts, so a day with several lines has a range: at least the largest number,
// at most the sum.
func peopleByDay(lines []Line, from, now time.Time) []share {
	least, most := map[string]int{}, map[string]int{}
	for _, l := range lines {
		least[l.Day] = max(least[l.Day], int(l.People))
		most[l.Day] += int(l.People)
	}
	var list []share
	for d := now; !d.Before(from); d = d.AddDate(0, 0, -1) {
		key := d.Format(dayKey)
		if most[key] == 0 {
			continue
		}
		n := count(least[key])
		if most[key] > least[key] {
			n += "–" + count(most[key])
		}
		list = append(list, share{Label: day(d, now), N: n})
	}
	return list
}

func makeTraffic(snap *Snapshot, now time.Time, days int) traffic {
	from := since(now, days)
	byTool, byClient := map[string]int{}, map[string]int{}
	failedWhy, emptyWhy := map[string]int{}, map[string]int{}
	var all, failed, paused int
	for _, c := range snap.Calls {
		if c.Time.Before(from) {
			continue
		}
		all++
		byTool[toolName(c.Tool)]++
		byClient[clientName(c.Client)]++
		switch c.Outcome {
		case "ok":
			emptyWhy[c.Why]++
		case "paused":
			paused++
		default:
			failed++
			failedWhy[c.Why]++
		}
	}
	// The log tells why a call failed in the line of the call or in one of its
	// own. A failed call with neither had a question that can't be answered.
	reasons := map[string]int{}
	for _, e := range snap.Events {
		if !e.Time.Before(from) {
			reasons[e.Msg]++
		}
	}
	explained := reasons["daily limit reached"] + reasons["too many requests"] + reasons["BKK API error"] + reasons["internal error"] + reasons["crash"]

	v := traffic{Title: fmt.Sprintf("%s hívás %d nap alatt", count(all), days)}
	for _, d := range []int{7, 14, 30} {
		v.Periods = append(v.Periods, choice{Label: strconv.Itoa(d) + " nap", Query: "?napok=" + strconv.Itoa(d), Current: d == days})
	}
	v.Tools, v.Clients = shares(byTool, all), shares(byClient, all)
	v.Empty, _ = whyShares(emptyWhy)
	v.People = peopleByDay(snap.People, from, now)
	told, known := whyShares(failedWhy)
	for _, f := range []struct {
		n     int
		label string
	}{
		{reasons["daily limit reached"], "elfogyott a napi keret"},
		{reasons["BKK API error"], "a BKK hibát adott vagy nem válaszolt"},
		{reasons["too many requests"], "túl sok kérés ment egyszerre a BKK felé"},
		{reasons["internal error"] + reasons["crash"], "a szerver hibája"},
		{max(failed-explained-known, 0), "megválaszolhatatlan kérdés, pontosabb ok nélkül"},
		{paused, "a szerver szünetelt"},
	} {
		if f.n > 0 {
			v.Fails = append(v.Fails, share{Label: f.label, N: count(f.n)})
		}
	}
	v.Fails = append(v.Fails, told...)
	return v
}

// shares orders counts, largest first.
func shares(counts map[string]int, all int) []share {
	labels := make([]string, 0, len(counts))
	for label := range counts {
		labels = append(labels, label)
	}
	slices.SortFunc(labels, func(a, b string) int {
		if counts[a] != counts[b] {
			return counts[b] - counts[a]
		}
		return strings.Compare(a, b)
	})
	var list []share
	for _, label := range labels {
		n := counts[label]
		list = append(list, share{
			Label: label, N: count(n),
			Width:   strconv.Itoa(max(n*100/counts[labels[0]], 1)),
			Percent: strconv.Itoa((n*100+all/2)/all) + "%",
		})
	}
	return list
}

type event struct {
	When  string
	Kind  string
	Class string
	Text  string
}

type events struct {
	Filters []choice
	Rows    []event
}

// eventText describes n lines of one kind from one day.
func eventText(e Line, n int) string {
	times := count(n)
	switch e.Msg {
	case "caller over the daily limit":
		return fmt.Sprintf("Egy hálózat elérte a napi hívásszámát: %s. Kliens: %s.", e.Network, clientName(e.Client))
	case "shared limit reached":
		return fmt.Sprintf("Elfogyott a(z) %s felhasználóinak közös napi hívásszáma. Éjfélig a szerver egyiküknek sem válaszol.", e.Assistant)
	case "refused by a limit":
		return refusedText(e)
	case "daily limit reached":
		return "Elfogyott a napi BKK-keret. " + times + " hívás kapott emiatt hibát."
	case "too many requests":
		return "Túl sok kérés ment egyszerre a BKK felé. " + times + " hívás kapott emiatt hibát."
	case "BKK API error":
		return "A BKK hibát adott vagy nem válaszolt. " + times + " hívás kapott emiatt hibát."
	case "internal error":
		return "Belső hiba a szerverben, " + times + " hívásnál."
	case "crash":
		return "A szerver egy eszköze összeomlott, " + times + " alkalommal. A hívók hibaüzenetet kaptak."
	case "the count of the day wasn't kept":
		return "A számláló (Firestore) nem volt elérhető, " + times + " alkalommal. A szerver közben a memóriában számolt."
	case "website refused":
		return "Egy nem engedélyezett weboldal próbálta hívni a szervert, " + times + " alkalommal: " + e.Origin + "."
	case "stopped":
		return "A szerver hibával állt le, " + times + " alkalommal."
	case "the settings can't be read":
		return "A szerver nem tudta beolvasni a Vezérlés oldalon megadott beállításokat, " + times + " alkalommal. Közben az utoljára beolvasottal ment tovább."
	}
	return fmt.Sprintf("Más bejegyzés a naplóban, %s alkalommal: %.80s", times, e.Msg)
}

// refusedText tells what the limits for a network address refused.
func refusedText(e Line) string {
	var parts []string
	for _, p := range []struct {
		n     float64
		label string
	}{{e.OverMinute, "hívás (percenkénti)"}, {e.OverDay, "hívás (napi)"}, {e.Requests, "kérés (percenkénti)"}} {
		if p.n > 0 {
			parts = append(parts, count(int(p.n))+" "+p.label)
		}
	}
	return "A hívónkénti korlátok miatt elutasítva: " + strings.Join(parts, ", ") + "."
}

const maxEventRows = 200

// makeEvents lists the warnings and errors. Lines of one kind from one day make
// one row, so that a day without requests left doesn't fill the page.
func makeEvents(snap *Snapshot, now time.Time, level string) events {
	loc := now.Location()
	v := events{Filters: []choice{
		{Label: "Mind", Query: "?", Current: level == ""},
		{Label: "Figyelmeztetések", Query: "?szint=WARN", Current: level == "WARN"},
		{Label: "Hibák", Query: "?szint=ERROR", Current: level == "ERROR"},
	}}
	type group struct {
		first Line
		n     int
	}
	groups := map[string]*group{}
	var order []string
	for _, e := range snap.Events { // newest first
		if level != "" && e.Level != level {
			continue
		}
		key := e.Time.In(loc).Format(dayKey) + "\n" + e.Msg + "\n" + e.Network + "\n" + e.Assistant + "\n" + e.Origin
		g, ok := groups[key]
		if !ok {
			g = &group{}
			groups[key] = g
			order = append(order, key)
		}
		// These lines hold counts, which add up.
		e.OverMinute += g.first.OverMinute
		e.OverDay += g.first.OverDay
		e.Requests += g.first.Requests
		g.first, g.n = e, g.n+1
	}
	for _, key := range order[:min(len(order), maxEventRows)] {
		g := groups[key]
		row := event{When: when(g.first.Time.In(loc), now), Kind: "Figyelmeztetés", Class: "warn", Text: eventText(g.first, g.n)}
		if g.first.Level == "ERROR" {
			row.Kind, row.Class = "Hiba", "error"
		}
		v.Rows = append(v.Rows, row)
	}
	return v
}
