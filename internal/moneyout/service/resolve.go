package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

var (
	ErrNotParked         = errors.New("resolve: the transfer isn't in NEEDS_MANUAL_REVIEW")
	ErrInvalidResolution = errors.New("resolve: invalid resolution")
)

// Resolution is an operator's verdict on a parked transfer, once the bank's
// answer is known (TRD Q3, RUNBOOK).
type Resolution struct {
	TransferID    string
	Status        contract.Status // SUCCEEDED or FAILED
	Reason        contract.Reason // FAILED only
	BankReference string          // optional: the bank's reference, if the attempt has none
	Actor         string          // who resolves it
}

// Resolve finishes a NEEDS_MANUAL_REVIEW transfer as the operator found it at
// the bank: TransferResolved (who, what) and then the terminal event, with
// its one result to the core in the same transaction, as any finish. The
// core then finalizes or voids the debit. The current attempt, if still
// open, takes the outcome.
func Resolve(ctx context.Context, store *repository.Store, r Resolution) (repository.Transfer, error) {
	log := logger.FromContext(ctx)
	base := []any{"event", "transfer.resolve", "actor", r.Actor, "status", string(r.Status)}
	if uuidPattern.MatchString(r.TransferID) {
		base = append(base, "transfer_id", r.TransferID)
	}
	if err := r.validate(); err != nil {
		log.WarnContext(ctx, "resolution refused", append(base, "outcome", "denied", "reason", "invalid_input")...)
		return repository.Transfer{}, err
	}
	var (
		t  repository.Transfer
		cs []change
	)
	now := time.Now()
	err := store.InTx(ctx, func(tx *repository.Tx) error {
		var err error
		if t, err = tx.LockTransfer(ctx, r.TransferID); err != nil {
			return err
		}
		if t.State != transfer.NeedsManualReview {
			return ErrNotParked
		}
		result := contract.TransferResult{Status: r.Status, Reason: r.Reason, BankReference: r.BankReference, Attempts: t.CurrentAttempt}
		if t.CurrentAttempt > 0 {
			a, err := tx.GetAttempt(ctx, t.ID, t.CurrentAttempt)
			if err != nil {
				return err
			}
			result.BankMiddleware, result.Rail = a.BankMiddleware, a.Rail
			if result.BankReference == "" {
				result.BankReference = a.BankReference
			} else if a.BankReference == "" {
				a.BankReference = r.BankReference
			}
			if a.Open() {
				a.Status, a.Reason, a.NextInquiryAt = string(r.Status), string(r.Reason), nil
				a.FinalAt = &now // O1.3: final by an operator's hand
			}
			if err := tx.UpdateAttempt(ctx, a); err != nil {
				return err
			}
		}
		detail, _ := json.Marshal(map[string]any{"actor": r.Actor, "status": r.Status, "reason": r.Reason,
			"bank_reference": result.BankReference, "review_reason": t.ReviewReason})
		if err := record(ctx, tx, &t, contract.EventTransferResolved, now, contract.JournalPayload{AttemptNo: t.CurrentAttempt, Detail: detail}); err != nil {
			return err
		}
		c, err := finish(ctx, tx, &t, now, result)
		cs = append(cs, c)
		return err
	})
	switch {
	case errors.Is(err, ErrNotParked):
		log.WarnContext(ctx, "resolution refused", append(base, "outcome", "denied", "reason", "not_parked", "state", string(t.State))...)
		return t, err
	case errors.Is(err, repository.ErrNotFound):
		log.WarnContext(ctx, "resolution refused", append(base, "outcome", "denied", "reason", "unknown_transfer")...)
		return t, err
	case err != nil:
		log.ErrorContext(ctx, "resolution failed", append(base, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return t, err
	}
	logChanges(ctx, cs)
	log.WarnContext(ctx, "parked transfer resolved by an operator", append(base, "outcome", "success", "reason", string(r.Reason),
		"review_reason", t.ReviewReason, "state", string(t.State))...)
	stored, _, err := store.GetTransfer(ctx, t.ID) // as committed: core_ack pending
	if err != nil {
		return t, nil
	}
	return stored, nil
}

func (r Resolution) validate() error {
	switch {
	case !uuidPattern.MatchString(r.TransferID):
		return fmt.Errorf("%w: transfer_id must be a lowercase UUID", ErrInvalidResolution)
	case r.Actor == "":
		return fmt.Errorf("%w: say who resolves it", ErrInvalidResolution)
	case r.Status != contract.StatusSucceeded && r.Status != contract.StatusFailed:
		return fmt.Errorf("%w: status must be SUCCEEDED or FAILED", ErrInvalidResolution)
	case r.Status == contract.StatusFailed && !r.Reason.Valid():
		return fmt.Errorf("%w: FAILED needs a reason (P§2.4)", ErrInvalidResolution)
	case r.Status == contract.StatusSucceeded && r.Reason != "":
		return fmt.Errorf("%w: SUCCEEDED takes no reason", ErrInvalidResolution)
	}
	return nil
}
