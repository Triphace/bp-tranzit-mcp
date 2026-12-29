package transit

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A trip is also told in lines that are ready to show to a person, in
// Markdown: a square in the colour of each line, the name of the line and the
// stops in bold. Besides the rides, only a walk that the person must know of and
// what they must watch have a line, in the order in which they come.

const (
	timeLayout = "2006-01-02T15:04Z07:00"
	walkMode   = "walk"
	// tightSpare is the time for a transfer below which the text warns.
	tightSpare = 2
	// longWalkLeg is the length of a walk in minutes from which the text tells it
	// even between two rides, and the summary names it.
	longWalkLeg = 5
)

type tripWords struct {
	vehicles               map[string]string
	minutes, date          string
	live, late, early      string
	booking, tight, missed string
	now, in, at            string // when the vehicle departs, for those at the stop
	walk, onFoot, towards  string
	start, destination     string // for ends that are only a position
	more                   func(n int) string
	tooLate                tooLateWords
	months                 [12]string
}

// tooLateWords tell that the time to arrive can't be kept any more. They get the
// time to arrive and the time at which the vehicle left, and when the next trip
// starts and arrives.
type tooLateWords struct {
	byTimetable, byLiveData, onFoot string
	next, noLater, noLiveData       string
}

var words = map[string]tripWords{
	"hu": {
		vehicles: map[string]string{"bus": "busz", "tram": "villamos", "subway": "metró", "trolleybus": "trolibusz", "suburban railway": "HÉV",
			"rail": "vonat", "coach": "távolsági busz", "ferry": "hajó", "funicular": "sikló", "cable car": "libegő"},
		minutes: "%d perc", date: "%[2]s %[1]d. ",
		live: "élő", late: "élő, %d perc késés", early: "élő, %d perccel korábban",
		booking: "Csak előre foglalva jár.", tight: "⏱️ **Szoros átszállás:** %d perc tartalék", missed: "⏱️ **Nem éred el a csatlakozást**",
		now: "a %s most indul", in: "a %s %d perc múlva indul", at: "a %s %s-kor indul",
		walk: "%d perc séta", onFoot: "séta", towards: " %s felé", start: "Kiindulópont", destination: "Úti cél",
		more: func(n int) string { return fmt.Sprintf("és még %d közlemény", n) },
		tooLate: tooLateWords{
			byTimetable: "A menetrend szerint %s már nem érsz oda: a járat, amellyel odaértél volna, %s-kor elment.",
			byLiveData:  "%s már nem érsz oda: a járat, amellyel odaértél volna, %s-kor elment.",
			onFoot:      "%s már nem érsz oda.",
			next:        "A következővel %s-kor indulsz, és %s érsz oda.",
			noLater:     "Későbbi utat most nem találtam.",
			noLiveData:  "Ahhoz a járathoz nem volt élő adat, ezért ha szerinted késhet, nézd meg a BudapestGO-ban is.",
		},
		months: [12]string{"jan.", "febr.", "márc.", "ápr.", "máj.", "jún.", "júl.", "aug.", "szept.", "okt.", "nov.", "dec."},
	},
	"en": {
		vehicles: map[string]string{"bus": "bus", "tram": "tram", "subway": "metro", "trolleybus": "trolleybus", "suburban railway": "suburban rail",
			"rail": "train", "coach": "coach", "ferry": "boat", "funicular": "funicular", "cable car": "chairlift"},
		minutes: "%d min", date: "%d %s ",
		live: "live", late: "live, %d min late", early: "live, %d min early",
		booking: "Runs only if booked in advance.", tight: "⏱️ **Tight transfer:** %d min to spare", missed: "⏱️ **You miss this connection**",
		now: "the %s departs now", in: "the %s departs in %d min", at: "the %s departs at %s",
		walk: "%d min walk", onFoot: "walk", towards: " towards %s", start: "Start", destination: "Destination",
		more: func(n int) string {
			if n == 1 {
				return "and 1 more notice"
			}
			return fmt.Sprintf("and %d more notices", n)
		},
		tooLate: tooLateWords{
			byTimetable: "By the timetable you can't get there by %s any more: the ride that would have got you there left at %s.",
			byLiveData:  "You can't get there by %s any more: the ride that would have got you there left at %s.",
			onFoot:      "You can't get there by %s any more.",
			next:        "With the next one you leave at %s and get there at %s.",
			noLater:     "I found no later trip for now.",
			noLiveData:  "There was no live data for that ride, so if you think that it may be late, check BudapestGO too.",
		},
		months: [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
	},
}

// vehicle returns what a person calls a vehicle of a mode.
func (w tripWords) vehicle(mode string) string {
	if v := w.vehicles[mode]; v != "" {
		return v
	}
	return mode
}

// departure tells when a ride departs, as the card does: counted from now, or the
// time when that is more than an hour away.
func (w tripWords) departure(l TripLeg, now string) string {
	vehicle := w.vehicle(l.Mode)
	switch wait := between(now, l.Depart); {
	case wait > 60:
		return fmt.Sprintf(w.at, vehicle, shortClock(l.Depart))
	case wait > 0:
		return fmt.Sprintf(w.in, vehicle, wait)
	}
	return fmt.Sprintf(w.now, vehicle)
}

// tripText returns a trip in lines, and in one line. now is the time in
// Budapest. The text leaves out its date.
func tripText(t Trip, lang, now string) (text, summary string) {
	w, today := words[lang], now[:10]
	head := fmt.Sprintf("%s–%s · "+w.minutes, clock(t.Depart), clock(t.Arrive), between(t.Depart, t.Arrive))
	head = dateUnless(today, t.Depart, w) + head
	lines := []string{"**" + head + "**"}
	if t.AtStop { // it begins with a ride
		departure := w.departure(t.Legs[0], now)
		lines = append(lines, "⏱️ **"+capital(departure)+"**")
		head += " (" + departure + ")"
	}
	if len(t.Legs) == 1 && t.Legs[0].Mode == walkMode {
		return lines[0] + "\n" + walkLine(t.Legs[0], w), head + " · 🚶 " + w.onFoot
	}
	var parts []string // of the summary
	ridden := false
	for i, l := range t.Legs {
		if l.Mode == walkMode {
			n, transfer := between(l.Depart, l.Arrive), i > 0 && i < len(t.Legs)-1
			// A short walk between two rides shows in their stops and times. One of
			// a minute at a stop of the same name is only the way to the platform.
			if n >= longWalkLeg || !transfer && (n > 1 || n == 1 && l.From != l.To) {
				lines = append(lines, walkLine(l, w))
			}
			if n >= longWalkLeg {
				parts = append(parts, "🚶 "+fmt.Sprintf(w.walk, n))
			}
			continue
		}
		if ridden {
			if spare := between(t.Legs[i-1].Arrive, l.Depart); spare < 0 {
				lines = append(lines, w.missed)
			} else if spare < tightSpare {
				lines = append(lines, fmt.Sprintf(w.tight, spare))
			}
		}
		name, vehicle := inline(l.Line), w.vehicle(l.Mode)
		ride := square(l.Color) + " **" + name + "** " + vehicle
		if name == "" {
			ride = square(l.Color) + " **" + vehicle + "**"
		}
		parts, ridden = append(parts, ride), true
		direction := ""
		if l.Headsign != "" && l.Headsign != l.To {
			direction = fmt.Sprintf(w.towards, inline(l.Headsign))
		}
		line := fmt.Sprintf("%s%s · %s **%s** → %s **%s**", ride, direction, clock(l.Depart), endName(l.From, w.start), clock(l.Arrive), endName(l.To, w.destination))
		switch {
		case !l.Live:
		case *l.Delay > 0:
			line += " · " + fmt.Sprintf(w.late, *l.Delay)
		case *l.Delay < 0:
			line += " · " + fmt.Sprintf(w.early, -*l.Delay)
		default:
			line += " · " + w.live
		}
		lines = append(lines, line)
		if l.Booking {
			lines = append(lines, "⚠️ "+w.booking)
		}
		for _, a := range l.Alerts {
			alert := "⚠️ " + capital(inline(a.Title))
			if a.Details != "" && a.Details != a.Title {
				alert += ": " + inline(a.Details)
			}
			lines = append(lines, alert)
		}
		if l.More > 0 {
			lines = append(lines, "⚠️ "+w.more(l.More))
		}
	}
	return strings.Join(lines, "\n"), head + " · " + strings.Join(parts, " → ")
}

// walkLine tells when a walk starts, from where to where it goes and how long it is.
func walkLine(l TripLeg, w tripWords) string {
	way := "**" + endName(l.From, w.start) + "**"
	if l.From != l.To {
		way += " → **" + endName(l.To, w.destination) + "**"
	}
	return fmt.Sprintf("🚶 %s %s · "+w.walk+" (%d m)", clock(l.Depart), way, between(l.Depart, l.Arrive), l.Metres)
}

// endName returns the name of an end of a walk or a ride, or instead if that is
// only a position, which says nothing to a person.
func endName(v, instead string) string {
	if _, _, ok := parseCoord(v); ok {
		return instead
	}
	return inline(v)
}

// clock returns the time of day of a formatted time.
func clock(t string) string { return t[11:16] }

// shortClock is clock as a sentence has it: 8:17, not 08:17.
func shortClock(t string) string { return strings.TrimPrefix(clock(t), "0") }

// frontVowel matches the minutes after which Hungarian writes -re and not -ra: it
// depends on how the last number is said. The full hour takes -ra, like "óra".
// The card has the same rule.
var frontVowel = regexp.MustCompile(`([124579]|[145]0)$`)

// sayTime returns the time of day for a sentence. In Hungarian it has the ending
// that says by when or at what time someone gets there.
func sayTime(t, lang string) string {
	v := shortClock(t)
	switch {
	case lang != "hu":
		return v
	case frontVowel.MatchString(v):
		return v + "-re"
	}
	return v + "-ra"
}

// dateUnless returns the date of a formatted time, or nothing if it is today.
func dateUnless(today, t string, w tripWords) string {
	day, err := time.Parse(timeLayout, t)
	if err != nil || t[:10] == today {
		return ""
	}
	return fmt.Sprintf(w.date, day.Day(), w.months[day.Month()-1])
}

// minutes returns a formatted time as a number that grows with it.
func minutes(t string) int64 {
	at, _ := time.Parse(timeLayout, t)
	return at.Unix() / 60
}

// between returns the minutes from one formatted time to another, as a person
// counts them from the times shown.
func between(from, to string) int {
	a, _ := time.Parse(timeLayout, from)
	b, _ := time.Parse(timeLayout, to)
	return int(b.Sub(a) / time.Minute)
}

var markdown = strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "`", "\\`", "[", `\[`, "]", `\]`)

