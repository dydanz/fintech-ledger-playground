package routing

import (
	"slices"
	"time"
)

// RuleDistribution names the decisions of the distribution step (T§8.1,
// §9.6, O5.6): after the order, before the decision is stored.
const RuleDistribution = "distribution"

// The distribution step's reasons, on the route it moved.
const (
	ReasonMaxShare     = "max_share"     // the first route carries more than max_share: moved behind a healthy one
	ReasonRecoveryRamp = "recovery_ramp" // the first route is back from degraded or down, still on its ramp: moved behind a healthy one
	ReasonExploration  = "exploration"   // a healthy route that wasn't first: moved to the front
)

// defaultHealthWindow is health.DefaultThresholds' window: one step of the
// recovery ramp when routing.yaml's health section doesn't set it.
const defaultHealthWindow = 5 * time.Minute

// distribute spreads transfers over the ordered routes (T§9.6), at most one
// change per decision, in this order:
//
//  1. recovery ramp: a first route that came back to healthy less than
//     len(recovery_ramp) health windows ago stays first for only the
//     step's share of its transfers;
//  2. max_share: a first route that carried more than max_share of the
//     window's calls among the decision's candidates (once they add up to
//     min_calls) stays first for only max_share² / share of its transfers
//     (under max_share), so its share comes back down; under max_share it
//     keeps them all, so the share settles at about max_share (keeping
//     max_share / share would settle at √max_share: the share it measures
//     is the one it makes);
//  3. exploration: exploration of the transfers go to a healthy route that
//     isn't first, picked evenly.
//
// A demoted route moves behind the best healthy route after it, which takes
// its place; the rest keep their order. Only healthy routes are promoted:
// never a degraded or down one (they are only left when no healthy route
// is). Every draw comes from the transfer id (FNV, as the tie-break), so a
// replay makes the same decision. Nothing changes without a distribution
// section, without a health view, at a failover (the best route at the
// time, T§8.4), or when a client policy or a routing hint applies to the
// transfer (never against a client policy).
func (c *Chain) distribute(req Request, scored []ranked) ([]ranked, []Decision) {
	d := c.cfg.Distribution
	if d == nil || c.health == nil || len(scored) < 2 || len(req.Exclude) > 0 || len(req.policies) > 0 || req.Hint != "" {
		return scored, nil
	}
	_, class := c.cfg.ClassOf(req)
	hs := make([]RouteHealth, len(scored))
	for i, r := range scored {
		hs[i] = c.health.RouteHealth(r.cand.BankMiddleware, r.cand.Rail, class.TargetP95)
	}
	healthy := func(i int) bool { return stateRank[hs[i].State] == 0 }
	// next is the best healthy route after the first, else -1.
	next := -1
	for i := 1; i < len(scored); i++ {
		if healthy(i) {
			next = i
			break
		}
	}
	if next < 0 {
		return scored, nil
	}
	moved := func(to int, reason string, who Candidate) ([]ranked, []Decision) {
		out := slices.Clone(scored)
		r := out[to]
		copy(out[1:to+1], out[0:to])
		out[0] = r
		return out, []Decision{{BankMiddleware: who.BankMiddleware, Rail: who.Rail, Rule: RuleDistribution, Kept: true, Reason: reason}}
	}
	first := scored[0].cand
	if keep, ok := c.ramp(req.Now, hs[0]); ok && draw(req.TransferID, ReasonRecoveryRamp) >= keep {
		return moved(next, ReasonRecoveryRamp, first)
	}
	if d.MaxShare > 0 && d.MaxShare < 1 && healthy(0) {
		var total int64
		for _, h := range hs {
			total += h.Calls
		}
		if total > 0 && total >= c.cfg.minCalls() {
			if share := float64(hs[0].Calls) / float64(total); share >= d.MaxShare && draw(req.TransferID, ReasonMaxShare) >= d.MaxShare*d.MaxShare/share {
				return moved(next, ReasonMaxShare, first)
			}
		}
	}
	if d.Exploration > 0 && healthy(0) && draw(req.TransferID, ReasonExploration) < d.Exploration {
		var others []int
		for i := 1; i < len(scored); i++ {
			if healthy(i) {
				others = append(others, i)
			}
		}
		pick := others[int(draw(req.TransferID, "exploration_pick")*float64(len(others)))%len(others)]
		return moved(pick, ReasonExploration, scored[pick].cand)
	}
	return scored, nil
}

// ramp is the share of its transfers a route back from degraded or down
// keeps now, and whether it is still on its ramp.
func (c *Chain) ramp(now time.Time, h RouteHealth) (float64, bool) {
	steps := c.cfg.Distribution.RecoveryRamp
	if len(steps) == 0 || !h.Recovered || h.Since.IsZero() || stateRank[h.State] != 0 {
		return 0, false
	}
	window := defaultHealthWindow
	if c.cfg.Health != nil && c.cfg.Health.Window > 0 {
		window = c.cfg.Health.Window
	}
	age := now.Sub(h.Since)
	if age < 0 {
		age = 0
	}
	step := int(age / window)
	if step >= len(steps) {
		return 0, false
	}
	return steps[step], true
}

// draw is a number in [0, 1) from the transfer id and a salt: the same
// transfer always draws the same, different salts draw independently.
func draw(transferID, salt string) float64 {
	return float64(tieBreak(transferID, Candidate{BankMiddleware: salt})>>11) / (1 << 53)
}
