package service

import (
	"context"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// The time budget (orchestrator O5.2, T§9.2): in active mode the dispatcher
// doesn't start a same-node retry, a failover or a deferral that can't
// finish by the transfer's sla_deadline, judged by the route's expected
// time to final (routing.Config.ExpectedFinal). At the deadline a transfer
// with no attempt open fails; one with an attempt open is never failed for
// it (the bank may be paying, Review Focus 2): it goes on being inquired,
// and transfer.sla deadline_passed_open is logged once.

// deadlineOf is the transfer's sla_deadline, zero without one.
func deadlineOf(t repository.Transfer) time.Time {
	if t.SLADeadline == nil {
		return time.Time{}
	}
	return *t.SLADeadline
}

// fits says whether an attempt on route started at at can be final by the
// transfer's deadline. Outside active mode, without a deadline, or when
// the route's time to final isn't known, it does.
func (d *Dispatch) fits(t repository.Transfer, route routing.Candidate, at time.Time) bool {
	if d.mode != RoutingActive || t.SLADeadline == nil {
		return true
	}
	return d.routes.ChainFor(routing.ModeV2).Fits(routing.Request{TransferID: t.ID, Amount: t.Amount, Currency: t.Currency,
		BankCode: t.BankCode, Now: at, ServiceClass: t.ServiceClass, Deadline: *t.SLADeadline}, route)
}

// waitFits says whether waiting until at for route's full pool still lets
// the transfer be final within its class's target (SLI-2, sla_target_ms
// from when it was received), or by its deadline when that comes first. A
// full pool is waited for only while it does; after that the transfer takes
// the next route with room (T§9.5). The deadline alone would let an
// instant transfer wait 15 min behind a slow bank, missing a 60 s target
// for every transfer it holds (O6.2's delay-c run). Outside active mode it
// waits, as before.
func (d *Dispatch) waitFits(t repository.Transfer, route routing.Candidate, at time.Time) bool {
	if d.mode != RoutingActive {
		return true
	}
	if t.SLATargetMs != nil {
		target := t.CreatedAt.Add(time.Duration(*t.SLATargetMs) * time.Millisecond)
		if t.SLADeadline == nil || target.Before(*t.SLADeadline) {
			t.SLADeadline = &target
		}
	}
	return d.fits(t, route, at)
}

// noTime is transfer.sla no_time: the budget stopped step (same_node_retry,
// failover or deferral) on route.
func (d *Dispatch) noTime(t repository.Transfer, attemptNo int, route routing.Candidate, step string, reason contract.Reason) note {
	attrs := []any{"event", "transfer.sla", "outcome", "failure", "reason", "no_time", "step", step, "transfer_id", t.ID,
		"attempt_no", attemptNo, "bank_middleware", route.BankMiddleware, "rail", route.Rail, "service_class", t.ServiceClass,
		"client_id", t.ClientID, "result_reason", string(reason)}
	if t.SLADeadline != nil {
		attrs = append(attrs, "sla_deadline", *t.SLADeadline)
	}
	return func(ctx context.Context) {
		logger.FromContext(ctx).WarnContext(ctx, "not started: it can't finish by the transfer's deadline", attrs...)
	}
}

// failAtDeadline fails a transfer whose deadline passed with no attempt
// open: with its last attempt's reason, or RAIL_UNAVAILABLE when none was
// tried; one result to the core, which voids the debit.
func (d *Dispatch) failAtDeadline(ctx context.Context, tx *repository.Tx, t *repository.Transfer, now time.Time,
	add func(change, error) error) ([]note, error) {
	reason, bmw, rail, err := lastFailure(ctx, tx, *t)
	if err != nil {
		return nil, err
	}
	if err := add(finish(ctx, tx, t, now, contract.TransferResult{Status: contract.StatusFailed, Reason: reason,
		BankMiddleware: bmw, Rail: rail, Attempts: t.CurrentAttempt})); err != nil {
		return nil, err
	}
	attrs := []any{"event", "transfer.sla", "outcome", "failure", "reason", "deadline_failed", "transfer_id", t.ID,
		"service_class", t.ServiceClass, "client_id", t.ClientID, "attempt_no", t.CurrentAttempt, "bank_middleware", bmw, "rail", rail,
		"result_reason", string(reason), "sla_deadline", *t.SLADeadline, "age_ms", now.Sub(t.CreatedAt).Milliseconds()}
	return []note{func(ctx context.Context) {
		logger.FromContext(ctx).WarnContext(ctx, "transfer reached its deadline with no attempt open; failed", attrs...)
	}}, nil
}

// lastFailure is what a transfer that runs out of time fails with: its
// last attempt's reason and route, or RAIL_UNAVAILABLE when none was tried.
func lastFailure(ctx context.Context, tx *repository.Tx, t repository.Transfer) (contract.Reason, string, string, error) {
	if t.CurrentAttempt == 0 {
		return contract.ReasonRailUnavailable, "", "", nil
	}
	a, err := tx.GetAttempt(ctx, t.ID, t.CurrentAttempt)
	if err != nil {
		return "", "", "", err
	}
	reason := contract.Reason(a.Reason)
	if reason == "" {
		reason = contract.ReasonRailUnavailable
	}
	return reason, a.BankMiddleware, a.Rail, nil
}

// flagOverdue logs transfer.sla deadline_passed_open, once per transfer,
// for transfers past their deadline with an attempt still open. They are
// not failed (Review Focus 2). Every routing mode: it changes nothing.
func (d *Dispatch) flagOverdue(ctx context.Context) error {
	now := d.now()
	rows, err := d.store.MarkOverdueOpen(ctx, now, d.cfg.Batch)
	if err != nil {
		return d.pgError(ctx, "transfer.sla", "", err)
	}
	log := logger.FromContext(ctx)
	for _, r := range rows {
		log.WarnContext(ctx, "transfer past its deadline with an attempt open; still inquiring", "event", "transfer.sla",
			"outcome", "failure", "reason", "deadline_passed_open", "transfer_id", r.TransferID, "service_class", r.ServiceClass,
			"client_id", r.ClientID, "state", r.State, "attempt_no", r.AttemptNo, "bank_middleware", r.BankMiddleware, "rail", r.Rail,
			"sla_deadline", r.SLADeadline, "age_ms", now.Sub(r.CreatedAt).Milliseconds())
	}
	return nil
}
