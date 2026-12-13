// Package routing turns a transfer into an ordered list of candidates
// (bank_middleware, rail) (P§3.1, spec/money-out TRD §6.4; orchestrator
// TRD §8). The starting candidates are every configured rail, in the
// configured order (Q5), crossed with every bank middleware, in its order.
// Filters then drop candidates and say why; scorers give each survivor
// components in [0, 1]; the chain orders the survivors by the weighted sum
// of their components, then by a tie-break. Filters and scorers are classes
// registered by name and chosen in config/money-out/routing.yaml, which also
// holds every bank-specific value: MOM's code has none (P§8).
package routing

import (
	"cmp"
	"context"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"slices"
	"time"

	"fintech-ledger-playground/internal/moneyout/policy"
)

// Request is what routing knows about a transfer.
type Request struct {
	TransferID string
	Amount     int64 // minor units
	Currency   string
	BankCode   string // the beneficiary's bank
	Now        time.Time
	// ServiceClass is the class recorded at intake (O1.1). A version 2
	// config weighs the scorers by it; empty or unknown: the class the
	// config derives from the amount.
	ServiceClass string
	// Exclude are routes the chain must not return: at a failover in active
	// mode, the routes the transfer already tried (orchestrator O2.4). Each
	// is dropped first, as rule already_tried.
	Exclude []Candidate
	// ClientID is the transfer's client (origin.client_id, O1.1); "" for
	// none. The engine v2 applies that client's policies (orchestrator O4.2).
	ClientID string
	// Hint is the bank middleware the caller prefers for this transfer
	// (origin.routing_hint, orchestrator O4.4, T§7.3); "" for none. Soft:
	// the preference scorer reads it after the client's policies.
	Hint string
	// Deadline is when the transfer should be final (sla_deadline); zero
	// for none. The engine v2's sla_feasible filter and a hard pin's
	// deferral judge each route's expected time to final against it
	// (orchestrator O5.2).
	Deadline time.Time

	policies []policy.Policy // the client's policies that apply, set by the chain (matchPolicies)
}

// Candidate is one way to send the transfer.
type Candidate struct {
	BankMiddleware string `json:"bank_middleware"`
	Rail           string `json:"rail"`
}

// Decision explains one candidate: dropped by a rule, moved by one, or kept
// at a position (Rule "chain").
type Decision struct {
	BankMiddleware string `json:"bank_middleware"`
	Rail           string `json:"rail"`
	Rule           string `json:"rule"`
	Kept           bool   `json:"kept"`
	Reason         string `json:"reason"`
	// Policies are the client policies that made the decision (client_policy,
	// orchestrator O4.2), by id.
	Policies []string `json:"policies,omitempty"`
}

// Filter is one filtering step of the chain (orchestrator T§8.2). It
// returns the candidates it keeps, in order, and a Decision for each one it
// dropped. A filter never reorders: ordering is the scorers' job.
type Filter interface {
	Name() string
	Apply(ctx context.Context, req Request, in []Candidate) ([]Candidate, []Decision)
}

// Rule is the name Filter had before the orchestrator's engine v2.
//
// Deprecated: use Filter. Kept for one release (plan O2.1).
type Rule = Filter

// Component is one scorer's contribution to a candidate's score, in [0, 1].
// Scores order routes; they never touch money, so float64 is fine (T§8.1).
type Component float64

// Scorer gives a candidate one component of its score (T§8.3), and a short
// snake_case reason when the component says something worth recording
// (e.g. "home_bank_preferred"), else "".
type Scorer interface {
	Name() string
	Score(ctx context.Context, req Request, cand Candidate) (Component, string)
}

// SetScorer is a Scorer whose components depend on the other candidates
// of the same decision: the cost scorer's normalisation over min and max
// (T§8.3). The chain calls ScoreSet once per decision, with the candidates
// that survived the filters; Score scores one candidate alone.
type SetScorer interface {
	Scorer
	ScoreSet(ctx context.Context, req Request, cands []Candidate) ([]Component, []string)
}

// ReasonScoreOutOfRange replaces a scorer's reason when its component isn't
// a number in [0, 1]: the component counts as 0.
const ReasonScoreOutOfRange = "score_out_of_range"

