package health_test

import (
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/health"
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
