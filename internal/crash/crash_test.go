package crash

import (
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"strings"
	"testing"
)

type places struct{ near map[string]float64 }

//go:noinline
func (p *places) find(lat, lon float64) error {
	p.near["private"] = lat * lon // the map is nil
	return nil
}

func TestCatchLeavesOutWhatWasAsked(t *testing.T) {
	lat, lon := 47.4979, 19.0402
	secrets := []string{"private", "47.4979", fmt.Sprintf("%x", math.Float64bits(lat)), fmt.Sprintf("%x", math.Float64bits(lon))}

	// Go's own trace has the position, or this test would prove nothing.
	func() {
		defer func() {
			_ = recover()
			if !strings.Contains(string(debug.Stack()), secrets[2]) {
				t.Error("Go's stack trace doesn't hold the position any more")
			}
		}()
		_ = new(places).find(lat, lon)
	}()

	err := Catch(func() error { return new(places).find(lat, lon) })
	if err == nil {
		t.Fatal("the crash is lost")
	}
	for _, s := range secrets {
		if strings.Contains(err.Error(), s) {
			t.Errorf("the error holds %s: %v", s, err)
		}
	}
	if !strings.Contains(err.Error(), "places).find ") || !strings.Contains(err.Error(), "crash_test.go:") {
		t.Errorf("the error doesn't tell where it was: %v", err)
	}
}

func TestCatchPassesErrorsOn(t *testing.T) {
	want := errors.New("no such stop")
	if err := Catch(func() error { return want }); err != want {
		t.Errorf("err = %v", err)
	}
	if err := Catch(func() error { return nil }); err != nil {
		t.Errorf("err = %v", err)
	}
}
