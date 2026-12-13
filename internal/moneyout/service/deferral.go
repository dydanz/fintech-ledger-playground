package service

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// Deferral (orchestrator O4.3, T§9.4): a transfer under a hard pin with
// on_unavailable defer, whose pinned routes are all unusable for now (a
// window, maintenance, a drain, an open breaker), waits in its state
// (ROUTED, or ATTEMPT_FAILED when its breakers opened between attempts)
// with next_dispatch_at, instead of failing. Each time it comes up the
// dispatcher runs the engine v2 again; when a route is back it's appended as
// a reroute (cause deferral_ended) and dispatched. At its sla_deadline it
// fails, with one result to the core, which voids the debit.

// defaultDeferRecheck is MOM_DEFER_RECHECK's default.
const defaultDeferRecheck = 30 * time.Second

// canDefer says whether a decision with no route left lets the transfer
// wait: its hard pin says defer, a pinned route may come back, and the
// transfer's deadline hasn't passed.
func canDefer(t repository.Transfer, res routing.Result, now time.Time) bool {
	return res.Defers() && t.SLADeadline != nil && now.Before(*t.SLADeadline)
}

// deferTransfer keeps t waiting until the earlier of now + recheck and its
// deadline. The first time (start), it's journaled as TransferDeferred and
// logged as transfer.defer; a later recheck that still finds no route only
// moves next_dispatch_at.
func deferTransfer(ctx context.Context, tx *repository.Tx, t *repository.Transfer, now time.Time, recheck time.Duration,
	res routing.Result, start bool) (note, error) {
	next := now.Add(recheck)
	if next.After(*t.SLADeadline) {
		next = *t.SLADeadline
	}
	if err := tx.SetDispatchPlan(ctx, t.ID, t.CandidateIndex, 0, &next); err != nil {
		return nil, err
	}
	t.NextDispatchAt = &next
	if !start {
		return nil, nil
	}
	dm := map[string]any{"reason": "pin_unavailable", "next_dispatch_at": next, "sla_deadline": *t.SLADeadline, "config_version": res.ConfigVersion}
	attrs := []any{"event", "transfer.defer", "outcome", "success", "transfer_id", t.ID, "client_id", t.ClientID, "service_class", t.ServiceClass}
	msg := "transfer deferred until a pinned route is back"
	if res.Pin != nil {
		dm["policy"] = res.Pin.Policy
		attrs = append(attrs, "reason", "pin_unavailable", "waiting_for", "pin", "policies", []string{res.Pin.Policy})
	} else { // a deferrable class's closed routes (O5.5)
		dm["reason"], dm["opens_at"] = "window_closed", res.Cutoff.OpensAt
		attrs = append(attrs, "reason", "window_closed", "waiting_for", "window", "opens_at", *res.Cutoff.OpensAt)
		msg = "transfer deferred until a closed route opens"
	}
	attrs = append(attrs, "next_dispatch_at", next, "sla_deadline", *t.SLADeadline)
	detail, err := json.Marshal(dm)
	if err != nil {
		return nil, err
	}
	if err := record(ctx, tx, t, contract.EventTransferDeferred, now, contract.JournalPayload{AttemptNo: t.CurrentAttempt, Detail: detail}); err != nil {
		return nil, err
	}
	return func(ctx context.Context) {
		logger.FromContext(ctx).InfoContext(ctx, msg, attrs...)
	}, nil
}

// pinOf is the hard pin of the transfer's latest decision: the last reroute's,
// else the routing decision's; nil without one.
func pinOf(t repository.Transfer) *routing.Pin { return latestOf(t).Pin }

// latestOf is the transfer's latest decision: the last reroute's, else the
// routing decision.
func latestOf(t repository.Transfer) routing.Result {
	var rr []Reroute
	if json.Unmarshal(t.Reroutes, &rr) == nil && len(rr) > 0 {
		return rr[len(rr)-1].Routing
	}
	var r routing.Result
	_ = json.Unmarshal(t.Routing, &r)
	return r
}

// waits says whether the transfer's latest decision may make it wait when
// no route is left: a hard pin (O4.3), or a deferrable class's closed
// routes (O5.5).
func waits(t repository.Transfer) bool {
	r := latestOf(t)
	return r.Pin != nil || r.Cutoff != nil
}

// pinReason is the result reason a transfer fails with for want of a
// route: its hard pin's (CUTOFF when a window dropped a pinned route), else
// the decision's.
func pinReason(res routing.Result) contract.Reason {
	if res.Pin != nil && res.Pin.Reason != "" {
		return contract.Reason(res.Pin.Reason)
	}
	return contract.Reason(res.NoCandidateReason())
}