// CandidateScore explains a kept candidate's place in a decision v2
// (T§8.3): its total, each scorer's component and reason, and the weights.
// Health, Risk, ExpectedCost and Policies are filled by the scorers and
// filters that know them (O2.2, O3.1, O4.2) and absent until then.
type CandidateScore struct {
	BankMiddleware string             `json:"bank_middleware"`
	Rail           string             `json:"rail"`
	Score          float64            `json:"score"`
	Components     map[string]float64 `json:"components"`
	Reasons        map[string]string  `json:"reasons,omitempty"`
	Weights        map[string]float64 `json:"weights"`
	Health         string             `json:"health,omitempty"`
	Risk           *float64           `json:"risk,omitempty"`
	ExpectedCost   *int64             `json:"expected_cost,omitempty"` // minor units
	Policies       []string           `json:"policies,omitempty"`
}

// Result is a routing decision, stored with the transfer (P§3.1). A
// decision v2 (Version 2) also has Scores, one per candidate in Candidates'
// order. A version 1 config makes a v1 decision, byte for byte as before
// the engine v2, so stored decisions and their readers don't change.
type Result struct {
	Version       int              `json:"version,omitempty"`
	ConfigVersion string           `json:"config_version"`
	Candidates    []Candidate      `json:"candidates"`
	Decisions     []Decision       `json:"decisions"`
	Scores        []CandidateScore `json:"scores,omitempty"`
	SnapshotAt    *time.Time       `json:"snapshot_at,omitempty"` // the health snapshot scored against (O2.2)
	RoutedAt      time.Time        `json:"routed_at"`
	// Pin is the hard pin the decision applied, if any (orchestrator O4.3).
	Pin *Pin `json:"pin,omitempty"`
	// Cutoff, only in a decision v2 with no route left, no hard pin and a
	// deferrable class (orchestrator O5.5, Q7): routes the transfer could
	// take are closed for now by a rail window or their bank's maintenance.
	Cutoff *Cutoff `json:"cutoff,omitempty"`
}

// Cutoff says whether a deferrable class's transfer with no route left
// waits for a closed route to open (O5.5) instead of failing at once.
type Cutoff struct {
	// Wait: a route dropped by rail_window or maintenance_window opens
	// again (within a week) early enough to finish by the transfer's
	// deadline, judged by its expected time to final from then (O5.2).
	Wait bool `json:"wait,omitempty"`
	// OpensAt is when the earliest such route opens.
	OpensAt *time.Time `json:"opens_at,omitempty"`
	// NoTime: a closed route opens again, but too late to finish by the
	// deadline, and none in time: it fails now.
	NoTime bool `json:"no_time,omitempty"`
}

// Pin is a hard pin a decision v2 applied (T§7.1): with no route left, it
// says whether the transfer may wait for a pinned route (on_unavailable
// defer, O4.3) and what it fails with if not.
type Pin struct {
	Policy        string `json:"policy"`
	OnUnavailable string `json:"on_unavailable"`
	// Wait, only with no route left: a route the pin names was dropped by a
	// filter whose answer changes with time or an operator (a rail window,
	// maintenance, a drain, an open breaker, the kill switch), so a pinned
	// route may come back. False when every pinned route can never take
	// this transfer (its rail, amount or class).
	Wait bool `json:"wait,omitempty"`
	// Reason, only with no route left: the result reason to fail with,
	// CUTOFF when a rail window dropped a pinned route, else
	// RAIL_UNAVAILABLE.
	Reason string `json:"reason,omitempty"`
	// NoTime, only with no route left: a pinned route may come back, but
	// none could then finish by the transfer's deadline, so it doesn't wait
	// (O5.2).
	NoTime bool `json:"no_time,omitempty"`
}

// Defers says whether a decision with no route left may wait: for its hard
// pin's routes (on_unavailable defer, and one of them may come back, O4.3),
// or, without a hard pin, for a closed route of a deferrable class (O5.5).
func (r Result) Defers() bool {
	if len(r.Candidates) > 0 {
		return false
	}
	if r.Pin != nil {
		return r.Pin.Wait && r.Pin.OnUnavailable == string(policy.Defer)
	}
	return r.Cutoff != nil && r.Cutoff.Wait
}

// transient are the filters whose drop may be undone by time or an
// operator: a hard pin waits for a route they dropped (O4.3). A used-up
// quota comes back at the next WIB date, or when an attempt that never
// reached the bank gives its usage back (O5.6).
var transient = map[string]bool{RuleWindow: true, RuleMaintenance: true, RuleDrained: true, "breaker_open": true, "bmw_enabled": true,
	RuleQuota: true}

