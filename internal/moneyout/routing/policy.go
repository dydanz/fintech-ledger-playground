package routing

import (
	"context"

	"fintech-ledger-playground/internal/moneyout/policy"
)

// RulePolicy is the filter that applies a client's excludes and pins
// (orchestrator T§7.1, T§8.2, O4.2).
const RulePolicy = "client_policy"

func init() {
	RegisterDep(RulePolicy, func(c *Config, d Deps) (Filter, error) {
		return policyFilter{breakers: d.Breakers, health: d.Health}, nil
	})
}

// matchPolicies fills req.policies with the client policies that apply to
// the transfer at req.Now, in precedence order (exclude, pin, prefer). Only
// the engine v2 applies policies; routing v1 never sees them.
func (c *Chain) matchPolicies(req *Request) {
	if !c.v2 || c.policies == nil || req.ClientID == "" {
		return
	}
	class, _ := c.cfg.ClassOf(*req)
	req.policies = c.policies.Match(policy.Request{ClientID: req.ClientID, BeneficiaryBank: req.BankCode, Amount: req.Amount,
		ServiceClass: class}, req.Now)
}

// policyFilter is client_policy (T§7.1): an exclude drops the routes it
// names; a hard pin drops every route it doesn't name, whatever their
// state (Review Focus 3); a soft pin drops the routes it doesn't name while
// one it names is up (left by the filters before, its breaker not open,
// its health not down) and drops nothing once all are down. It runs after
// the safety filters that make a route unusable (windows, maintenance,
// drains) and before breaker_open, which still drops a pinned route whose
// breaker is open: a policy never overrides a safety filter.
type policyFilter struct {
	breakers BreakerView
	health   HealthView
}

func (policyFilter) Name() string { return RulePolicy }

func (f policyFilter) Apply(_ context.Context, req Request, in []Candidate) ([]Candidate, []Decision) {
	if len(req.policies) == 0 {
		return in, nil
	}
	var excludes, hard, soft []policy.Policy
	for _, p := range req.policies {
		switch {
		case p.Kind == policy.Exclude:
			excludes = append(excludes, p)
		case p.Kind == policy.Pin && p.Mode == policy.Hard:
			hard = append(hard, p)
		case p.Kind == policy.Pin:
			soft = append(soft, p)
		}
	}
	var ds []Decision
	drop := func(cands []Candidate, reason string, by func(Candidate) []string) []Candidate {
		var out []Candidate
		for _, c := range cands {
			if ids := by(c); len(ids) > 0 {
				ds = append(ds, Decision{BankMiddleware: c.BankMiddleware, Rail: c.Rail, Rule: RulePolicy, Reason: reason, Policies: ids})
				continue
			}
			out = append(out, c)
		}
		return out
	}
	out := drop(in, "excluded", func(c Candidate) []string { return ids(excludes, c, true) })
	switch {
	case len(hard) > 0:
		out = drop(out, "not_pinned", func(c Candidate) []string { return ids(hard, c, false) })
	case len(soft) > 0:
		up := false
		for _, c := range out {
			up = up || (len(ids(soft, c, false)) == 0 && f.up(c))
		}
		if up {
			out = drop(out, "soft_pinned_elsewhere", func(c Candidate) []string { return ids(soft, c, false) })
		}
	}
	return out, ds
}

// up says whether a route the filters before kept can take a transfer now:
// its breaker isn't open and its health isn't down.
func (f policyFilter) up(c Candidate) bool {
	if f.breakers != nil && f.breakers.Open(c.BankMiddleware, c.Rail) {
		return false
	}
	return f.health == nil || f.health.RouteHealth(c.BankMiddleware, c.Rail, 0).State != "down"
}

// ids are the ids of the policies of ps that name c (named) or don't
// (!named).
func ids(ps []policy.Policy, c Candidate, named bool) []string {
	var out []string
	for _, p := range ps {
		if p.Names(c.BankMiddleware, c.Rail) == named {
			out = append(out, p.ID)
		}
	}
	return out
}

// namingPolicies are the ids of the pins and prefers that apply to the
// transfer and name c: what a decision v2 records on its score (T§8.3).
func namingPolicies(req Request, c Candidate) []string {
	var out []string
	for _, p := range req.policies {
		if p.Kind != policy.Exclude && p.Names(c.BankMiddleware, c.Rail) {
			out = append(out, p.ID)
		}
	}
	return out
}

// policyPreference is the preference scorer's part from client policies
// (T§8.3): 1 for a route a soft pin or a prefer names, with its reason.
func policyPreference(req Request, c Candidate) (Component, string) {
	reason := ""
	for _, p := range req.policies {
		if !p.Names(c.BankMiddleware, c.Rail) {
			continue
		}
		switch {
		case p.Kind == policy.Pin && p.Mode == policy.Soft:
			return 1, "soft_pin"
		case p.Kind == policy.Prefer:
			reason = "client_prefer"
		}
	}
	if reason != "" {
		return 1, reason
	}
	return 0, ""
}