// awaitPin handles a transfer under a hard pin that has no route left to try
// (active mode only), under its lock. deferred: it was already waiting
// (its candidate index was past its routes when it came up); from: the
// candidate index a new route list starts at. It fails the transfer at its
// deadline; else runs the engine v2 over the routes not tried and either
// appends the new routes (dispatched on the next run), keeps it waiting, or
// fails it when it can't wait.
func (d *Dispatch) awaitPin(ctx context.Context, tx *repository.Tx, t *repository.Transfer, now time.Time, deferred bool, from int,
	add func(change, error) error) ([]note, error) {
	latest := latestOf(*t)
	pin := latest.Pin
	attrs := []any{"event", "transfer.defer", "transfer_id", t.ID, "client_id", t.ClientID, "service_class", t.ServiceClass}
	if pin != nil {
		attrs = append(attrs, "waiting_for", "pin")
	} else if latest.Cutoff != nil {
		attrs = append(attrs, "waiting_for", "window")
	}
	if deferred && t.SLADeadline != nil && !now.Before(*t.SLADeadline) {
		reason := contract.ReasonRailUnavailable
		if pin != nil && pin.Reason != "" {
			reason = contract.Reason(pin.Reason)
		} else if pin == nil && len(latest.Candidates) == 0 {
			reason = contract.Reason(latest.NoCandidateReason()) // CUTOFF when a window closed it (O5.5)
		}
		if err := add(finish(ctx, tx, t, now, contract.TransferResult{Status: contract.StatusFailed, Reason: reason, Attempts: t.CurrentAttempt})); err != nil {
			return nil, err
		}
		if pin != nil {
			attrs = append(attrs, "policies", []string{pin.Policy})
		}
		attrs = append(attrs, "outcome", "failure", "reason", "deadline", "result_reason", string(reason), "sla_deadline", *t.SLADeadline)
		return []note{func(ctx context.Context) {
			logger.FromContext(ctx).WarnContext(ctx, "deferred transfer reached its deadline; failed", attrs...)
		}}, nil
	}
	tried, err := tx.Attempts(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	var exclude []routing.Candidate
	for _, x := range tried {
		if c := (routing.Candidate{BankMiddleware: x.BankMiddleware, Rail: x.Rail}); !slices.Contains(exclude, c) {
			exclude = append(exclude, c)
		}
	}
	res := d.routes.ChainFor(routing.ModeV2).Route(ctx, routing.Request{TransferID: t.ID, Amount: t.Amount, Currency: t.Currency,
		BankCode: t.BankCode, Now: now, ServiceClass: t.ServiceClass, Exclude: exclude, ClientID: t.ClientID, Hint: t.RoutingHint,
		Deadline: deadlineOf(*t)})
	if len(res.Candidates) > 0 && !d.fits(*t, res.Candidates[0], now) { // a pinned route is back, too late to finish (O5.2)
		reason, bmw, rail, err := lastFailure(ctx, tx, *t)
		if err != nil {
			return nil, err
		}
		if err := add(finish(ctx, tx, t, now, contract.TransferResult{Status: contract.StatusFailed, Reason: reason, BankMiddleware: bmw,
			Rail: rail, Attempts: t.CurrentAttempt})); err != nil {
			return nil, err
		}
		return []note{d.noTime(*t, t.CurrentAttempt, res.Candidates[0], "deferral", reason)}, nil
	}
	if len(res.Candidates) > 0 {
		cause := "no_route_left"
		if deferred {
			cause = "deferral_ended"
		}
		return d.appendRoutes(ctx, tx, t, now, from, res, cause)
	}
	if canDefer(*t, res, now) {
		n, err := deferTransfer(ctx, tx, t, now, d.cfg.DeferRecheck, res, !deferred)
		if n == nil || err != nil {
			return nil, err
		}
		return []note{n}, nil
	}
	reason := pinReason(res)
	if err := add(finish(ctx, tx, t, now, contract.TransferResult{Status: contract.StatusFailed, Reason: reason, Attempts: t.CurrentAttempt})); err != nil {
		return nil, err
	}
	if (res.Pin != nil && res.Pin.NoTime) || (res.Pin == nil && res.Cutoff != nil && res.Cutoff.NoTime) { // a route may come back, but too late to finish (O5.2, O5.5)
		return []note{d.noTime(*t, t.CurrentAttempt, routing.Candidate{}, "deferral", reason)}, nil
	}
	if !deferred { // failed as before deferral existed: the state change says it
		return nil, nil
	}
	if ids := policiesOf(res); len(ids) > 0 {
		attrs = append(attrs, "policies", ids)
	}
	attrs = append(attrs, "outcome", "failure", "reason", "unsatisfiable", "result_reason", string(reason))
	return []note{func(ctx context.Context) {
		logger.FromContext(ctx).WarnContext(ctx, "deferred transfer's routes can no longer take it; failed", attrs...)
	}}, nil
}

// appendRoutes appends a new route list found for a transfer with none left
// (O4.3) as a reroute from index from, journaled as TransferRerouted and
// logged as transfer.reroute with its cause; the dispatcher's next run
// routesLeft runs the engine v2 again for a transfer whose stored routes
// all were skipped at dispatch (breakers opened, quotas used up, since it
// was routed), over the routes it hasn't tried, with the health snapshot of
// now (orchestrator O6.2). Routing kept only the routes in the best health
// state then; when those went down together (one bank's two rails), the
// degraded routes it dropped may still pay. ok is true when it found a
// route, neither tried nor just skipped, that can finish by the deadline:
// appended (transfer.reroute no_route_left), dispatched at the next run.
// Else the caller fails it, as before.
func (d *Dispatch) routesLeft(ctx context.Context, tx *repository.Tx, t *repository.Transfer, now time.Time, from int,
	skipped []string) ([]note, bool, error) {
	tried, err := tx.Attempts(ctx, t.ID)
	if err != nil {
		return nil, false, err
	}
	// The skipped routes are left out too: the instance's snapshot may not
	// see yet what the dispatch just found (a quota used up in
	// route_usage_daily, a breaker opened by another instance).
	exclude := make([]routing.Candidate, 0, len(tried)+len(skipped))
	for _, x := range tried {
		if c := (routing.Candidate{BankMiddleware: x.BankMiddleware, Rail: x.Rail}); !slices.Contains(exclude, c) {
			exclude = append(exclude, c)
		}
	}
	for _, x := range skipped {
		b, r, _ := strings.Cut(x, "/")
		if c := (routing.Candidate{BankMiddleware: b, Rail: r}); !slices.Contains(exclude, c) {
			exclude = append(exclude, c)
		}
	}
	res := d.routes.ChainFor(routing.ModeV2).Route(ctx, routing.Request{TransferID: t.ID, Amount: t.Amount, Currency: t.Currency,
		BankCode: t.BankCode, Now: now, ServiceClass: t.ServiceClass, Exclude: exclude, ClientID: t.ClientID, Hint: t.RoutingHint,
		Deadline: deadlineOf(*t)})
	if len(res.Candidates) == 0 || !d.fits(*t, res.Candidates[0], now) {
		return nil, false, nil
	}
	ns, err := d.appendRoutes(ctx, tx, t, now, from, res, "no_route_left")
	return ns, err == nil, err
}

// takes its first route.
func (d *Dispatch) appendRoutes(ctx context.Context, tx *repository.Tx, t *repository.Transfer, now time.Time, from int,
	res routing.Result, cause string) ([]note, error) {
	entry, err := json.Marshal(Reroute{AfterAttempt: t.CurrentAttempt, FromIndex: from, Routing: res})
	if err != nil {
		return nil, err
	}
	if err := tx.AppendReroute(ctx, t.ID, entry, from); err != nil {
		return nil, err
	}
	detail, err := json.Marshal(map[string]any{"after_attempt": t.CurrentAttempt, "from_index": from, "config_version": res.ConfigVersion,
		"candidates": res.Candidates, "cause": cause})
	if err != nil {
		return nil, err
	}
	if err := record(ctx, tx, t, contract.EventTransferRerouted, now, contract.JournalPayload{AttemptNo: t.CurrentAttempt, Detail: detail}); err != nil {
		return nil, err
	}
	first := res.Candidates[0]
	attrs := []any{"event", "transfer.reroute", "outcome", "success", "cause", cause, "transfer_id", t.ID, "attempt_no", t.CurrentAttempt,
		"service_class", t.ServiceClass, "client_id", t.ClientID, "config_version", res.ConfigVersion, "candidates", len(res.Candidates),
		"bank_middleware", first.BankMiddleware, "rail", first.Rail}
	if ids := policiesOf(res); len(ids) > 0 {
		attrs = append(attrs, "policies", ids)
	}
	attrs = append(attrs, scoreAttrs("", res)...)
	return []note{func(ctx context.Context) {
		logger.FromContext(ctx).InfoContext(ctx, "transfer has a route again", attrs...)
	}}, nil
}