// RuleWindow is the rule whose drops make an empty result a cut-off.
const RuleWindow = "rail_window"

// RuleServiceClass drops, in a version 2 chain, the rails the transfer's
// class doesn't use (service_classes.<class>.rails).
const RuleServiceClass = "service_class"

// NoCandidateReason is the canonical reason for a transfer with no
// candidate: CUTOFF when a window dropped an otherwise eligible rail (it
// could go later), else RAIL_UNAVAILABLE.
func (r Result) NoCandidateReason() string {
	for _, d := range r.Decisions {
		if d.Rule == RuleWindow && !d.Kept {
			return "CUTOFF"
		}
	}
	return "RAIL_UNAVAILABLE"
}

// Chain is a validated configuration, its filters and its scorers. It is
// immutable: a reload builds a new one.
type Chain struct {
	cfg     *Config
	version string
	steps   []step
	scorers []weighted
	// v2 makes a decision v2: scores are stored, and equal scores are
	// ordered by a hash of the transfer and the route. Under a version 1
	// config, equal scores keep the configured order, which with the
	// home_bank scorer alone reproduces routing v1 (Review Focus 5).
	v2       bool
	health   HealthView // nil: none; read for the decision's health, risk and snapshot time
	usage    UsageView  // nil: month counts are 0; read for each candidate's expected cost
	policies PolicyView // nil: no client policy (orchestrator O4.2)
}

// step is one entry of a version 1 rules list: a filter, or a scorer named
// by its v1 rule name. A v1 scorer step does at its point of the list what
// the v1 rule did: it records its reasons as decisions of rule and orders
// the candidates by its component (a stable sort), so the filters after it
// log their decisions in the same order as before. Its weight then counts
// in the ordering at the end, which leaves that order as it is.
type step struct {
	filter Filter
	scorer Scorer
	rule   string
}

type weighted struct {
	scorer Scorer
	weight float64
}

func (c *Chain) Version() string { return c.version }

// Rules are the chain's steps by name, in order: routing v1's rules list,
// or for the engine v2 its filters (service_class first).
func (c *Chain) Rules() []string {
	out := make([]string, 0, len(c.steps))
	for _, s := range c.steps {
		out = append(out, s.rule)
	}
	return out
}

// Config is the configuration the chain was built from. Don't modify it.
func (c *Chain) Config() *Config { return c.cfg }

// Route runs the chain: filters, then scorers, then the order by weighted
// score and tie-break (T§8.1).
func (c *Chain) Route(ctx context.Context, req Request) Result {
	res := Result{ConfigVersion: c.version, RoutedAt: req.Now}
	c.matchPolicies(&req)
	var cands []Candidate
	for _, rail := range c.cfg.RailOrder {
		for _, b := range c.cfg.BankMiddlewares {
			cands = append(cands, Candidate{BankMiddleware: b.Name, Rail: rail})
		}
	}
	if len(req.Exclude) > 0 {
		var ds []Decision
		cands, ds = filter("already_tried", cands, func(c Candidate) (bool, string) {
			if slices.Contains(req.Exclude, c) {
				return false, "attempted"
			}
			return true, ""
		})
		res.Decisions = append(res.Decisions, ds...)
	}
	for _, s := range c.steps {
		if s.filter != nil {
			var ds []Decision
			cands, ds = s.filter.Apply(ctx, req, cands)
			res.Decisions = append(res.Decisions, ds...)
			continue
		}
		comps := map[Candidate]Component{}
		all, why := scoreAll(ctx, s.scorer, req, cands)
		for i, cand := range cands {
			comp, reason := all[i], why[i]
			comps[cand] = comp
			if reason != "" {
				res.Decisions = append(res.Decisions, Decision{BankMiddleware: cand.BankMiddleware, Rail: cand.Rail,
					Rule: s.rule, Kept: true, Reason: reason})
			}
		}
		slices.SortStableFunc(cands, func(a, b Candidate) int { return cmp.Compare(comps[b], comps[a]) })
	}
	scored := c.order(ctx, req, cands)
	if c.v2 {
		var ds []Decision
		scored, ds = c.distribute(req, scored)
		res.Decisions = append(res.Decisions, ds...)
	}
	cands = cands[:0]
	for i, sc := range scored {
		cands = append(cands, sc.cand)
		res.Decisions = append(res.Decisions, Decision{BankMiddleware: sc.cand.BankMiddleware, Rail: sc.cand.Rail, Rule: "chain",
			Kept: true, Reason: fmt.Sprintf("candidate_%d", i+1)})
		if c.v2 {
			res.Scores = append(res.Scores, sc.explain)
		}
	}
	if c.v2 {
		res.Version = 2
		if c.health != nil {
			if at := c.health.SnapshotAt(); !at.IsZero() {
				res.SnapshotAt = &at
			}
		}
	}
	res.Candidates = cands
	if res.Candidates == nil {
		res.Candidates = []Candidate{}
	}
	res.Pin = hardPin(req, res, func(cand Candidate) bool { return fits(c.cfg, c.health, req, cand) })
	if c.v2 && len(cands) == 0 && res.Pin == nil {
		if _, sc := c.cfg.ClassOf(req); sc.Deferrable {
			res.Cutoff = c.cutoff(req, res.Decisions)
		}
	}
	return res
}

