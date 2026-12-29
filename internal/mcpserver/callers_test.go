package mcpserver

import (
	"fmt"
	"testing"
	"time"
)

func TestCallersAreBounded(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	c := newCallers(Limits{RequestsPerMinute: 1, CallsPerMinute: 10, CallsPerDay: 1}, time.UTC, func() time.Time { return now })
	c.allowCall(counted{name: "busy", kind: address})
	for i := range maxCallers - 1 {
		c.allowRequest(counted{name: fmt.Sprint(i), kind: address})
	}
	// While the list is full, newcomers share one allowance, and nobody's count
	// is lost.
	if !c.allowRequest(counted{name: "new 1", kind: address}) || c.allowRequest(counted{name: "new 2", kind: address}) {
		t.Error("newcomers must share one allowance")
	}
	if n := len(c.known); n != maxCallers {
		t.Errorf("%d callers, want %d", n, maxCallers)
	}
	now = now.Add(2 * time.Minute)
	if !c.allowRequest(counted{name: "new 3", kind: address}) || len(c.known) != 2 {
		t.Errorf("%d callers after a rest, want 2", len(c.known))
	}
	if v := c.allowCall(counted{name: "busy", kind: address}); v != callOverDayFirst {
		t.Errorf("the count of a caller was lost: %d", v)
	}
	if v := c.allowCall(counted{name: "busy", kind: address}); v != callOverDay {
		t.Errorf("a second refusal must not be the first: %d", v)
	}
	now = now.Add(24 * time.Hour)
	if v := c.allowCall(counted{name: "busy", kind: address}); v != callAllowed {
		t.Errorf("refused on the next day: %d", v)
	}
}

func TestRestedCallersAreForgotten(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	c := newCallers(Limits{RequestsPerMinute: 1, CallsPerMinute: 1, CallsPerDay: 5}, time.UTC, func() time.Time { return now })
	c.allowRequest(counted{name: "passer-by", kind: address})
	c.allowCall(counted{name: "counted", kind: address})
	now = now.Add(2 * time.Minute)
	c.allowRequest(counted{name: "new", kind: address})
	if _, kept := c.known["passer-by"]; kept || len(c.known) != 2 {
		t.Errorf("%d callers, want the one with a count for today and the new one", len(c.known))
	}
	now = now.Add(24 * time.Hour)
	c.allowRequest(counted{name: "new", kind: address})
	if len(c.known) != 1 {
		t.Errorf("%d callers on the next day, want 1", len(c.known))
	}
}

func TestAnAssistantAlwaysHasAPlace(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	c := newCallers(Limits{RequestsPerMinute: 1, CallsPerMinute: 1, CallsPerDay: 1, SharedPerMinute: 3, SharedPerDay: 3}, time.UTC, func() time.Time { return now })
	for i := range maxCallers {
		c.allowRequest(counted{name: fmt.Sprint(i), kind: address})
	}
	for i := range 3 {
		if v := c.allowCall(counted{name: claude, kind: assistant}); v != callAllowed {
			t.Errorf("call %d of an assistant was refused while the list is full: %d", i+1, v)
		}
	}
	if v := c.allowCall(counted{name: claude, kind: assistant}); v != callOverDayFirst {
		t.Errorf("an assistant has no limit: %d", v)
	}
}

// Whoever has many addresses must not take the places of the people who use an
// assistant.
func TestAFloodLeavesAssistantsTheirPlaces(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	c := newCallers(Limits{RequestsPerMinute: 10, CallsPerMinute: 1, CallsPerDay: 1, SharedPerMinute: 1, SharedPerDay: 1,
		MusePerMinute: 50, MusePerDay: 50}, time.UTC, func() time.Time { return now })
	for i := range maxCallers {
		c.allowCall(counted{name: fmt.Sprint(i), kind: address})
	}
	if c.allowCall(counted{name: "new 1", kind: address}) != callAllowed || c.allowCall(counted{name: "new 2", kind: address}) == callAllowed {
		t.Error("newcomers of no assistant must share one allowance")
	}
	for i := range 20 {
		name := fmt.Sprint("new ", i)
		if !c.allowRequest(counted{name, cloudAddress, chatGPT}) || c.allowCall(counted{name + " person", person, chatGPT}) != callAllowedFirst {
			t.Fatalf("person %d of ChatGPT has no place", i)
		}
		if !c.allowRequest(counted{name, claimedAddress, gemini}) {
			t.Fatalf("address %d of Gemini has no allowance", i)
		}
		// Muse counts for the address too, and has a new one for nearly every call.
		if c.allowCall(counted{name, address, muse}) != callAllowed {
			t.Fatalf("call %d of Muse was refused", i)
		}
	}
	if n := len(c.known); n != maxCallers+40 {
		t.Errorf("%d callers, want %d", n, maxCallers+40)
	}
	now = now.Add(24 * time.Hour)
	c.allowRequest(counted{name: "tomorrow", kind: address})
	if len(c.known) != 1 || c.proven != 0 {
		t.Errorf("%d callers on the next day, %d of them proven, want 1 and 0", len(c.known), c.proven)
	}
}

// The people of ChatGPT are bounded too, and leave the others their places.
func TestProvenCallersAreBounded(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	c := newCallers(Limits{RequestsPerMinute: 1, CallsPerMinute: 1, CallsPerDay: 1, SharedPerMinute: 1, SharedPerDay: 1}, time.UTC, func() time.Time { return now })
	for i := range maxCallers + 5 {
		c.allowCall(counted{fmt.Sprint("person ", i), person, chatGPT})
	}
	if len(c.known) != maxCallers || c.proven != maxCallers {
		t.Errorf("%d callers, %d of them proven, want %d", len(c.known), c.proven, maxCallers)
	}
	if c.allowCall(counted{name: "address", kind: address}) != callAllowed || len(c.known) != maxCallers+1 {
		t.Error("an address has no place")
	}
}

// Whoever rents a server often gets a /48, with 65,536 networks of one caller each.
func TestOneSiteHasFewPlaces(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	c := newCallers(Limits{RequestsPerMinute: 100, CallsPerMinute: 100, CallsPerDay: 2, GeminiPerMinute: 100, GeminiPerDay: 100}, time.UTC, func() time.Time { return now })
	served := 0
	for i := range 1000 {
		if c.allowCall(counted{name: fmt.Sprintf("2001:db8:1:%x::/64", i), kind: address}) == callAllowed {
			served++
		}
	}
	// One call from each of the first networks, and the allowance that the rest shares.
	if want := maxPerSite + 2; served != want {
		t.Errorf("%d calls served, want %d", served, want)
	}
	for i := range 1000 {
		c.allowRequest(counted{fmt.Sprintf("2001:db8:1:%x::/64", i), claimedAddress, gemini})
	}
	if n := len(c.known); n != maxPerSite+2 {
		t.Errorf("one site has %d places, want %d", n, maxPerSite+2)
	}
	if c.allowCall(counted{name: "2001:db8:2:1::/64", kind: address}) != callAllowed || c.allowCall(counted{name: "203.0.113.7", kind: address}) != callAllowed {
		t.Error("another site is refused")
	}
	now = now.Add(24 * time.Hour)
	c.allowRequest(counted{name: "2001:db8:1:ffff::/64", kind: address})
	if len(c.known) != 1 || len(c.sites) != 1 || c.sites["2001:db8:1::/48"] != 1 {
		t.Errorf("places are left from yesterday: %d callers, sites %v", len(c.known), c.sites)
	}
}
