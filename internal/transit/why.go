package transit

import "errors"

// Why tells why a question got no result, for the log. It is one of a few fixed
// words, so it can't hold what was asked: no stop, line, place or time.
type Why string

const (
	WhyNoStop      Why = "no_stop"       // no stop has this name or ID
	WhyNoStopNear  Why = "no_stop_near"  // no stop around the position
	WhyNoDeparture Why = "no_departure"  // nothing leaves in the period
	WhyCancelled   Why = "all_cancelled" // everything that would leave is cancelled
	WhyNoTrip      Why = "no_trip"       // the planner found no way
	WhyTooClose    Why = "too_close"     // the two ends are the same, or a short walk apart
	WhyOutside     Why = "outside_area"  // an end of the trip is outside the planner's area
	WhyPast        Why = "time_passed"
	WhyBadInput    Why = "bad_input" // anything else that the caller got wrong
)

// WhyNot returns why an error is the answer, if it is an InputError.
func WhyNot(err error) Why {
	var e *InputError
	if errors.As(err, &e) {
		return e.why
	}
	return ""
}

// WhyEmpty returns why the answer has no stop, or nothing if it has one.
func (r *StopsResult) WhyEmpty() Why { return r.why }

// WhyEmpty returns why the answer has no departure, or nothing if it has one.
func (r *DeparturesResult) WhyEmpty() Why { return r.why }

// WhyEmpty returns why the answer has no trip, or nothing if it has one.
func (r *TripsResult) WhyEmpty() Why { return r.why }
