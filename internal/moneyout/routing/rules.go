package routing

import (
	"context"
	"slices"
	"time"
)

// The filters of T§6.4 (orchestrator T§8.2).
func init() {
	RegisterDep("breaker_open", func(_ *Config, d Deps) (Filter, error) { return breakerRule{d.Breakers}, nil })
	Register("bmw_enabled", func(c *Config) (Filter, error) { return enabledRule{c}, nil })
	Register("rail_capability", func(c *Config) (Filter, error) { return capabilityRule{c}, nil })
	Register("amount_rail_limits", func(c *Config) (Filter, error) { return limitsRule{c}, nil })
	Register(RuleWindow, func(c *Config) (Filter, error) { return windowRule{c}, nil })
}

// enabledRule is the kill switch: a disabled bank middleware gets nothing.
type enabledRule struct{ cfg *Config }

func (enabledRule) Name() string { return "bmw_enabled" }

func (r enabledRule) Apply(_ context.Context, _ Request, in []Candidate) ([]Candidate, []Decision) {
	return filter(r.Name(), in, func(c Candidate) (bool, string) {
		return r.cfg.bmw(c.BankMiddleware).enabled(), "disabled"
	})
}

// capabilityRule keeps the rails each bank middleware supports. INTRABANK
// reaches only a beneficiary at the middleware's own bank.
type capabilityRule struct{ cfg *Config }

func (capabilityRule) Name() string { return "rail_capability" }

func (r capabilityRule) Apply(_ context.Context, req Request, in []Candidate) ([]Candidate, []Decision) {
	return filter(r.Name(), in, func(c Candidate) (bool, string) {
		b := r.cfg.bmw(c.BankMiddleware)
		switch {
		case !slices.Contains(b.Rails, c.Rail):
			return false, "rail_not_supported"
		case c.Rail == RailIntrabank && b.HomeBank != req.BankCode:
			return false, "intrabank_other_bank"
		}
		return true, ""
	})
}

// limitsRule applies each rail's amount limits, in the configured currency's
// minor units. Both bounds are inclusive.
type limitsRule struct{ cfg *Config }

func (limitsRule) Name() string { return "amount_rail_limits" }

func (r limitsRule) Apply(_ context.Context, req Request, in []Candidate) ([]Candidate, []Decision) {
	return filter(r.Name(), in, func(c Candidate) (bool, string) {
		if req.Currency != r.cfg.Currency {
			return false, "currency_unsupported"
		}
		l := r.cfg.Limits[c.Rail]
		switch {
		case l.Min > 0 && req.Amount < l.Min:
			return false, "below_rail_min"
		case l.Max > 0 && req.Amount > l.Max:
			return false, "above_rail_max"
		}
		return true, ""
	})
}

var wib = time.FixedZone("WIB", 7*60*60)

// windowRule applies each rail's operating window in WIB: open inclusive,
// close exclusive, weekends closed when weekdays_only.
type windowRule struct{ cfg *Config }

func (windowRule) Name() string { return RuleWindow }

func (r windowRule) Apply(_ context.Context, req Request, in []Candidate) ([]Candidate, []Decision) {
	return filter(r.Name(), in, func(c Candidate) (bool, string) {
		if !r.cfg.RailOpen(c.Rail, req.Now) {
			return false, "outside_window"
		}
		return true, ""
	})
}

// RailOpen says whether rail's window holds t; a rail without one is
// always open.
func (c *Config) RailOpen(rail string, t time.Time) bool {
	w, ok := c.Windows[rail]
	if !ok {
		return true
	}
	t = t.In(wib)
	minute := t.Hour()*60 + t.Minute()
	weekend := t.Weekday() == time.Saturday || t.Weekday() == time.Sunday
	return !(w.WeekdaysOnly && weekend) && minute >= w.open && minute < w.close
}

// reopenHorizon bounds Reopens's search: a route closed for longer is
// treated as not reopening.
const reopenHorizon = 8 * 24 * time.Hour

// Reopens is the first time from now when the route is out of both its
// rail's window and its bank's maintenance (orchestrator O5.5): now when
// it's open, else the start of the first open minute within
// reopenHorizon; zero when none.
func (c *Config) Reopens(cand Candidate, now time.Time) time.Time {
	open := func(t time.Time) bool { return c.RailOpen(cand.Rail, t) && !c.InMaintenance(cand.BankMiddleware, t) }
	if open(now) {
		return now
	}
	for t := now.Truncate(time.Minute).Add(time.Minute); t.Sub(now) <= reopenHorizon; t = t.Add(time.Minute) {
		if open(t) {
			return t
		}
	}
	return time.Time{}
}

// breakerRule skips a candidate whose breaker is open (P§3.3), as last
// seen: the dispatcher checks again, authoritatively, before each attempt.
type breakerRule struct{ view BreakerView }

func (breakerRule) Name() string { return "breaker_open" }

func (r breakerRule) Apply(_ context.Context, _ Request, in []Candidate) ([]Candidate, []Decision) {
	return filter(r.Name(), in, func(c Candidate) (bool, string) {
		return r.view == nil || !r.view.Open(c.BankMiddleware, c.Rail), "breaker_open"
	})
}
