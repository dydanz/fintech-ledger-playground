package routing

import (
	"context"
	"time"
)

// The scorers of T§8.3.
func init() {
	RegisterScorer("home_bank", func(c *Config, _ Deps) (Scorer, error) { return homeBankScorer{c, "home_bank"}, nil })
	// preference is 1 for a preferred route: one a client's soft pin or
	// prefer names (O4.2), the bank middleware a one-off hint names (O4.4),
	// else the home bank.
	RegisterScorer("preference", func(c *Config, _ Deps) (Scorer, error) { return homeBankScorer{c, "preference"}, nil })
	RegisterScorer("risk", func(c *Config, d Deps) (Scorer, error) { return riskScorer{c, d.Health}, nil })
	RegisterScorer("speed", func(c *Config, d Deps) (Scorer, error) { return speedScorer{c, d.Health}, nil })
	RegisterScorer("cost", func(c *Config, d Deps) (Scorer, error) { return costScorer{c, d.Health, d.Usage}, nil })
}

// The priors when routing.yaml doesn't say (T§5.4): the declared SLA is
// worth DefaultPriorWeight calls, and a bank that declares none is assumed
// to promise DefaultAvailability percent.
const (
	DefaultPriorWeight  = 50
	DefaultAvailability = 99.0
	defaultMinCalls     = 20
)

// Risk is the estimated probability that a new attempt on the route doesn't
// reach a final status within the class target (T§5.4): a Beta estimate
// whose prior, from the bank middleware's declared availability, is worth
// prior_weight calls, so a route with few calls is neither trusted nor
// condemned on two data points.
//
//	risk = (bad + α) / (calls + α + β),  α + β = prior_weight,  α = prior_weight × (1 − availability)
func (c *Config) Risk(bankMiddleware string, h RouteHealth) float64 {
	w, avail := float64(DefaultPriorWeight), DefaultAvailability
	if c.Health != nil && c.Health.PriorWeight > 0 {
		w = c.Health.PriorWeight
	}
	if d := c.bmw(bankMiddleware).DeclaredSLA; d != nil {
		avail = d.Availability
	}
	alpha := w * (1 - avail/100)
	bad, calls := float64(h.Bad), float64(h.Calls)
	if bad > calls {
		bad = calls
	}
	return (bad + alpha) / (calls + w)
}

func (c *Config) minCalls() int64 {
	if c.Health != nil && c.Health.MinCalls > 0 {
		return c.Health.MinCalls
	}
	return defaultMinCalls
}

// riskScorer is 1 − risk (T§8.3).
type riskScorer struct {
	cfg  *Config
	view HealthView
}

func (riskScorer) Name() string { return "risk" }

func (s riskScorer) Score(_ context.Context, req Request, c Candidate) (Component, string) {
	var h RouteHealth
	if s.view != nil {
		_, sc := s.cfg.ClassOf(req)
		h = s.view.RouteHealth(c.BankMiddleware, c.Rail, sc.TargetP95)
	}
	if h.Calls == 0 {
		return Component(1 - s.cfg.Risk(c.BankMiddleware, h)), "prior_only"
	}
	return Component(1 - s.cfg.Risk(c.BankMiddleware, h)), ""
}

// speedScorer is 1 − min(1, p95_final / class target) (T§8.3). The p95 is
// measured once the window has min_calls finals; before that it is the
// bank middleware's declared p95_final, and without one the class target
// (component 0: unknown isn't fast).
type speedScorer struct {
	cfg  *Config
	view HealthView
}

func (speedScorer) Name() string { return "speed" }

func (s speedScorer) Score(_ context.Context, req Request, c Candidate) (Component, string) {
	_, sc := s.cfg.ClassOf(req)
	if sc.TargetP95 <= 0 {
		return 0, "no_target"
	}
	var h RouteHealth
	if s.view != nil {
		h = s.view.RouteHealth(c.BankMiddleware, c.Rail, sc.TargetP95)
	}
	p95, reason := h.FinalP95, ""
	if h.Finals < s.cfg.minCalls() {
		p95, reason = sc.TargetP95, "no_data"
		if d := s.cfg.bmw(c.BankMiddleware).DeclaredSLA; d != nil && d.P95Final > 0 {
			p95, reason = d.P95Final, "declared_sla"
		}
	}
	return Component(1 - min(1, float64(p95)/float64(sc.TargetP95))), reason
}