// cutoff is a deferrable class's wait (O5.5, Q7): the routes a rail window
// or their bank's maintenance dropped (they passed the class, capability
// and amount filters before them) that open again within a week, early
// enough to finish by the deadline; nil when none is only closed.
func (c *Chain) cutoff(req Request, ds []Decision) *Cutoff {
	var out *Cutoff
	for _, d := range ds {
		if d.Kept || (d.Rule != RuleWindow && d.Rule != RuleMaintenance) {
			continue
		}
		cand := Candidate{BankMiddleware: d.BankMiddleware, Rail: d.Rail}
		at := c.cfg.Reopens(cand, req.Now)
		if at.IsZero() {
			continue
		}
		if out == nil {
			out = &Cutoff{}
		}
		then := req
		then.Now = at
		if !fits(c.cfg, c.health, then, cand) {
			out.NoTime = true
			continue
		}
		if out.OpensAt == nil || at.Before(*out.OpensAt) {
			out.Wait, out.OpensAt = true, &at
		}
	}
	if out != nil && out.Wait {
		out.NoTime = false
	}
	return out
}

type ranked struct {
	cand    Candidate
	index   int // position after the filters: the configured order
	total   float64
	tie     uint64
	rail    int // the candidate rail's place in rail_order: the engine v2's first tie-break (Q5)
	explain CandidateScore
}

// order scores every candidate and sorts them: the highest weighted score
// first; equal scores by the tie-break.
func (c *Chain) order(ctx context.Context, req Request, cands []Candidate) []ranked {
	out := make([]ranked, len(cands))
	weights := map[string]float64{}
	_, class := c.cfg.ClassOf(req)
	for _, w := range c.scorers {
		weights[w.scorer.Name()] = w.weight
		if c.v2 && class.Weights != nil {
			weights[w.scorer.Name()] = class.Weights[w.scorer.Name()]
		}
	}
	type set struct {
		comps   []Component
		reasons []string
	}
	sets := make([]set, len(c.scorers))
	for j, w := range c.scorers {
		sets[j].comps, sets[j].reasons = scoreAll(ctx, w.scorer, req, cands)
	}
	for i, cand := range cands {
		r := ranked{cand: cand, index: i, tie: tieBreak(req.TransferID, cand), rail: slices.Index(c.cfg.RailOrder, cand.Rail)}
		r.explain = CandidateScore{BankMiddleware: cand.BankMiddleware, Rail: cand.Rail,
			Components: map[string]float64{}, Weights: maps.Clone(weights)}
		for j, w := range c.scorers {
			comp, reason := sets[j].comps[i], sets[j].reasons[i]
			r.total += weights[w.scorer.Name()] * float64(comp)
			r.explain.Components[w.scorer.Name()] = float64(comp)
			if reason != "" {
				if r.explain.Reasons == nil {
					r.explain.Reasons = map[string]string{}
				}
				r.explain.Reasons[w.scorer.Name()] = reason
			}
		}
		r.explain.Score = r.total
		r.explain.Policies = namingPolicies(req, cand)
		if c.v2 && c.health != nil {
			h := c.health.RouteHealth(cand.BankMiddleware, cand.Rail, class.TargetP95)
			risk := c.cfg.Risk(cand.BankMiddleware, h)
			r.explain.Health, r.explain.Risk = h.State, &risk
		}
		if c.v2 {
			if cost, ok := c.cfg.ExpectedCost(cand.BankMiddleware, cand.Rail, req.Amount, monthCount(c.usage, cand, req.Now)); ok {
				r.explain.ExpectedCost = &cost
			}
		}
		out[i] = r
	}
	slices.SortStableFunc(out, func(a, b ranked) int {
		if a.total != b.total {
			return cmp.Compare(b.total, a.total)
		}
		// Q5 in the engine v2: equal scores keep rail_order (BIFAST before
		// RTOL), and only then the hash spreads equal routes on one rail
		// across bank middlewares. The cost scorer (O3) will usually tell
		// rails apart before this.
		if c.v2 && a.rail != b.rail {
			return cmp.Compare(a.rail, b.rail)
		}
		if c.v2 && a.tie != b.tie {
			return cmp.Compare(a.tie, b.tie)
		}
		return cmp.Compare(a.index, b.index)
	})
	return out
}

