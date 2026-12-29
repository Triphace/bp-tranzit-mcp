package transit

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
)

func TestPlainText(t *testing.T) {
	for in, want := range map[string]string{
		"<p>a &amp; b</p><p> c  d </p>":                   "a & b\nc d",
		"a<script>x</script><br/>b":                       "ax\nb",
		"in\u200bvisi\u202eble\u00ad and\x00\x1b[31m red": "invisible and[31m red",
	} {
		if got := plainText(in); got != want {
			t.Errorf("plainText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPlainName(t *testing.T) {
	for in, want := range map[string]string{
		"Széll Kálmán tér M":                    "Széll Kálmán tér M",
		"Széll <b>Kálmán</b>\n\ntér\u202e<br>M": "Széll Kálmán tér M",
		"\u200b":                 "",
		strings.Repeat("á", 121): strings.Repeat("á", 120) + "…",
	} {
		if got := plainName(in); got != want {
			t.Errorf("plainName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWebAddress(t *testing.T) {
	const good = "https://bkk.hu/hirek/1?x=y"
	if got := webAddress(good); got != good {
		t.Errorf("webAddress(%q) = %q", good, got)
	}
	for _, bad := range []string{"", "javascript:alert(1)", "data:text/html,x", "//bkk.hu", "bkk.hu", "https://bkk.hu@evil.example/", "https://"} {
		if got := webAddress(bad); got != "" {
			t.Errorf("webAddress(%q) = %q, want nothing", bad, got)
		}
	}
}

func TestTripText(t *testing.T) {
	at := func(clock string) string { return "2026-12-25T" + clock + "+01:00" }
	walk := func(from, to, depart, arrive string, m int) TripLeg {
		return TripLeg{Mode: "walk", From: from, To: to, Depart: at(depart), Arrive: at(arrive), Metres: m}
	}
	ride := func(mode, line, color, from, to, depart, arrive string) TripLeg {
		return TripLeg{Mode: mode, Line: line, Color: color, From: from, To: to, Depart: at(depart), Arrive: at(arrive)}
	}
	late, early := 2, -1
	tram := ride("tram", "47", "FFD800", "Móricz Zsigmond körtér M", "Deák Ferenc tér M", "13:52", "14:03")
	tram.Live, tram.Delay = true, &late
	tram.Alerts = []TripAlert{{Title: "megállóáthelyezés", Details: "A 47-es\nhátrébb áll meg."}, {Title: "lift", Details: "lift"}}
	tram.Headsign = tram.To // says nothing new, so it is left out
	metro := ride("subway", "M1", "FFD800", "Deák Ferenc tér", "Hősök tere", "14:06", "14:14")
	metro.Headsign = "Mexikói út"
	coach := ride("coach", "1077", "F9AB13", "Budapest, Örs vezér tere", "Gödöllő, vasútállomás", "16:09", "16:42")
	coach.Headsign = "Szolnok_"
	bus := ride("bus", "*7*", "009EE3", "A_[b]", "C", "14:04", "14:20")
	bus.Live, bus.Delay, bus.Booking = true, &early, true
	for name, c := range map[string]struct {
		trip          Trip
		lang          string
		text, summary string
	}{
		"all that can happen": {
			Trip{Depart: at("13:50"), Arrive: at("14:18"), Legs: []TripLeg{walk("47.4781,19.0466", "Móricz Zsigmond körtér M", "13:50", "13:52", 110), tram,
				walk("Deák Ferenc tér M", "Deák Ferenc tér", "14:03", "14:05", 118), metro, walk("Hősök tere", "47.5163,19.0777", "14:14", "14:18", 168)}}, "hu",
			"**13:50–14:18 · 28 perc**\n" +
				"🚶 13:50 **Kiindulópont** → **Móricz Zsigmond körtér M** · 2 perc séta (110 m)\n" +
				"🟨 **47** villamos · 13:52 **Móricz Zsigmond körtér M** → 14:03 **Deák Ferenc tér M** · élő, 2 perc késés\n" +
				"⚠️ Megállóáthelyezés: A 47-es hátrébb áll meg.\n" +
				"⚠️ Lift\n" +
				"⏱️ **Szoros átszállás:** 1 perc tartalék\n" +
				"🟨 **M1** metró Mexikói út felé · 14:06 **Deák Ferenc tér** → 14:14 **Hősök tere**\n" +
				"🚶 14:14 **Hősök tere** → **Úti cél** · 4 perc séta (168 m)",
			"13:50–14:18 · 28 perc · 🟨 **47** villamos → 🟨 **M1** metró",
		},
		// A walk of no time has no line. The names can't break the Markdown.
		"in English": {
			Trip{Depart: at("13:52"), Arrive: at("14:20"), Legs: []TripLeg{tram, bus, walk("C", "D", "14:20", "14:20", 20)}}, "en",
			"**13:52–14:20 · 28 min**\n" +
				"🟨 **47** tram · 13:52 **Móricz Zsigmond körtér M** → 14:03 **Deák Ferenc tér M** · live, 2 min late\n" +
				"⚠️ Megállóáthelyezés: A 47-es hátrébb áll meg.\n" +
				"⚠️ Lift\n" +
				"⏱️ **Tight transfer:** 1 min to spare\n" +
				"🟦 **\\*7\\*** bus · 14:04 **A\\_\\[b\\]** → 14:20 **C** · live, 1 min early\n" +
				"⚠️ Runs only if booked in advance.",
			"13:52–14:20 · 28 min · 🟨 **47** tram → 🟦 **\\*7\\*** bus",
		},
		"a long walk between, a missed ride, a ride without a name": {
			Trip{Depart: at("13:52"), Arrive: at("14:14"), Legs: []TripLeg{
				ride("funicular", "", "", "Clark Ádám tér", "Szent György tér", "13:52", "13:55"), walk("Szent György tér", "Déli_pályaudvar", "13:55", "14:04", 584),
				ride("rail", "S50", "", "Déli pályaudvar", "Kelenföld", "14:03", "14:14")}}, "hu",
			"**13:52–14:14 · 22 perc**\n" +
				"⬜ **sikló** · 13:52 **Clark Ádám tér** → 13:55 **Szent György tér**\n" +
				"🚶 13:55 **Szent György tér** → **Déli\\_pályaudvar** · 9 perc séta (584 m)\n" +
				"⏱️ **Nem éred el a csatlakozást**\n" +
				"⬜ **S50** vonat · 14:03 **Déli pályaudvar** → 14:14 **Kelenföld**",
			"13:52–14:14 · 22 perc · ⬜ **sikló** → 🚶 9 perc séta → ⬜ **S50** vonat",
		},
		// The tram starts more than a kilometre away, which the person must see.
		"a long walk to the first ride": {
			Trip{Depart: at("20:54"), Arrive: at("21:18"), Legs: []TripLeg{walk("Füge utca", "Széll Kálmán tér M", "20:54", "21:12", 1151),
				ride("tram", "59A", "FFD800", "Széll Kálmán tér M", "Kiss János altábornagy utca", "21:12", "21:18"),
				walk("Kiss János altábornagy utca", "Kiss János altábornagy utca", "21:18", "21:18", 24)}}, "hu",
			"**20:54–21:18 · 24 perc**\n" +
				"🚶 20:54 **Füge utca** → **Széll Kálmán tér M** · 18 perc séta (1151 m)\n" +
				"🟨 **59A** villamos · 21:12 **Széll Kálmán tér M** → 21:18 **Kiss János altábornagy utca**",
			"20:54–21:18 · 24 perc · 🚶 18 perc séta → 🟨 **59A** villamos",
		},
		"walks at a stop of the same name": {
			Trip{Depart: at("21:02"), Arrive: at("21:09"), Legs: []TripLeg{walk("Deák Ferenc tér", "Deák Ferenc tér", "21:02", "21:05", 307),
				ride("subway", "M2", "E41F18", "Deák Ferenc tér", "Batthyány tér", "21:05", "21:08"), walk("Batthyány tér", "Batthyány tér", "21:08", "21:09", 60)}}, "en",
			"**21:02–21:09 · 7 min**\n" +
				"🚶 21:02 **Deák Ferenc tér** · 3 min walk (307 m)\n" +
				"🟥 **M2** metro · 21:05 **Deák Ferenc tér** → 21:08 **Batthyány tér**",
			"21:02–21:09 · 7 min · 🟥 **M2** metro",
		},
		// A ride can start or end at the position itself, without a walk.
		"rides from and to a position": {
			Trip{Depart: at("16:09"), Arrive: at("16:42"), Legs: []TripLeg{ride("bus", "7", "009EE3", "47.4781,19.0466", "47.5163, 19.0777", "16:09", "16:42")}}, "hu",
			"**16:09–16:42 · 33 perc**\n🟦 **7** busz · 16:09 **Kiindulópont** → 16:42 **Úti cél**",
			"16:09–16:42 · 33 perc · 🟦 **7** busz",
		},
		"a coach": {
			Trip{Depart: at("16:09"), Arrive: at("16:42"), Legs: []TripLeg{coach}}, "hu",
			"**16:09–16:42 · 33 perc**\n🟧 **1077** távolsági busz Szolnok\\_ felé · 16:09 **Budapest, Örs vezér tere** → 16:42 **Gödöllő, vasútállomás**",
			"16:09–16:42 · 33 perc · 🟧 **1077** távolsági busz",
		},
		"a coach in English": {
			Trip{Depart: at("16:09"), Arrive: at("16:42"), Legs: []TripLeg{coach}}, "en",
			"**16:09–16:42 · 33 min**\n🟧 **1077** coach towards Szolnok\\_ · 16:09 **Budapest, Örs vezér tere** → 16:42 **Gödöllő, vasútállomás**",
			"16:09–16:42 · 33 min · 🟧 **1077** coach",
		},
		"only a walk, on another day": {
			Trip{Depart: "2026-12-26T09:30+01:00", Arrive: "2026-12-26T09:42+01:00", Walk: 850, Legs: []TripLeg{{Mode: "walk", From: "Etele tér", To: "Kelenföld", Depart: "2026-12-26T09:30+01:00", Arrive: "2026-12-26T09:42+01:00", Metres: 850}}}, "hu",
			"**dec. 26. 09:30–09:42 · 12 perc**\n🚶 09:30 **Etele tér** → **Kelenföld** · 12 perc séta (850 m)",
			"dec. 26. 09:30–09:42 · 12 perc · 🚶 séta",
		},
	} {
		if text, summary := tripText(c.trip, c.lang, at("13:00")); text != c.text || summary != c.summary {
			t.Errorf("%s:\n%s\n%s\nwant\n%s\n%s", name, text, summary, c.text, c.summary)
		}
	}
	if text, _ := tripText(Trip{Depart: "2026-12-26T09:30+01:00", Arrive: "2026-12-26T09:42+01:00", Legs: []TripLeg{{Mode: "walk", From: "A", To: "B", Depart: "2026-12-26T09:30+01:00", Arrive: "2026-12-26T09:42+01:00"}}}, "en", at("13:00")); !strings.HasPrefix(text, "**26 Dec 09:30–09:42 · 12 min**\n🚶 09:30 **A** → **B** · 12 min walk") {
		t.Errorf("in English: %s", text)
	}
}

// Nobody has to set out for a ride from where they are: the vehicle departs, not
// the person.
func TestTextForSomeoneAtTheStop(t *testing.T) {
	const day = "2026-12-25T"
	for _, c := range []struct{ mode, lang, now, want string }{
		{"subway", "hu", "12:28", "A metró 1 perc múlva indul"},
		{"subway", "hu", "12:29", "A metró most indul"},
		{"tram", "hu", "11:29", "A villamos 60 perc múlva indul"},
		{"suburban railway", "hu", "11:28", "A HÉV 12:29-kor indul"},
		{"bus", "en", "12:28", "The bus departs in 1 min"},
		{"coach", "en", "12:29", "The coach departs now"},
		{"ferry", "en", "11:28", "The boat departs at 12:29"},
	} {
		leg := TripLeg{Mode: c.mode, Line: "X", From: "A", To: "B", Depart: day + "12:29+01:00", Arrive: day + "12:37+01:00"}
		text, summary := tripText(Trip{Depart: leg.Depart, Arrive: leg.Arrive, Legs: []TripLeg{leg}, AtStop: true}, c.lang, day+c.now+"+01:00")
		if lines := strings.Split(text, "\n"); len(lines) != 3 || lines[1] != "⏱️ **"+c.want+"**" {
			t.Errorf("text = %q, want the line %q", text, c.want)
		}
		if !strings.Contains(strings.ToLower(summary), " ("+strings.ToLower(c.want)+") · ") {
			t.Errorf("summary = %q, want %q in it", summary, c.want)
		}
	}
}

// The colours are those of BKK's lines.
func TestSquare(t *testing.T) {
	for color, want := range map[string]string{
		"FFD800": "🟨", "009EE3": "🟦", "E41F18": "🟥", "4CA22F": "🟩", "005CA5": "🟦", "821066": "🟪", "824B00": "🟫", "EE7203": "🟧",
		"ED677E": "🟥", "1E1E1E": "⬛", "000000": "⬛", "777777": "⬛", "C0C0C0": "⬜", "FFFFFF": "⬜", "": "⬜", "red": "⬜",
	} {
		if got := square(color); got != want {
			t.Errorf("square(%q) = %s, want %s", color, got, want)
		}
	}
}

// The texts are BKK's.
func TestLegAlerts(t *testing.T) {
	alert := func(hu, huDetails, en, enDetails string) futar.Alert {
		return futar.Alert{
			Header:      &futar.TranslatedString{Translations: map[string]string{"hu": hu, "en": en}},
			Description: &futar.TranslatedString{Translations: map[string]string{"hu": huDetails, "en": enDetails}},
		}
	}
	alerts := map[string]futar.Alert{
		"lift": alert("Pillangó utca állomás akadálymentesen nem érhető el", "Az M2-es metró a Pillangó utca állomásnál akadálymentesen nem érhető el.",
			"currently no barrier-free access is available to Pillangó utca station", "Metro M2 currently no barrier-free access is available to Pillangó utca station ."),
		"lights": alert("fénytrolibusz", "Fénytroli közlekedik december 25-én.", "Christmas light trolleybus", "The illuminated Xmas Trolleybus is in service."),
		"diversion": alert("terelve közlekedik, nem érinti a Szervita tér megállót", "A 15-ös autóbusz terelve közlekedik, nem érinti a Szervita tér megállót.",
			"runs on a diverted route, does not stop at Szervita tér", "Bus 15 runs on a diverted route, does not stop at Szervita tér."),
		"moved": alert("megállóáthelyezés", "A 139-es megállóját előrébb helyezik.", "stop relocation", ""),
	}
	at := futar.Millis{Time: time.Unix(1, 0)}
	ride := futar.Leg{Start: at, End: at, AlertIDs: []string{"lift", "lights", "diversion", "moved"}}
	for _, c := range []struct {
		lang       string
		wheelchair bool
		want       []TripAlert
	}{
		{"hu", false, []TripAlert{{Title: "A 15-ös autóbusz terelve közlekedik, nem érinti a Szervita tér megállót."}, {Title: "megállóáthelyezés", Details: "A 139-es megállóját előrébb helyezik."}}},
		{"en", false, []TripAlert{{Title: "Bus 15 runs on a diverted route, does not stop at Szervita tér."}, {Title: "stop relocation"}}},
		{"hu", true, []TripAlert{{Title: "Az M2-es metró a Pillangó utca állomásnál akadálymentesen nem érhető el."},
			{Title: "A 15-ös autóbusz terelve közlekedik, nem érinti a Szervita tér megállót."}, {Title: "megállóáthelyezés", Details: "A 139-es megállóját előrébb helyezik."}}},
	} {
		if got := legAlerts(ride, alerts, c.lang, c.wheelchair); !slices.Equal(got, c.want) {
			t.Errorf("in %s, wheelchair %t: %+v, want %+v", c.lang, c.wheelchair, got, c.want)
		}
	}
}

// What doesn't fit is counted, so that nobody takes the list for all there is.
func TestMoreAlertsAreCounted(t *testing.T) {
	alerts, ids := map[string]futar.Alert{}, []string{}
	for _, id := range []string{"A", "B", "C", "D", "E"} {
		alerts[id] = futar.Alert{Header: &futar.TranslatedString{Translations: map[string]string{"hu": id, "en": id}}}
		ids = append(ids, id)
	}
	at := futar.Millis{Time: time.Unix(1, 0)}
	s := &Service{loc: time.UTC}
	for n, want := range map[int]map[string]string{
		3: {"hu": "⚠️ C", "en": "⚠️ C"},
		4: {"hu": "⚠️ C\n⚠️ és még 1 közlemény", "en": "⚠️ C\n⚠️ and 1 more notice"},
		5: {"hu": "⚠️ C\n⚠️ és még 2 közlemény", "en": "⚠️ C\n⚠️ and 2 more notices"},
	} {
		for lang, end := range want {
			ride := futar.Leg{Mode: "TRAM", RouteShortName: "6", Start: at, End: at, AlertIDs: ids[:n]}
			trip := s.trip(futar.Itinerary{Start: at, End: at, Legs: []futar.Leg{ride}}, "a", "b", alerts, lang, false)
			if l := trip.Legs[0]; len(l.Alerts) != 3 || l.More != n-3 {
				t.Errorf("of %d alerts: %d and %d more", n, len(l.Alerts), l.More)
			}
			if text, _ := tripText(trip, lang, "1970-01-01T00:00Z"); !strings.HasSuffix(text, end) {
				t.Errorf("of %d alerts in %s: %q, want the end %q", n, lang, text, end)
			}
		}
	}
}

func TestSayTime(t *testing.T) {
	for clock, want := range map[string]string{
		"08:55": "8:55-re", "10:00": "10:00-ra", "00:00": "0:00-ra", "09:00": "9:00-ra", "10:10": "10:10-re", "12:20": "12:20-ra", "12:30": "12:30-ra",
		"12:40": "12:40-re", "12:50": "12:50-re", "12:01": "12:01-re", "12:12": "12:12-re", "12:23": "12:23-ra", "12:34": "12:34-re", "12:45": "12:45-re",
		"12:56": "12:56-ra", "12:07": "12:07-re", "12:18": "12:18-ra", "12:29": "12:29-re",
	} {
		at := "2026-12-23T" + clock + "+01:00"
		if got := sayTime(at, "hu"); got != want {
			t.Errorf("sayTime(%s) = %s, want %s", clock, got, want)
		}
		if got := sayTime(at, "en"); got != strings.TrimPrefix(clock, "0") {
			t.Errorf("in English %s is %s", clock, got)
		}
	}
	// The card says such times too.
	card, err := os.ReadFile("../mcpserver/trip_card.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(card), "/"+frontVowel.String()+"/.test(t) ? 're' : 'ra'") {
		t.Error("the card has another rule for the ending of a time")
	}
}

func TestNotLeft(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 30, 0, time.UTC)
	in := func(minutes int) futar.Millis {
		return futar.Millis{Time: now.Add(time.Duration(minutes) * time.Minute)}
	}
	// Each starts with a walk of five minutes, or is one.
	option := func(leaves int, ride bool) futar.Itinerary {
		it := futar.Itinerary{Start: in(leaves - 5), End: in(leaves + 10), Legs: []futar.Leg{{Mode: "WALK", Start: in(leaves - 5)}}}
		if ride {
			it.Legs = append(it.Legs, futar.Leg{Mode: "BUS", Start: in(leaves)})
		}
		return it
	}
	left, onFoot := option(-1, true), option(1, false)
	for name, c := range map[string]struct {
		all  []futar.Itinerary
		kept int
		last *futar.Itinerary
	}{
		"nothing":          {nil, 0, nil},
		"some have left":   {[]futar.Itinerary{option(-9, true), option(3, true), left}, 1, nil},
		"in this minute":   {[]futar.Itinerary{option(0, true)}, 1, nil},
		"the last to left": {[]futar.Itinerary{option(-9, true), left, option(-3, true)}, 0, &left},
		"on foot":          {[]futar.Itinerary{onFoot}, 0, &onFoot},
	} {
		kept, last := notLeft(c.all, now)
		if len(kept) != c.kept || (last == nil) != (c.last == nil) || (last != nil && last.Start != c.last.Start) {
			t.Errorf("%s: kept %+v, last %+v", name, kept, last)
		}
	}
	// Nobody missed a vehicle on foot, and what leaves next can be tomorrow's.
	s := &Service{loc: time.UTC, now: func() time.Time { return now }}
	next := []Trip{{Depart: "2026-12-24T04:30Z", Arrive: "2026-12-24T05:00Z"}, {Depart: "2026-12-24T04:35Z", Arrive: "2026-12-24T04:55Z"}}
	if got, want := s.tooLate(now, onFoot, next, "hu"), "12:00-ra már nem érsz oda. A következővel dec. 24. 4:35-kor indulsz, és 4:55-re érsz oda."; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
}

func TestQuickestTripIsKept(t *testing.T) {
	trip := func(start, end int) futar.Itinerary {
		at := func(minute int) futar.Millis { return futar.Millis{Time: time.Unix(int64(minute)*60, 0)} }
		return futar.Itinerary{Start: at(start), End: at(end)}
	}
	// The planner's order, which isn't by time.
	a, b, c, late, short := trip(7, 51), trip(7, 49), trip(0, 45), trip(20, 60), trip(5, 40)
	for name, x := range map[string]struct {
		all      []futar.Itinerary
		n        int
		arriveBy bool
		want     []futar.Itinerary
	}{
		"beyond the end":        {[]futar.Itinerary{a, b, c, short}, 3, true, []futar.Itinerary{a, b, short}},
		"the only one":          {[]futar.Itinerary{a, b, c, short}, 1, false, []futar.Itinerary{short}},
		"already there":         {[]futar.Itinerary{a, short, b, c}, 2, true, []futar.Itinerary{a, short}},
		"arrives first, if now": {[]futar.Itinerary{a, b, c, trip(30, 60)}, 2, false, []futar.Itinerary{a, c}},
		"shortest, for a time":  {[]futar.Itinerary{a, b, c, trip(30, 60)}, 2, true, []futar.Itinerary{a, trip(30, 60)}},
		"fewer than asked":      {[]futar.Itinerary{late, a}, 3, false, []futar.Itinerary{late, a}},
	} {
		same := func(p, q futar.Itinerary) bool { return p.Start == q.Start && p.End == q.End }
		if got := withQuickest(x.all, x.n, x.arriveBy); !slices.EqualFunc(got, x.want, same) {
			t.Errorf("%s: %v, want %v", name, got, x.want)
		}
	}
}
