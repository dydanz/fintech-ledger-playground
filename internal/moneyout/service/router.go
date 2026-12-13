package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// RouteSource is the live routing chain (routing.Watcher): Chain is
// routing v1's, ChainFor each engine's (orchestrator O2.3).
type RouteSource interface {
	Chain() *routing.Chain
	ChainFor(routing.Mode) *routing.Chain
}

// RoutingMode is MOM_ROUTING_MODE (orchestrator T§8.5): which engine acts.
type RoutingMode string

const (
	// RoutingV1 runs routing v1 alone (the default until O2 ends).
	RoutingV1 RoutingMode = "v1"
	// RoutingShadow runs both: routing v1 acts, the engine v2's decision is
	// stored beside it (routing_shadow) and compared on transfer.route.
	RoutingShadow RoutingMode = "shadow"
	// RoutingActive runs the engine v2 alone: it acts.
	RoutingActive RoutingMode = "active"
)

// RouterStore is what the router needs from the repository.
type RouterStore interface {
	TxStore
	ListInState(ctx context.Context, state transfer.State, limit int) ([]string, error)
}

// Router is the job that routes RECEIVED transfers (P§3.1): RECEIVED →
// ROUTED with the decision stored on the transfer, or, when no candidate is
// left, on to FAILED with the core's result in the same transaction; or,
// under a hard pin that says defer, ROUTED and waiting for a pinned route
// (orchestrator O4.3).
type Router struct {
	store   RouterStore
	routes  RouteSource
	now     func() time.Time
	batch   int
	mode    RoutingMode
	recheck time.Duration
	quotas  *quotaLog
}

func NewRouter(store RouterStore, routes RouteSource, now func() time.Time) *Router {
	return &Router{store: store, routes: routes, now: now, batch: 100, mode: RoutingV1, recheck: defaultDeferRecheck, quotas: newQuotaLog()}
}

// WithDeferRecheck sets how often a deferred transfer looks for a route
// again (MOM_DEFER_RECHECK, O4.3); its first recheck is this long after it's
// routed.
func (r *Router) WithDeferRecheck(d time.Duration) *Router {
	if d > 0 {
		r.recheck = d
	}
	return r
}

// WithMode sets which engine acts (MOM_ROUTING_MODE; v1 by default).
func (r *Router) WithMode(m RoutingMode) *Router {
	r.mode = m
	return r
}

// decide runs the engine that acts and, in shadow mode, the other one.
func (r *Router) decide(ctx context.Context, req routing.Request) (acted routing.Result, shadow *routing.Result) {
	switch r.mode {
	case RoutingActive:
		return r.routes.ChainFor(routing.ModeV2).Route(ctx, req), nil
	case RoutingShadow:
		s := r.routes.ChainFor(routing.ModeV2).Route(ctx, req)
		return r.routes.ChainFor(routing.ModeV1).Route(ctx, req), &s
	default:
		return r.routes.ChainFor(routing.ModeV1).Route(ctx, req), nil
	}
}