// homeBankScorer prefers the bank middleware whose own bank is the
// beneficiary's: 1 for its candidates, 0 for the others. It was routing
// v1's intrabank_preference rule, which moved those candidates to the
// front keeping every candidate and their order; with weight 1 and no other
// scorer, the stable ordering gives exactly that (T§8.2).
type homeBankScorer struct {
	cfg  *Config
	name string
}

func (s homeBankScorer) Name() string { return s.name }

func (s homeBankScorer) Score(_ context.Context, req Request, c Candidate) (Component, string) {
	if s.name == "preference" { // the engine v2's: client policies first (O4.2), then the home bank
		if comp, reason := policyPreference(req, c); comp > 0 {
			return comp, reason
		}
		if req.Hint != "" && c.BankMiddleware == req.Hint { // a one-off hint (O4.4): soft, after the policies
			return 1, "hint"
		}
	}
	if b := s.cfg.bmw(c.BankMiddleware); b.HomeBank != "" && b.HomeBank == req.BankCode {
		return 1, "home_bank_preferred"
	}
	return 0, ""
}

// costScorer is T§8.3's cost component: 1 − (cost − min) / (max − min) over
// the candidates of one decision, 1 for each when they cost the same. Cost
// comes after quality (T§6.2): a route whose risk is above the class's
// max_risk gets 0 and doesn't count towards min and max, unless every
// route is above it (the gate never empties the field). A route without
// pricing gets 0 (reason unpriced) when others are priced.
type costScorer struct {
	cfg   *Config
	view  HealthView
	usage UsageView
}

func (costScorer) Name() string { return "cost" }

// Score is the component of c on its own: 1 if it is priced.
func (s costScorer) Score(ctx context.Context, req Request, c Candidate) (Component, string) {
	comps, reasons := s.ScoreSet(ctx, req, []Candidate{c})
	return comps[0], reasons[0]
}

func (s costScorer) ScoreSet(_ context.Context, req Request, cands []Candidate) ([]Component, []string) {
	_, sc := s.cfg.ClassOf(req)
	comps, reasons := make([]Component, len(cands)), make([]string, len(cands))
	costs, priced, risky := make([]int64, len(cands)), make([]bool, len(cands)), make([]bool, len(cands))
	allRisky := true
	for i, c := range cands {
		costs[i], priced[i] = s.cfg.ExpectedCost(c.BankMiddleware, c.Rail, req.Amount, monthCount(s.usage, c, req.Now))
		if sc.MaxRisk > 0 {
			var h RouteHealth
			if s.view != nil {
				h = s.view.RouteHealth(c.BankMiddleware, c.Rail, sc.TargetP95)
			}
			risky[i] = s.cfg.Risk(c.BankMiddleware, h) > sc.MaxRisk
		}
		allRisky = allRisky && risky[i]
	}
	lo, hi, any := int64(0), int64(0), false
	for i := range cands {
		if !priced[i] || (risky[i] && !allRisky) {
			continue
		}
		if !any || costs[i] < lo {
			lo = costs[i]
		}
		if !any || costs[i] > hi {
			hi = costs[i]
		}
		any = true
	}
	for i := range cands {
		switch {
		case !priced[i] && any:
			reasons[i] = "unpriced"
		case !priced[i]: // nothing eligible is priced: cost doesn't separate them
			comps[i], reasons[i] = 1, "unpriced"
		case risky[i] && !allRisky:
			reasons[i] = "above_max_risk"
		case hi == lo:
			comps[i] = 1
		default:
			comps[i] = Component(1 - float64(costs[i]-lo)/float64(hi-lo))
		}
	}
	return comps, reasons
}

func monthCount(u UsageView, c Candidate, at time.Time) int64 {
	if u == nil {
		return 0
	}
	return u.MonthCount(c.BankMiddleware, c.Rail, at)
}
