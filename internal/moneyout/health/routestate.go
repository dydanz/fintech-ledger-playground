package health

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
)

// writeChange writes next over prev (read at prev.Version) by
// compare-and-set, journals it as RouteHealthChanged, and logs
// transfer.route_health once it committed. stats are the window's (nil for
// an operator's drain); actor is who drained ("" for the job's changes).
// ErrVersionConflict when another writer moved the row first.
func writeChange(ctx context.Context, store *repository.Store, prev, next repository.RouteHealthRow, stats *Stats, actor string, now time.Time) error {
	id := prev.BankMiddleware + "/" + prev.Rail
	payload := map[string]any{"bank_middleware": prev.BankMiddleware, "rail": prev.Rail, "from_state": prev.State,
		"to_state": next.State, "reason": next.Reason, "drained": next.Drained()}
	if actor != "" {
		payload["actor"] = actor
	}
	if next.Drained() && !prev.Drained() {
		payload["drain_reason"] = next.DrainReason // the durable record of why; never logged
	}
	if stats != nil {
		payload["success_rate"], payload["unknown_rate"], payload["p95_ms"] = stats.SuccessRate, stats.UnknownRate, stats.FirstAnswerP95.Milliseconds()
	}
	err := store.InTx(ctx, func(tx *repository.Tx) error {
		cur, err := tx.LockRouteHealth(ctx, prev.BankMiddleware, prev.Rail)
		if err != nil {
			return err
		}
		if cur.Version != prev.Version {
			return repository.ErrVersionConflict
		}
		ev, err := contract.NewEvent(contract.EventRouteHealthChanged, contract.StreamRoute, id, prev.Version+1, now, "", payload)
		if err != nil {
			return err
		}
		return tx.SaveRouteHealth(ctx, prev.Version, next, ev)
	})
	if err != nil {
		return err
	}
	logChange(ctx, prev, next, stats, actor)
	return nil
}

// logChange is transfer.route_health (T§11.2): back to healthy is success
// (info); degraded, drained or in maintenance is failure (warn); down by
// its breaker, or quarantined after a late event (O5.1), is failure
// (error).
func logChange(ctx context.Context, prev, next repository.RouteHealthRow, stats *Stats, actor string) {
	attrs := []any{"event", "transfer.route_health", "reason", next.Reason, "bank_middleware", next.BankMiddleware, "rail", next.Rail,
		"from_state", prev.State, "to_state", next.State, "drained", next.Drained()}
	if actor != "" {
		attrs = append(attrs, "actor", actor)
	}
	if stats != nil {
		if stats.SuccessRate != nil {
			attrs = append(attrs, "success_rate", *stats.SuccessRate)
		}
		if stats.UnknownRate != nil {
			attrs = append(attrs, "unknown_rate", *stats.UnknownRate)
		}
		attrs = append(attrs, "p95_ms", stats.FirstAnswerP95.Milliseconds())
	}
	log := logger.FromContext(ctx)
	switch {
	case next.State == string(Healthy):
		log.InfoContext(ctx, "route healthy", append(attrs, "outcome", "success")...)
	case next.State == string(Down) && next.Reason == "breaker_open", next.Reason == ReasonLateEvent:
		log.ErrorContext(ctx, "route down", append(attrs, "outcome", "failure")...)
	default:
		log.WarnContext(ctx, "route "+next.State, append(attrs, "outcome", "failure")...)
	}
}

// ErrInvalidDrain is a drain or undrain the operator must correct: no
// --by, a --reason not 10–500 characters, or a route routing.yaml doesn't
// have.
var ErrInvalidDrain = errors.New("route drain")

// DrainRequest is one `money-out-middleware route drain|undrain`.
type DrainRequest struct {
	BankMiddleware, Rail string
	Drain                bool   // false: undrain
	By, Reason           string // who and why (T§11.1); the reason is journaled, never logged
	Known                func(bankMiddleware, rail string) bool
}

