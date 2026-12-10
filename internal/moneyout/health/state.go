package health

import "time"

// State is a route's health (T§5.3). In O1 it is computed and shown, not
// acted on: routing still follows the breakers alone.
type State string

const (
	Healthy  State = "healthy"
	Degraded State = "degraded"
	Down     State = "down"
)

// Thresholds are T§5.3's, with the TRD's starting values (DefaultThresholds)
// until routing.yaml version 2 makes them configurable (O2.2).
type Thresholds struct {
	Window        time.Duration // MOM_HEALTH_WINDOW: the period the stats cover
	MinCalls      int64         // fewer calls than this in the window: no change of state
	SuccessBelow  float64       // degraded when the success rate is below this
	UnknownAbove  float64       // or the UNKNOWN rate above this
	LatencyAbove  time.Duration // or the first answer's p95 above this
	RecoverMargin float64       // back to healthy only when success ≥ SuccessBelow + this, …
}

// Recovery also needs the UNKNOWN rate at most UnknownAbove × unknownRecover,
// the p95 at most LatencyAbove × latencyRecover, and a full Window spent
// degraded: a route that just recovered doesn't flap (T§5.3's hysteresis).
const (
	unknownRecover = 0.5
	latencyRecover = 0.8
)

var DefaultThresholds = Thresholds{Window: 5 * time.Minute, MinCalls: 20, SuccessBelow: 0.97, UnknownAbove: 0.01,
	LatencyAbove: 8 * time.Second, RecoverMargin: 0.01}

// NextState is a route's state given its previous one (held since since),
// its stats over the window and its breaker, and why ("" when unchanged).
func NextState(prev State, since time.Time, s Stats, breakerOpen bool, th Thresholds, now time.Time) (State, string) {
	if breakerOpen {
		return Down, "breaker_open"
	}
	wasDown := prev == Down
	if wasDown {
		prev = Healthy // the breaker closed: judge the numbers afresh
	}
	if s.Calls < th.MinCalls {
		if wasDown {
			return Healthy, "breaker_closed"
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
			return Healthy, "breaker_closed"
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
