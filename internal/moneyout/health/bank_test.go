package health

import "testing"

// O5.1: what counts as evidence about a bank. An open breaker makes it down
// whatever comes after; a route degraded on its own numbers, with min_calls,
// makes it degraded; a route under min_calls, or one whose state came from
// the bank's signal or a late event, says nothing about the bank.
func TestBankSignalEvidence(t *testing.T) {
	type tent struct {
		st       State
		why      string
		open     bool
		observed bool
	}
	cases := map[string]struct {
		routes map[Route]tent
		want   State
	}{
		"own numbers":       {map[Route]tent{{"a", "BIFAST"}: {Degraded, "high_latency", false, true}}, Degraded},
		"too few calls":     {map[Route]tent{{"a", "BIFAST"}: {Degraded, "high_latency", false, false}}, ""},
		"healthy":           {map[Route]tent{{"a", "BIFAST"}: {Healthy, "", false, true}}, ""},
		"breaker open":      {map[Route]tent{{"a", "BIFAST"}: {Down, "breaker_open", true, false}}, Down},
		"its own echo":      {map[Route]tent{{"a", "RTOL"}: {Degraded, ReasonBankDegraded, false, true}}, ""},
		"a late event":      {map[Route]tent{{"a", "RTOL"}: {Degraded, ReasonLateEvent, false, true}}, ""},
		"drained isn't bad": {map[Route]tent{{"a", "RTOL"}: {Down, "drained", false, true}}, ""},
		"down wins": {map[Route]tent{
			{"a", "BIFAST"}: {Down, "breaker_open", true, false},
			{"a", "RTOL"}:   {Degraded, "low_success", false, true},
		}, Down},
	}
	for name, tc := range cases {
		for _, order := range [][]Route{{{"a", "BIFAST"}, {"a", "RTOL"}}, {{"a", "RTOL"}, {"a", "BIFAST"}}} {
			var routes []Route
			for _, r := range order {
				if _, ok := tc.routes[r]; ok {
					routes = append(routes, r)
				}
			}
			got := bankSignal(routes, func(r Route) (State, string, Inputs, bool) {
				x := tc.routes[r]
				return x.st, x.why, Inputs{BreakerOpen: x.open}, x.observed
			})
			if got["a"] != tc.want {
				t.Errorf("%s %v: bank a %q, want %q", name, order, got["a"], tc.want)
			}
		}
	}
}
