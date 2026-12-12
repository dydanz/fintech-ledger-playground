package routing

import (
	"context"
	"time"
)

// RuleSLAFeasible is the filter that keeps routing off routes that can't
// finish before the transfer's deadline (orchestrator O5.2, T§8.2, §9.2).
const RuleSLAFeasible = "sla_feasible"

func init() {
	RegisterDep(RuleSLAFeasible, func(c *Config, d Deps) (Filter, error) { return slaFeasible{c, d.Health}, nil })
}

// ExpectedFinal is how long a route takes from dispatch to a final status
// (O5.2): its measured p95 once the window has min_calls finals, else its
// bank middleware's declared p95_final. ok is false when neither is known.
func (c *Config) ExpectedFinal(bankMiddleware string, h RouteHealth) (d time.Duration, ok bool) {
	if h.Finals >= c.minCalls() && h.FinalP95 > 0 {
		return h.FinalP95, true
	}
	if s := c.bmw(bankMiddleware).DeclaredSLA; s != nil && s.P95Final > 0 {
		return s.P95Final, true
	}
	return 0, false
}

// fits says whether an attempt on c started at req.Now can be final by
// req.Deadline, judged by the route's expected time to final. A request
// without a deadline, or a route whose time isn't known, fits.
func fits(cfg *Config, view HealthView, req Request, c Candidate) bool {
	if req.Deadline.IsZero() {
		return true
	}
	_, sc := cfg.ClassOf(req)
	var h RouteHealth
	if view != nil {
		h = view.RouteHealth(c.BankMiddleware, c.Rail, sc.TargetP95)
	}
	d, ok := cfg.ExpectedFinal(c.BankMiddleware, h)
	return !ok || !req.Now.Add(d).After(req.Deadline)
}

// Fits is fits with the chain's health view: the dispatcher's time budget
// asks it before a same-node retry or a failover (O5.2).
func (c *Chain) Fits(req Request, cand Candidate) bool { return fits(c.cfg, c.health, req, cand) }

// slaFeasible drops the routes that can't finish by the transfer's
// deadline while one that can remains (T§8.2: being late is better than
// failing on no route). Engine v2 only; a request without a deadline passes.
type slaFeasible struct {
	cfg  *Config
	view HealthView
}

func (slaFeasible) Name() string { return RuleSLAFeasible }

func (f slaFeasible) Apply(_ context.Context, req Request, in []Candidate) ([]Candidate, []Decision) {
	if req.Deadline.IsZero() || len(in) < 2 {
		return in, nil
	}
	ok := make(map[Candidate]bool, len(in))
	some := false
	for _, c := range in {
		ok[c] = fits(f.cfg, f.view, req, c)
		some = some || ok[c]
	}
	if !some {
		return in, nil
	}
	return filter(RuleSLAFeasible, in, func(c Candidate) (bool, string) { return ok[c], "past_deadline" })
}
