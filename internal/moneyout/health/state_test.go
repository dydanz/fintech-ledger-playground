package health_test

import (
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/routing"
)

func stats(success float64) health.Stats {
	calls := int64(1000)
	ok := int64(success * float64(calls))
	s := health.Stats{Calls: calls, Succeeded: ok, FailedCounted: calls - ok}
	s.Derive()
	return s
}

// A route alternating between 96.9 % and 97.1 % success (the threshold is
// 97 %) enters degraded once and stays there: it must be better than the
// threshold by recover_margin, for a full window, to come back (T§5.3).
func TestStateHysteresis(t *testing.T) {
	th := health.DefaultThresholds
	now := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	state, since := health.Healthy, now
	changes := 0
	for i := range 60 { // 10 minutes, every 10 s
		now = now.Add(10 * time.Second)
		s := stats(0.969)
		if i%2 == 1 {
			s = stats(0.971)
		}
		next, _ := health.NextState(state, since, s, false, th, now)
		if next != state {
			changes++
			state, since = next, now
		}
	}
	if state != health.Degraded || changes != 1 {
		t.Fatalf("state %s after %d changes, want degraded after 1", state, changes)
	}
	// Clearly better than the threshold + margin, but not yet for a window.
	next, _ := health.NextState(state, now.Add(-time.Minute), stats(0.995), false, th, now)
	if next != health.Degraded {
		t.Fatalf("recovered after 1 minute: %s", next)
	}
	if next, _ = health.NextState(state, now.Add(-th.Window), stats(0.995), false, th, now); next != health.Healthy {
		t.Fatalf("not recovered after a full window at 99.5 %%: %s", next)
	}
	// 97.5 % is above the threshold but inside the margin: still degraded.
	if next, _ = health.NextState(state, now.Add(-th.Window), stats(0.975), false, th, now); next != health.Degraded {
		t.Fatalf("recovered inside the margin: %s", next)
	}
}

func TestStateRules(t *testing.T) {
	th := health.DefaultThresholds
	now := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	long := now.Add(-time.Hour)
	if s, why := health.NextState(health.Healthy, long, stats(1), true, th, now); s != health.Down || why != "breaker_open" {
		t.Errorf("breaker open: %s %s", s, why)
	}
	if s, _ := health.NextState(health.Down, long, stats(1), false, th, now); s != health.Healthy {
		t.Errorf("breaker closed, healthy numbers: %s", s)
	}
	few := health.Stats{Calls: 5, FailedCounted: 5}
	few.Derive()
	if s, _ := health.NextState(health.Healthy, long, few, false, th, now); s != health.Healthy {
		t.Errorf("below min_calls: %s", s)
	}
	unk := health.Stats{Calls: 100, Succeeded: 100, Unknown: 2}
	unk.Derive()
	if s, why := health.NextState(health.Healthy, long, unk, false, th, now); s != health.Degraded || why != "high_unknown" {
		t.Errorf("2 %% unknown: %s %s", s, why)
	}
	slow := stats(1)
	slow.FirstAnswerP95, slow.FirstAnswers = 9*time.Second, 1000
	if s, why := health.NextState(health.Healthy, long, slow, false, th, now); s != health.Degraded || why != "high_latency" {
		t.Errorf("p95 9 s: %s %s", s, why)
	}
}

