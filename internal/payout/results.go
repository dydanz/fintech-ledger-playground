package payout

import (
	"context"
	"errors"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
)

// ApplyResult applies MOM's terminal result for a transfer
// (money-out.results.v1, T§2.3): SUCCEEDED finalizes the payout with no core
// entry (H1) and acknowledges the debit; FAILED voids the debit with
// payout-release:<transfer_id> and acknowledges the void. A redelivered
// result changes nothing and answers with the same ack. It returns an error
// only when the database failed, so the consumer retries; a void that isn't
// settled yet is left to the release job, never blocking the topic.
func (s *Service) ApplyResult(ctx context.Context, e contract.Envelope) error {
	log := logger.FromContext(ctx)
	var r contract.TransferResult
	want := map[string]contract.Status{contract.EventTransferSucceeded: contract.StatusSucceeded, contract.EventTransferFailed: contract.StatusFailed}[e.EventType]
	// event_id must be a UUID: processed_events would refuse it, and the
	// consumer would retry that database error forever.
	if want == "" || !uuidPattern.MatchString(e.EventID) || e.DecodePayload(&r) != nil || r.Status != want || !uuidPattern.MatchString(r.TransferID) {
		log.WarnContext(ctx, "result refused", "event", "payout.result_applied", "outcome", "denied", "reason", "invalid_input",
			"event_id", e.EventID, "event_type", e.EventType)
		return nil
	}
	attrs := []any{"event", "payout.result_applied", "transfer_id", r.TransferID, "status", string(r.Status), "result_event_id", e.EventID}
	p, err := s.store.Get(ctx, r.TransferID)
	if errors.Is(err, ErrNotFound) {
		log.WarnContext(ctx, "result for an unknown payout", append(attrs, "outcome", "denied", "reason", "unknown_transfer")...)
		return nil
	}
	if err != nil {
		log.ErrorContext(ctx, "result not applied", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return err
	}
	attrs = append(attrs, "account_id", p.AccountID, "amount", p.Amount, "currency", p.Currency)

	if p.ResultEventID != "" { // a result was applied before
		if p.ResultStatus != string(r.Status) {
			// MOM sends one result per transfer (P§5 #13). Acting on a second,
			// different one could void a paid transfer.
			log.ErrorContext(ctx, "a second, conflicting result for the payout", append(attrs, "outcome", "failure",
				"reason", "conflicting_result", "stage", string(p.Stage), "applied_status", p.ResultStatus)...)
			return nil
		}
		return s.redelivered(ctx, p, attrs)
	}
	// A payout that isn't REQUESTED sent no command, so no result can be ours:
	// the stores' compare-and-set refuses it and raced reports unexpected_stage.
	if r.Status == contract.StatusSucceeded {
		p.Stage, p.ResultEventID, p.ResultStatus = StageSucceeded, e.EventID, string(r.Status)
		ack, err := Ack(p, s.now())
		if err != nil {
			return err
		}
		moved, err := s.store.ApplySucceeded(ctx, p.TransferID, e.EventID, ack)
		if err != nil {
			log.ErrorContext(ctx, "result not applied", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
			return err
		}
		if !moved { // applied concurrently
			return s.raced(ctx, p.TransferID, r.Status, attrs)
		}
		log.InfoContext(ctx, "payout finalized: the debit is final", append(attrs, "outcome", "success", "duplicate", false,
			"stage", string(p.Stage), "core_entry", contract.CoreEntryDebitFinal, "core_transaction_id", p.DebitTransactionID,
			"ack_event_id", ack.EventID)...)
		return nil
	}
	moved, err := s.store.MarkReleasing(ctx, p.TransferID, e.EventID, s.cfg.FirstRetry)
	if err != nil {
		log.ErrorContext(ctx, "result not applied", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return err
	}
	if !moved {
		return s.raced(ctx, p.TransferID, r.Status, attrs)
	}
	p.Stage, p.ResultEventID, p.ResultStatus = StageReleasing, e.EventID, string(r.Status)
	return s.release(ctx, p, false)
}

// raced answers a result whose payout another delivery moved first: once,
// from the stored row, never by applying it again.
func (s *Service) raced(ctx context.Context, transferID string, status contract.Status, attrs []any) error {
	log := logger.FromContext(ctx)
	p, err := s.store.Get(ctx, transferID)
	if err != nil {
		log.ErrorContext(ctx, "result not applied", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return err
	}
	switch {
	case p.ResultEventID == "":
		log.ErrorContext(ctx, "result for a payout that sent no command", append(attrs, "outcome", "failure",
			"reason", "unexpected_stage", "stage", string(p.Stage))...)
		return nil
	case p.ResultStatus != string(status):
		log.ErrorContext(ctx, "a second, conflicting result for the payout", append(attrs, "outcome", "failure",
			"reason", "conflicting_result", "stage", string(p.Stage), "applied_status", p.ResultStatus)...)
		return nil
	}
	return s.redelivered(ctx, p, attrs)
}

// redelivered answers a result applied before: the same ack again (a no-op
// in the outbox), or, if the void isn't settled yet, another void attempt.
func (s *Service) redelivered(ctx context.Context, p Payout, attrs []any) error {
	log := logger.FromContext(ctx)
	if p.Stage == StageReleasing {
		return s.release(ctx, p, true)
	}
	ack, err := Ack(p, s.now())
	if err != nil {
		log.ErrorContext(ctx, "result for a payout in an unexpected stage", append(attrs, "outcome", "failure",
			"reason", "unexpected_stage", "stage", string(p.Stage))...)
		return nil
	}
	if err := s.store.EnsureAck(ctx, ack); err != nil {
		log.ErrorContext(ctx, "result not applied", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return err
	}
	log.InfoContext(ctx, "result already applied", append(attrs, "outcome", "success", "duplicate", true, "stage", string(p.Stage),
		"ack_event_id", ack.EventID)...)
	return nil
}

// ResumeReleases retries every due RELEASING payout's void once (job
// payout_release_resume).
func (s *Service) ResumeReleases(ctx context.Context) error {
	due, err := s.store.ListReleasingDue(ctx, s.cfg.BatchSize)
	if err != nil {
		logger.FromContext(ctx).ErrorContext(ctx, "release resume failed", "event", "payout.result_applied", "outcome", "failure",
			"reason", "pg_error", "error", err)
		return err
	}
	for _, p := range due {
		if ctx.Err() != nil {
			return nil
		}
		if err := s.release(ctx, p, true); err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}

// release makes one void attempt for a RELEASING payout and records it.
func (s *Service) release(ctx context.Context, p Payout, retry bool) error {
	log := logger.FromContext(ctx)
	start := s.now()
	a, callErr := s.ledger.Void(ctx, VoidCall{DebitTransactionID: p.DebitTransactionID, TransferID: p.TransferID, TraceID: p.TraceID})
	v, why := Classify(a, callErr)
	attrs := []any{"event", "payout.result_applied", "transfer_id", p.TransferID, "status", p.ResultStatus,
		"result_event_id", p.ResultEventID, "account_id", p.AccountID, "amount", p.Amount, "currency", p.Currency,
		"duplicate", retry, "attempt", p.ReleaseAttempts + 1, "http_status", a.HTTPStatus,
		"duration_ms", float64(s.now().Sub(start).Microseconds()) / 1000}
	pgFail := func(err error) error {
		log.ErrorContext(ctx, "result not applied", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return err
	}
	if v == Settled {
		p.Stage, p.VoidTransactionID = StageReleased, a.TransactionID
		ack, err := Ack(p, s.now())
		if err != nil {
			return pgFail(err)
		}
		moved, err := s.store.MarkReleased(ctx, p.TransferID, a.TransactionID, ack)
		if err != nil {
			return pgFail(err)
		}
		if !moved { // released concurrently: its ack is in the outbox
			log.InfoContext(ctx, "result already applied", append(attrs, "outcome", "success", "stage", string(StageReleased))...)
			return nil
		}
		log.InfoContext(ctx, "payout released: the debit is voided", append(attrs, "outcome", "success", "stage", string(p.Stage),
			"core_entry", contract.CoreEntryVoid, "core_transaction_id", a.TransactionID, "ack_event_id", ack.EventID)...)
		return nil
	}
	// Not settled. The money stays in payout_clearing until it is: retry
	// with the same key. A refusal of the void is never "done" either.
	delay := s.backoff(p.ReleaseAttempts)
	if err := s.store.RescheduleRelease(ctx, p.TransferID, delay); err != nil {
		return pgFail(err)
	}
	attrs = append(attrs, "outcome", "failure", "dependency", "ledger-api", "stage", string(StageReleasing), "retry_in", delay.String())
	if callErr != nil {
		attrs = append(attrs, "error", callErr)
	}
	switch {
	case v == Retry:
		log.WarnContext(ctx, "payout void not settled, retrying", append(attrs, "reason", why)...)
	case a.HTTPStatus == 400 || a.HTTPStatus == 404 || a.HTTPStatus == 422:
		// The core said no to the void itself (not_voidable: voided by hand
		// with another key; transaction_not_found): ops must look.
		log.ErrorContext(ctx, "payout void refused by the core, retrying", append(attrs, "reason", "void_refused", "refusal_code", a.Code)...)
	default:
		log.ErrorContext(ctx, "payout void rejected by ledger-api, retrying", append(attrs, "reason", why)...)
	}
	return nil
}