// Drain takes a route out of new routing (or puts it back) without forcing
// its breaker (T§11.1): the route goes down with reason drained, journaled
// with who and why. Routing skips it once each instance's snapshot
// refreshes; inquiries and open attempts continue. Undrain brings it back
// healthy (reason undrained) unless something else keeps it down; the next
// refresh judges its numbers. changed is false when it already was so.
func Drain(ctx context.Context, store *repository.Store, req DrainRequest, now time.Time) (changed bool, err error) {
	action, reason := "drain", strings.TrimSpace(req.Reason)
	if !req.Drain {
		action = "undrain"
	}
	log := logger.FromContext(ctx)
	attrs := []any{"event", "transfer.route_health", "bank_middleware", req.BankMiddleware, "rail", req.Rail, "action", action}
	denied := func(why, msg string) (bool, error) {
		log.WarnContext(ctx, "route "+action+" refused", append(attrs, "outcome", "denied", "reason", why)...)
		return false, fmt.Errorf("%w: %s", ErrInvalidDrain, msg)
	}
	n := utf8.RuneCountInString(reason)
	switch {
	case req.By == "" || utf8.RuneCountInString(req.By) > 100:
		return denied("invalid_input", "--by must be 1-100 characters")
	case req.Known != nil && !req.Known(req.BankMiddleware, req.Rail):
		return denied("invalid_input", fmt.Sprintf("%s/%s isn't a route in routing.yaml", req.BankMiddleware, req.Rail))
	case n < 10 || n > 500:
		return denied("reason_required", "--reason must be 10-500 characters")
	}
	attrs = append(attrs, "actor", req.By)
	for range 3 { // a refresh may move the row between the read and the write
		var prev repository.RouteHealthRow
		err = store.InTx(ctx, func(tx *repository.Tx) error {
			prev, err = tx.LockRouteHealth(ctx, req.BankMiddleware, req.Rail)
			return err
		})
		if err != nil {
			break
		}
		if prev.Since.IsZero() {
			prev.Since = now
		}
		next := prev
		switch {
		case req.Drain && prev.Drained(), !req.Drain && !prev.Drained():
			log.InfoContext(ctx, "route already "+action+"ed", append(attrs, "outcome", "success", "reason", prev.Reason,
				"to_state", prev.State, "changed", false)...)
			return false, nil
		case req.Drain:
			next.DrainedBy, next.DrainReason, next.DrainedAt = req.By, reason, now
			if prev.State != string(Down) {
				next.State, next.Since = string(Down), now
			}
			next.Reason = "drained"
		default:
			next.DrainedBy, next.DrainReason, next.DrainedAt = "", "", time.Time{}
			if prev.State == string(Down) && prev.Reason == "drained" {
				next.State, next.Since, next.Reason = string(Healthy), now, "undrained"
			}
		}
		err = writeChange(ctx, store, prev, next, nil, req.By, now)
		if errors.Is(err, repository.ErrVersionConflict) {
			continue
		}
		if err == nil {
			return true, nil
		}
		break
	}
	log.ErrorContext(ctx, "route "+action+" failed", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
	return false, err
}

// Quarantine marks a route degraded (reason late_event) for
// health.late_event_quarantine after a bank said money moved on an attempt
// MOM had given up on (orchestrator O5.1, T§9): routing skips it while a
// better route remains (health_gate), and the refresh keeps it degraded
// until the quarantine ends whatever its numbers say. A second late event
// starts the quarantine again. A route that is down (drained, in
// maintenance, its breaker open) is already out of routing and is left as
// it is. Logged as transfer.route_health at error level once written; a
// write that fails is logged with reason pg_error and returned.
func Quarantine(ctx context.Context, store *repository.Store, bankMiddleware, rail string, now time.Time) error {
	var err error
	for range 3 { // a refresh may move the row between the read and the write
		var prev repository.RouteHealthRow
		err = store.InTx(ctx, func(tx *repository.Tx) error {
			prev, err = tx.LockRouteHealth(ctx, bankMiddleware, rail)
			return err
		})
		if err != nil {
			break
		}
		if prev.State == string(Down) {
			return nil
		}
		if prev.Since.IsZero() {
			prev.Since = now
		}
		next := prev
		next.State, next.Since, next.Reason = string(Degraded), now, ReasonLateEvent
		err = writeChange(ctx, store, prev, next, nil, "", now)
		if errors.Is(err, repository.ErrVersionConflict) {
			continue
		}
		if err == nil {
			return nil
		}
		break
	}
	logger.FromContext(ctx).ErrorContext(ctx, "route quarantine failed", "event", "transfer.route_health", "outcome", "failure",
		"reason", "pg_error", "error", err, "bank_middleware", bankMiddleware, "rail", rail, "action", "quarantine")
	return err
}