// T§5.3: drained, in maintenance or breaker open is down, in that order of
// reason; a route already down doesn't change again; coming back names what
// ended, and the numbers then decide.
func TestDownReasonsAndComingBack(t *testing.T) {
	th, now := health.DefaultThresholds, time.Now()
	good, bad := stats(0.999), stats(0.9)
	for _, w := range []struct {
		name       string
		prev       health.State
		prevReason string
		in         health.Inputs
		want       health.State
		why        string
	}{
		{"drained wins", health.Healthy, "", health.Inputs{Stats: good, Drained: true, Maintenance: true, BreakerOpen: true}, health.Down, "drained"},
		{"maintenance", health.Degraded, "low_success", health.Inputs{Stats: bad, Maintenance: true, BreakerOpen: true}, health.Down, "maintenance"},
		{"breaker", health.Healthy, "", health.Inputs{Stats: good, BreakerOpen: true}, health.Down, "breaker_open"},
		{"down stays down", health.Down, "breaker_open", health.Inputs{Stats: good, Drained: true}, health.Down, ""},
		{"undrained", health.Down, "drained", health.Inputs{Stats: good}, health.Healthy, "undrained"},
		{"maintenance ended", health.Down, "maintenance", health.Inputs{}, health.Healthy, "maintenance_ended"},
		{"breaker closed", health.Down, "breaker_open", health.Inputs{Stats: good}, health.Healthy, "breaker_closed"},
		{"undrained onto bad numbers", health.Down, "drained", health.Inputs{Stats: bad}, health.Degraded, "low_success"},
	} {
		got, why := health.Next(w.prev, w.prevReason, now.Add(-time.Hour), w.in, th, now)
		if got != w.want || why != w.why {
			t.Errorf("%s: %s %q, want %s %q", w.name, got, why, w.want, w.why)
		}
	}
}

// routing.yaml's health section goes over the defaults, field by field.
func TestThresholdsFrom(t *testing.T) {
	base := health.DefaultThresholds
	if health.ThresholdsFrom(base, nil) != base {
		t.Fatal("nil changed the thresholds")
	}
	zero, margin := 0.0, 0.02
	got := health.ThresholdsFrom(base, &routing.HealthConfig{Window: 10 * time.Minute, MinCalls: 5,
		Degraded: routing.Degraded{UnknownAbove: &zero, LatencyAbove: 3 * time.Second}, RecoverMargin: &margin})
	want := health.Thresholds{Window: 10 * time.Minute, MinCalls: 5, SuccessBelow: base.SuccessBelow, UnknownAbove: 0,
		LatencyAbove: 3 * time.Second, RecoverMargin: 0.02, Quarantine: base.Quarantine}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if q := health.ThresholdsFrom(base, &routing.HealthConfig{LateEventQuarantine: time.Hour}).Quarantine; q != time.Hour {
		t.Fatalf("late_event_quarantine: %s, want 1h", q)
	}
}

// O5.1: a route with fewer than min_calls takes its bank middleware's
// signal (bank_degraded, bank_down) and comes back with it
// (bank_recovered); one with enough calls is judged on its own numbers.
func TestBankSignalState(t *testing.T) {
	th := health.DefaultThresholds
	now := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	few := health.Stats{Calls: 3, Succeeded: 3}
	few.Derive()
	type step struct {
		prev   health.State
		reason string
		in     health.Inputs
		want   health.State
		why    string
	}
	for name, s := range map[string]step{
		"bank degraded":       {health.Healthy, "", health.Inputs{Stats: few, Bank: health.Degraded}, health.Degraded, "bank_degraded"},
		"bank down":           {health.Healthy, "", health.Inputs{Stats: few, Bank: health.Down}, health.Down, "bank_down"},
		"still degraded":      {health.Degraded, "bank_degraded", health.Inputs{Stats: few, Bank: health.Degraded}, health.Degraded, ""},
		"still down":          {health.Down, "bank_down", health.Inputs{Stats: few, Bank: health.Down}, health.Down, ""},
		"down to degraded":    {health.Down, "bank_down", health.Inputs{Stats: few, Bank: health.Degraded}, health.Degraded, "bank_degraded"},
		"bank back":           {health.Degraded, "bank_degraded", health.Inputs{Stats: few}, health.Healthy, "bank_recovered"},
		"bank back from down": {health.Down, "bank_down", health.Inputs{Stats: few}, health.Healthy, "bank_recovered"},
		"own numbers decide":  {health.Healthy, "", health.Inputs{Stats: stats(0.999), Bank: health.Degraded}, health.Healthy, ""},
		"no bank signal":      {health.Healthy, "", health.Inputs{Stats: few}, health.Healthy, ""},
		"drained first":       {health.Healthy, "", health.Inputs{Stats: few, Bank: health.Degraded, Drained: true}, health.Down, "drained"},
	} {
		got, why := health.Next(s.prev, s.reason, now.Add(-time.Hour), s.in, th, now)
		if got != s.want || why != s.why {
			t.Errorf("%s: %s %q, want %s %q", name, got, why, s.want, s.why)
		}
	}
}

