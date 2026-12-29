package mcpserver

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// lastCall returns the last line about a tool call.
func lastCall(t *testing.T, log string) map[string]any {
	t.Helper()
	at := strings.LastIndex(log, `"msg":"tool call"`)
	if at < 0 {
		t.Fatal("no call in the log")
	}
	line := log[strings.LastIndex(log[:at], "\n")+1:]
	var fields map[string]any
	if err := json.Unmarshal([]byte(strings.SplitN(line, "\n", 2)[0]), &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

var logTime = regexp.MustCompile(`"time":"[^"]*",`)

func TestTheLogTellsWhyACallGotNothing(t *testing.T) {
	const name, id, past = "Titkos utca", "BKK_SECRET", "2026-01-02T03:04"
	trip := func(more map[string]any) map[string]any {
		args := map[string]any{"from": "47.507,19.024", "to": "47.497,19.070"}
		for k, v := range more {
			args[k] = v
		}
		return args
	}
	for what, c := range map[string]struct {
		endpoint, answer string // what the API says
		tool             string
		args             map[string]any
		outcome, why     string
	}{
		"a name that no stop has":     {"search", "search_empty", "find_stops", map[string]any{"query": name}, "ok", "no_stop"},
		"departures from such a name": {"search", "search_empty", "departures", map[string]any{"stop": name}, "error", "no_stop"},
		"a trip from such a name":     {"search", "search_empty", "plan_trip", trip(map[string]any{"from": name}), "error", "no_stop"},
		"no way":                      {"plan-trip", "plan_not_found", "plan_trip", trip(nil), "ok", "no_trip"},
		"no way, on the card":         {"plan-trip", "plan_not_found", tripCardTool, trip(nil), "ok", "no_trip"},
		"a short walk":                {"plan-trip", "plan_too_close", "plan_trip", trip(nil), "ok", "too_close"},
		"the same place":              {"", "", "plan_trip", trip(map[string]any{"to": "47.507,19.024"}), "error", "too_close"},
		"a time that has passed":      {"", "", "plan_trip", trip(map[string]any{"time": past}), "error", "time_passed"},
		"a time that can't be read":   {"", "", tripCardTool, trip(map[string]any{"time": name}), "error", "bad_input"},
		"a line that doesn't stop":    {"", "", "departures", map[string]any{"stop": id, "line": "999"}, "ok", "no_departure"},
		"an answer":                   {"", "", "plan_trip", trip(nil), "ok", ""},
	} {
		t.Run(what, func(t *testing.T) {
			f := setup(t, 100)
			if c.endpoint != "" {
				f.api.Answer(c.endpoint, c.answer)
			}
			call(t, f.connect(t), c.tool, c.args)
			line := lastCall(t, f.log.String())
			why, _ := line["why"].(string)
			if line["outcome"] != c.outcome || why != c.why {
				t.Errorf("outcome %v because of %q, want %s and %q", line["outcome"], why, c.outcome, c.why)
			}
			// The reason is all that the log may tell about the question.
			// The time of a line can hold the same digits by chance.
			log := logTime.ReplaceAllString(f.log.String(), "")
			for _, asked := range []string{name, id, past, "999", "47.5", "19.0"} {
				if strings.Contains(log, asked) {
					t.Errorf("the log holds what was asked, %q: %s", asked, log)
				}
			}
		})
	}
}

func TestAnErrorOfTheAPIIsNotTheCallersFault(t *testing.T) {
	f := setup(t, 100)
	f.api.Fail(503)
	call(t, f.connect(t), "departures", map[string]any{"stop": "BKK_X"})
	if line := lastCall(t, f.log.String()); line["outcome"] != "error" || line["why"] != nil {
		t.Errorf("line = %v", line)
	}
}
