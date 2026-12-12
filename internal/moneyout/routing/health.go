package routing

import "context"

// RuleHealthGate is the filter that keeps routing off routes that are
// getting worse before their breaker opens (orchestrator O5.1, T§5.3, §6.2).
const RuleHealthGate = "health_gate"

func init() {
	RegisterDep(RuleHealthGate, func(c *Config, d Deps) (Filter, error) { return healthGate{c, d.Health}, nil })
}

// healthGate drops, in two steps, routes that are worse than another
// candidate, never the last ones (T§8.2: being late on a degraded route is
// better than failing on no route):
//
//  1. by state: a down route (its bank's signal, bank_down) while one that
//     isn't down remains, then a degraded one while a healthy one remains;
//  2. by risk: a route whose risk is above the class's max_risk while one
//     at or under it remains.
//
// Drained routes, open breakers and maintenance have their own filters; the
// states those set are dropped there first.
type healthGate struct {
	cfg  *Config
	view HealthView
}

func (healthGate) Name() string { return RuleHealthGate }

var stateRank = map[string]int{"healthy": 0, "": 0, "degraded": 1, "down": 2}

func (f healthGate) Apply(_ context.Context, req Request, in []Candidate) ([]Candidate, []Decision) {
	if f.view == nil || len(in) < 2 {
		return in, nil
	}
	_, sc := f.cfg.ClassOf(req)
	hs := make(map[Candidate]RouteHealth, len(in))
	best := 2
	for _, c := range in {
		h := f.view.RouteHealth(c.BankMiddleware, c.Rail, sc.TargetP95)
		hs[c] = h
		best = min(best, stateRank[h.State])
	}
	kept, ds := filter(RuleHealthGate, in, func(c Candidate) (bool, string) {
		return stateRank[hs[c].State] <= best, hs[c].State
	})
	if sc.MaxRisk <= 0 || len(kept) < 2 {
		return kept, ds
	}
	under := false
	for _, c := range kept {
		if f.cfg.Risk(c.BankMiddleware, hs[c]) <= sc.MaxRisk {
			under = true
			break
		}
	}
	if !under {
		return kept, ds
	}
	kept, more := filter(RuleHealthGate, kept, func(c Candidate) (bool, string) {
		return f.cfg.Risk(c.BankMiddleware, hs[c]) <= sc.MaxRisk, "above_max_risk"
	})
	return kept, append(ds, more...)
}