// Run routes up to one batch. Each transfer is its own transaction, locked
// with SKIP LOCKED and re-checked, so concurrent routers route it once.
func (r *Router) Run(ctx context.Context) error {
	ids, err := r.store.ListInState(ctx, transfer.Received, r.batch)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := r.route(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (r *Router) route(ctx context.Context, id string) error {
	var (
		res     routing.Result
		shadow  *routing.Result
		changes []change
		notes   []note
		amount  int64
		curr    string
		class   string
		client  string
		hint    string
		at      time.Time
	)
	err := r.store.InTx(ctx, func(tx *repository.Tx) error {
		t, ok, err := tx.TryLockTransfer(ctx, id)
		if err != nil || !ok || t.State != transfer.Received {
			return err
		}
		amount, curr, class, client, hint = t.Amount, t.Currency, t.ServiceClass, t.ClientID, t.RoutingHint
		now := r.now()
		at = now
		res, shadow = r.decide(ctx, routing.Request{TransferID: t.ID, Amount: t.Amount, Currency: t.Currency, BankCode: t.BankCode, Now: now,
			ServiceClass: t.ServiceClass, ClientID: t.ClientID, Hint: t.RoutingHint, Deadline: deadlineOf(t)})
		stored, err := json.Marshal(res)
		if err != nil {
			return err
		}
		var storedShadow json.RawMessage
		if shadow != nil {
			if storedShadow, err = json.Marshal(shadow); err != nil {
				return err
			}
		}
		if err := tx.SetRouting(ctx, t.ID, stored, storedShadow, string(r.mode)); err != nil {
			return err
		}
		detail, err := json.Marshal(map[string]any{"config_version": res.ConfigVersion, "candidates": res.Candidates})
		if err != nil {
			return err
		}
		c, err := transition(ctx, tx, &t, transfer.Routed, contract.EventTransferRouted, now, contract.JournalPayload{Detail: detail})
		if err != nil {
			return err
		}
		changes = append(changes, c)
		if len(res.Candidates) > 0 {
			return nil
		}
		if canDefer(t, res, now) { // a hard pin waits for its routes (O4.3)
			n, err := deferTransfer(ctx, tx, &t, now, r.recheck, res, true)
			notes = append(notes, n)
			return err
		}
		c, err = finish(ctx, tx, &t, now, contract.TransferResult{Status: contract.StatusFailed, Reason: pinReason(res)})
		changes = append(changes, c)
		return err
	})
	log := logger.FromContext(ctx)
	attrs := []any{"event", "transfer.route", "transfer_id", id}
	switch {
	case err != nil:
		log.ErrorContext(ctx, "transfer not routed", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return fmt.Errorf("route %s: %w", id, err)
	case len(changes) == 0: // another router had it, or it had moved on
		return nil
	}
	attrs = append(attrs, "service_class", class, "client_id", client, "routing_mode", string(r.mode))
	attrs = append(attrs, scoreAttrs("", res)...)
	if ids := policiesOf(res); len(ids) > 0 {
		attrs = append(attrs, "policies", ids)
	}
	if hint != "" {
		attrs = append(attrs, "routing_hint", hint)
	}
	if why := distributed(res); why != "" {
		attrs = append(attrs, "distribution", why)
	}
	if shadow != nil {
		sc, sok := firstOf(*shadow)
		ac, aok := firstOf(res)
		attrs = append(attrs, "shadow_diff", sc != ac || sok != aok)
		if sok {
			attrs = append(attrs, "shadow_bank_middleware", sc.BankMiddleware, "shadow_rail", sc.Rail)
		}
		attrs = append(attrs, scoreAttrs("shadow_", *shadow)...)
		if ids := policiesOf(*shadow); len(ids) > 0 {
			attrs = append(attrs, "shadow_policies", ids)
		}
	}
	switch {
	case len(res.Candidates) == 0 && len(notes) > 0:
		log.WarnContext(ctx, "transfer has no route yet; deferred", append(attrs, "outcome", "denied", "reason", "deferred",
			"config_version", res.ConfigVersion, "amount", amount, "currency", curr)...)
	case len(res.Candidates) == 0 && res.Pin != nil:
		log.WarnContext(ctx, "transfer's hard pin leaves no route; failed", append(attrs, "outcome", "denied", "reason", "policy_unsatisfiable",
			"result_reason", string(pinReason(res)), "on_unavailable", res.Pin.OnUnavailable, "no_time", res.Pin.NoTime,
			"config_version", res.ConfigVersion, "amount", amount, "currency", curr)...)
	case len(res.Candidates) == 0:
		if res.Cutoff != nil && res.Cutoff.NoTime { // a deferrable class's closed route opens too late (O5.5)
			attrs = append(attrs, "no_time", true)
		}
		log.WarnContext(ctx, "transfer has no route; failed", append(attrs, "outcome", "denied", "reason", "no_candidate",
			"result_reason", res.NoCandidateReason(), "config_version", res.ConfigVersion, "amount", amount, "currency", curr)...)
	default:
		first := res.Candidates[0]
		log.InfoContext(ctx, "transfer routed", append(attrs, "outcome", "success", "candidates", len(res.Candidates),
			"bank_middleware", first.BankMiddleware, "rail", first.Rail, "config_version", res.ConfigVersion)...)
	}
	logChanges(ctx, changes)
	for _, n := range notes {
		n(ctx)
	}
	r.quotaNotes(ctx, res, at)
	return nil
}

// quotaNotes logs transfer.quota for each route the decision's route_quota
// filter dropped (O5.6), once per route and business date.
func (r *Router) quotaNotes(ctx context.Context, res routing.Result, now time.Time) {
	for _, d := range res.Decisions {
		if d.Kept || d.Rule != routing.RuleQuota {
			continue
		}
		c := routing.Candidate{BankMiddleware: d.BankMiddleware, Rail: d.Rail}
		q, _ := r.routes.ChainFor(routing.ModeV2).Config().QuotaOf(c.BankMiddleware, c.Rail)
		r.quotas.note(c, q, businessDate(now), "route")(ctx)
	}
}

// distributed is the reason the distribution step moved the decision's
// first route (O5.6, T§9.6), or "".
func distributed(r routing.Result) string {
	for _, d := range r.Decisions {
		if d.Rule == routing.RuleDistribution {
			return d.Reason
		}
	}
	return ""
}

// firstOf is a decision's first route; false when it has none.
func firstOf(r routing.Result) (routing.Candidate, bool) {
	if len(r.Candidates) == 0 {
		return routing.Candidate{}, false
	}
	return r.Candidates[0], true
}

// policiesOf are the ids of the client policies a decision applied
// (orchestrator O4.2): those that dropped a route (client_policy) and those
// recorded on a kept route's score, each once, in the order first seen.
func policiesOf(r routing.Result) []string {
	var out []string
	add := func(ids []string) {
		for _, id := range ids {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	for _, d := range r.Decisions {
		add(d.Policies)
	}
	for _, s := range r.Scores {
		add(s.Policies)
	}
	return out
}

// scoreAttrs are a decision v2's first route's score, risk and expected
// cost (T§11.2, O3.1), prefixed; none for a decision v1, which has no
// scores.
func scoreAttrs(prefix string, r routing.Result) []any {
	if len(r.Scores) == 0 {
		return nil
	}
	out := []any{prefix + "score", r.Scores[0].Score}
	if r.Scores[0].Risk != nil {
		out = append(out, prefix+"risk", *r.Scores[0].Risk)
	}
	if r.Scores[0].ExpectedCost != nil {
		out = append(out, prefix+"expected_cost", *r.Scores[0].ExpectedCost)
	}
	return out
}
