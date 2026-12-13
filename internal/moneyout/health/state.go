package health

import (
	"time"

	"fintech-ledger-playground/internal/moneyout/routing"
)

// State is a route's health (T§5.3), shared by every instance through
// route_health (O2.2). Routing reads drains from it (route_drained) and
// skips degraded and down routes while a better one remains (health_gate,
// O5.1).
type State string

const (
	Healthy  State = "healthy"
	Degraded State = "degraded"
	Down     State = "down"
)

// Thresholds are T§5.3's: the TRD's starting values (DefaultThresholds),
// with routing.yaml version 2's health section over them (ThresholdsFrom).
type Thresholds struct {
	Window        time.Duration // MOM_HEALTH_WINDOW: the period the stats cover
	MinCalls      int64         // fewer calls than this in the window: no change of state
	SuccessBelow  float64       // degraded when the success rate is below this
	UnknownAbove  float64       // or the UNKNOWN rate above this
	LatencyAbove  time.Duration // or the first answer's p95 above this
	RecoverMargin float64       // back to healthy only when success ≥ SuccessBelow + this, …
	// Quarantine is how long a late event keeps its route degraded
	// (health.late_event_quarantine, O5.1).
	Quarantine time.Duration
}

// Recovery also needs the UNKNOWN rate at most UnknownAbove × unknownRecover,
// the p95 at most LatencyAbove × latencyRecover, and a full Window spent
// degraded: a route that just recovered doesn't flap (T§5.3's hysteresis).
const (
	unknownRecover = 0.5
	latencyRecover = 0.8
)

var DefaultThresholds = Thresholds{Window: 5 * time.Minute, MinCalls: 20, SuccessBelow: 0.97, UnknownAbove: 0.01,
	LatencyAbove: 8 * time.Second, RecoverMargin: 0.01, Quarantine: 30 * time.Minute}

// Inputs are what a route's next state is decided from.
type Inputs struct {
	Stats       Stats // over the window
	BreakerOpen bool
	Drained     bool // an operator drained it (route drain)
	Maintenance bool // its bank is in a declared maintenance window
	// Bank is the worst state its bank middleware's other routes show on
	// evidence (O5.1): degraded on their own numbers with at least
	// min_calls, or down by an open breaker; "" or healthy for none. A
	// route with fewer than min_calls takes it (bank_degraded, bank_down).
	Bank State
}

// Reasons of the states the bank's signal and a late event set (O5.1).
const (
	ReasonLateEvent    = "late_event"
	ReasonBankDegraded = "bank_degraded"
	ReasonBankDown     = "bank_down"
	// ReasonNoRecentCalls: a route degraded by its numbers that then had too
	// few calls in a full window to judge goes back to healthy (O6.2). The
	// health gate keeps traffic off a degraded route while a healthy one
	// remains, and exploration only picks healthy ones, so without this it
	// stayed degraded for good. Back to healthy, it is on the recovery ramp
	// (a small share first), so its new numbers decide again.
	ReasonNoRecentCalls = "no_recent_calls"
)

func bankReason(r string) bool { return r == ReasonBankDegraded || r == ReasonBankDown }

// NextState is a route's state given its previous one (held since since),
// its stats over the window and its breaker, and why ("" when unchanged).
func NextState(prev State, since time.Time, s Stats, breakerOpen bool, th Thresholds, now time.Time) (State, string) {
	return Next(prev, "", since, Inputs{Stats: s, BreakerOpen: breakerOpen}, th, now)
}

// Next is NextState with every input (T§5.3): a drained route, one in its
// bank's maintenance window, or one whose breaker is open is down; else the
// numbers decide, with hysteresis. prevReason is why it entered prev; it
// names what ended when a route comes back up (undrained,
// maintenance_ended, breaker_closed).
func Next(prev State, prevReason string, since time.Time, in Inputs, th Thresholds, now time.Time) (State, string) {
	down := ""
	switch {
	case in.Drained:
		down = "drained"
	case in.Maintenance:
		down = "maintenance"
	case in.BreakerOpen:
		down = "breaker_open"
	}
	if down != "" {
		if prev == Down {
			return Down, ""
		}
		return Down, down
	}
	s := in.Stats
	if prev == Degraded && prevReason == ReasonLateEvent { // quarantined (O5.1)
		if now.Sub(since) < th.Quarantine {
			return Degraded, ""
		}
		if s.Calls < th.MinCalls {
			return Healthy, "quarantine_ended"
		}
	}
	orig := prev
	wasDown := prev == Down
	up := "breaker_closed"
	switch prevReason {
	case "drained":
		up = "undrained"
	case "maintenance":
		up = "maintenance_ended"
	case ReasonBankDegraded, ReasonBankDown:
		up = "bank_recovered"
	}
	if wasDown {
		prev = Healthy // what kept it down ended: judge the numbers afresh
	}
	if s.Calls < th.MinCalls {
		switch in.Bank {
		case Degraded, Down: // too few calls to judge: its bank's other routes speak for it
			if orig == in.Bank {
				return orig, ""
			}
			why := ReasonBankDegraded
			if in.Bank == Down {
				why = ReasonBankDown
			}
			return in.Bank, why
		}
		if bankReason(prevReason) {
			return Healthy, "bank_recovered"
		}
		if wasDown {
			return Healthy, up
		}
		if prev == Degraded && now.Sub(since) >= th.Window {
			return Healthy, ReasonNoRecentCalls
		}
		return prev, ""
	}
	breach := func(success, unknown float64, latency time.Duration) string {
		switch {
		case s.SuccessRate != nil && *s.SuccessRate < success:
			return "low_success"
		case s.UnknownRate != nil && *s.UnknownRate > unknown:
			return "high_unknown"
		case s.FirstAnswers > 0 && s.FirstAnswerP95 > latency:
			return "high_latency"
		}
		return ""
	}
	if prev == Healthy {
		if why := breach(th.SuccessBelow, th.UnknownAbove, th.LatencyAbove); why != "" {
			return Degraded, why
		}
		if wasDown {
			return Healthy, up
		}
		return Healthy, ""
	}
	if now.Sub(since) < th.Window {
		return Degraded, ""
	}
	if breach(th.SuccessBelow+th.RecoverMargin, th.UnknownAbove*unknownRecover,
		time.Duration(float64(th.LatencyAbove)*latencyRecover)) != "" {
		return Degraded, ""
	}
	return Healthy, "recovered"
}

// ThresholdsFrom is base with routing.yaml's health section (version 2)
// over it; nil keeps base.
func ThresholdsFrom(base Thresholds, h *routing.HealthConfig) Thresholds {
	if h == nil {
		return base
	}
	if h.Window > 0 {
		base.Window = h.Window
	}
	if h.MinCalls > 0 {
		base.MinCalls = h.MinCalls
	}
	if h.Degraded.SuccessBelow > 0 {
		base.SuccessBelow = h.Degraded.SuccessBelow
	}
	if h.Degraded.UnknownAbove != nil {
		base.UnknownAbove = *h.Degraded.UnknownAbove
	}
	if h.Degraded.LatencyAbove > 0 {
		base.LatencyAbove = h.Degraded.LatencyAbove
	}
	if h.RecoverMargin != nil {
		base.RecoverMargin = *h.RecoverMargin
	}
	if h.LateEventQuarantine > 0 {
		base.Quarantine = h.LateEventQuarantine
	}
	return base
}