// inline makes a text of the transport company safe inside a line of Markdown.
func inline(v string) string {
	return markdown.Replace(strings.Join(strings.Fields(v), " "))
}

func capital(v string) string {
	r, n := utf8.DecodeRuneInString(v)
	return string(unicode.ToUpper(r)) + v[n:]
}

// square returns the coloured square nearest to the colour of a line, which is
// RRGGBB or empty. There are only nine, so pink becomes red.
func square(color string) string {
	n, err := strconv.ParseUint(color, 16, 32)
	if err != nil {
		return "⬜"
	}
	r, g, b := float64(n>>16)/255, float64(n>>8&0xFF)/255, float64(n&0xFF)/255
	hi, lo := max(r, g, b), min(r, g, b)
	switch {
	case hi < 0.25:
		return "⬛"
	case hi-lo < 0.15*hi: // a grey
		if hi > 0.6 {
			return "⬜"
		}
		return "⬛"
	}
	var hue float64
	switch hi {
	case r:
		hue = math.Mod((g-b)/(hi-lo)+6, 6)
	case g:
		hue = (b-r)/(hi-lo) + 2
	default:
		hue = (r-g)/(hi-lo) + 4
	}
	switch hue *= 60; {
	case hue < 15 || hue >= 335:
		return "🟥"
	case hue < 45 && hi < 0.7:
		return "🟫"
	case hue < 45:
		return "🟧"
	case hue < 70:
		return "🟨"
	case hue < 170:
		return "🟩"
	case hue < 260:
		return "🟦"
	}
	return "🟪"
}