// O5.1: a late event's quarantine keeps the route degraded for
// late_event_quarantine whatever its numbers say, then the numbers decide
// (too few calls: back to healthy, quarantine_ended).
func TestQuarantineState(t *testing.T) {
	th := health.DefaultThresholds
	th.Quarantine = 30 * time.Minute
	now := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	few := health.Stats{Calls: 3, Succeeded: 3}
	few.Derive()
	for name, tc := range map[string]struct {
		age  time.Duration
		in   health.Inputs
		want health.State
		why  string
	}{
		"inside, good numbers": {10 * time.Minute, health.Inputs{Stats: stats(0.999)}, health.Degraded, ""},
		"inside, few calls":    {29 * time.Minute, health.Inputs{Stats: few}, health.Degraded, ""},
		"after, few calls":     {31 * time.Minute, health.Inputs{Stats: few}, health.Healthy, "quarantine_ended"},
		"after, good numbers":  {31 * time.Minute, health.Inputs{Stats: stats(0.999)}, health.Healthy, "recovered"},
		"after, bad numbers":   {31 * time.Minute, health.Inputs{Stats: stats(0.90)}, health.Degraded, ""},
		"breaker opens":        {10 * time.Minute, health.Inputs{Stats: few, BreakerOpen: true}, health.Down, "breaker_open"},
	} {
		got, why := health.Next(health.Degraded, "late_event", now.Add(-tc.age), tc.in, th, now)
		if got != tc.want || why != tc.why {
			t.Errorf("%s: %s %q, want %s %q", name, got, why, tc.want, tc.why)
		}
	}
}

// O6.2: a route degraded by its numbers gets no traffic while a healthy
// route remains (health_gate), so its window empties. With too few calls to
// judge it stays degraded until it has been so for a full window, then
// goes back to healthy (no_recent_calls), where the recovery ramp gives it
// a small share and its new numbers decide. Before, it stayed degraded for
// good (bank C, for the rest of the O6.2 run after its 10 min slow).
func TestDegradedWithoutCallsRecovers(t *testing.T) {
	th := health.DefaultThresholds
	now := time.Date(2026, 12, 13, 3, 0, 0, 0, time.UTC)
	none := health.Stats{}
	none.Derive()
	if s, why := health.Next(health.Degraded, "high_latency", now.Add(-time.Minute), health.Inputs{Stats: none}, th, now); s != health.Degraded || why != "" {
		t.Errorf("degraded a minute, no calls: %s %q, want degraded", s, why)
	}
	if s, why := health.Next(health.Degraded, "high_latency", now.Add(-th.Window), health.Inputs{Stats: none}, th, now); s != health.Healthy || why != health.ReasonNoRecentCalls {
		t.Errorf("degraded a window, no calls: %s %q, want healthy no_recent_calls", s, why)
	}
	few := health.Stats{Calls: th.MinCalls - 1, FailedCounted: th.MinCalls - 1}
	few.Derive()
	if s, _ := health.Next(health.Degraded, "low_success", now.Add(-th.Window), health.Inputs{Stats: few}, th, now); s != health.Healthy {
		t.Errorf("degraded a window, %d calls: %s, want healthy", few.Calls, s)
	}
	// Enough calls: the numbers decide, as before (still failing: degraded).
	if s, _ := health.Next(health.Degraded, "low_success", now.Add(-time.Hour), health.Inputs{Stats: stats(0.5)}, th, now); s != health.Degraded {
		t.Errorf("degraded, 50 %% success on 1000 calls: %s", s)
	}
	// Its bank's other routes still degraded: the bank signal holds it.
	if s, _ := health.Next(health.Degraded, health.ReasonBankDegraded, now.Add(-time.Hour), health.Inputs{Stats: none, Bank: health.Degraded}, th, now); s != health.Degraded {
		t.Errorf("bank degraded: %s", s)
	}
	// A healthy route with no calls stays healthy, with no change logged.
	if s, why := health.Next(health.Healthy, "", now.Add(-time.Hour), health.Inputs{Stats: none}, th, now); s != health.Healthy || why != "" {
		t.Errorf("healthy, no calls: %s %q", s, why)
	}
}