// scoreAll runs one scorer over every candidate: once for a SetScorer,
// else candidate by candidate. Each component is checked as score does.
func scoreAll(ctx context.Context, s Scorer, req Request, cands []Candidate) ([]Component, []string) {
	comps, reasons := make([]Component, len(cands)), make([]string, len(cands))
	if ss, ok := s.(SetScorer); ok && len(cands) > 0 {
		cs, rs := ss.ScoreSet(ctx, req, cands)
		for i := range cands {
			comps[i], reasons[i] = checked(cs[i], rs[i])
		}
		return comps, reasons
	}
	for i, cand := range cands {
		comps[i], reasons[i] = score(ctx, s, req, cand)
	}
	return comps, reasons
}

func checked(comp Component, reason string) (Component, string) {
	if math.IsNaN(float64(comp)) || comp < 0 || comp > 1 {
		return 0, ReasonScoreOutOfRange
	}
	return comp, reason
}

// score runs one scorer, refusing a component that isn't a number in
// [0, 1]: it counts as 0, with ReasonScoreOutOfRange (a scorer bug must not
// push a route to the front).
func score(ctx context.Context, s Scorer, req Request, cand Candidate) (Component, string) {
	return checked(s.Score(ctx, req, cand))
}

// tieBreak orders equal routes (T§8.3): the same transfer always orders
// the same way (replayable), while equal routes share traffic. FNV-1a of
// transfer_id|bank_middleware|rail, then a 64-bit finalizer: FNV's high
// bits barely change between ids that differ in their last characters,
// and the comparison is decided by the high bits.
func tieBreak(transferID string, c Candidate) uint64 {
	h := fnv.New64a()
	h.Write([]byte(transferID))
	h.Write([]byte{'|'})
	h.Write([]byte(c.BankMiddleware))
	h.Write([]byte{'|'})
	h.Write([]byte(c.Rail))
	x := h.Sum64()
	// splitmix64's finalizer.
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}

// filter keeps the candidates keep accepts; for each dropped one, keep's
// reason becomes a Decision of rule.
func filter(rule string, in []Candidate, keep func(Candidate) (bool, string)) ([]Candidate, []Decision) {
	var out []Candidate
	var ds []Decision
	for _, c := range in {
		ok, reason := keep(c)
		if ok {
			out = append(out, c)
			continue
		}
		ds = append(ds, Decision{BankMiddleware: c.BankMiddleware, Rail: c.Rail, Rule: rule, Reason: reason})
	}
	return out, ds
}

// hardPin is the decision's hard pin (the first by precedence, T§7.1;
// overlapping hard pins can't disagree, O4.1's conflict check), with, when
// no route is left, whether a pinned route may come back.
func hardPin(req Request, res Result, fits func(Candidate) bool) *Pin {
	for _, p := range req.policies {
		if p.Kind != policy.Pin || p.Mode != policy.Hard {
			continue
		}
		pin := &Pin{Policy: p.ID, OnUnavailable: string(p.OnUnavailable)}
		if len(res.Candidates) > 0 {
			return pin
		}
		pin.Reason = "RAIL_UNAVAILABLE"
		late := false
		for _, d := range res.Decisions {
			if d.Kept || !p.Names(d.BankMiddleware, d.Rail) || !transient[d.Rule] {
				continue
			}
			if d.Rule == RuleWindow {
				pin.Reason = "CUTOFF"
			}
			if !fits(Candidate{BankMiddleware: d.BankMiddleware, Rail: d.Rail}) { // back too late to finish in time (O5.2)
				late = true
				continue
			}
			pin.Wait = true
		}
		pin.NoTime = late && !pin.Wait
		return pin
	}
	return nil
}
