package service

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// CoreAcks applies the core's acknowledgements from money-out.core-acks.v1
// (T§3.4): a transfer is complete only once its result's core entry is
// recorded (P§3.4a #4). Every instance consumes; the group spreads the
// partitions.
type CoreAcks struct {
	store *repository.Store
	now   func() time.Time
}

func NewCoreAcks(store *repository.Store) *CoreAcks { return &CoreAcks{store: store, now: time.Now} }

// errAckSkip ends the transaction early with nothing to change but the
// processed mark (a refusal, a mismatch, a duplicate).
var errAckSkip = errors.New("core ack: skip")

// Receive records one acknowledgement. It returns an error only when the
// database failed, so the consumer retries; anything else is logged once and
// skipped.
func (c *CoreAcks) Receive(ctx context.Context, e contract.Envelope) error {
	log := logger.FromContext(ctx)
	var a contract.TransferAcknowledged
	// event_id must be a UUID: processed_events would refuse it, and the
	// consumer would retry that database error forever.
	if e.EventType != contract.EventTransferAcknowledged || !uuidPattern.MatchString(e.EventID) || e.DecodePayload(&a) != nil ||
		!uuidPattern.MatchString(a.TransferID) ||
		(a.CoreEntry != contract.CoreEntryDebitFinal && a.CoreEntry != contract.CoreEntryVoid) || a.CoreTransactionID == "" {
		log.WarnContext(ctx, "core acknowledgement refused", "event", "transfer.core_ack", "outcome", "denied", "reason", "invalid_input",
			"event_id", e.EventID, "event_type", e.EventType)
		return nil
	}
	attrs := []any{"event", "transfer.core_ack", "transfer_id", a.TransferID, "core_entry", a.CoreEntry,
		"core_transaction_id", a.CoreTransactionID, "result_event_id", a.ResultEventID, "event_id", e.EventID}
	var outcome func()
	err := c.store.InTx(ctx, func(tx *repository.Tx) error {
		first, err := tx.MarkProcessed(ctx, e.EventID, contract.TopicCoreAcks)
		if err != nil {
			return err
		}
		if !first {
			outcome = func() {
				log.InfoContext(ctx, "core acknowledgement already recorded", append(attrs, "outcome", "success", "duplicate", true)...)
			}
			return errAckSkip
		}
		t, err := tx.LockTransfer(ctx, a.TransferID)
		if errors.Is(err, repository.ErrNotFound) {
			outcome = func() {
				log.WarnContext(ctx, "core acknowledgement refused", append(attrs, "outcome", "denied", "reason", "unknown_transfer")...)
			}
			return nil // keep the processed mark
		}
		if err != nil {
			return err
		}
		attrs = append(attrs, "state", string(t.State))
		want := map[transfer.State]string{transfer.Succeeded: contract.CoreEntryDebitFinal, transfer.Failed: contract.CoreEntryVoid}[t.State]
		switch {
		case want == "":
			outcome = func() {
				log.ErrorContext(ctx, "core acknowledged a transfer that has no result", append(attrs, "outcome", "failure", "reason", "not_terminal")...)
			}
			return nil
		case a.CoreEntry != want || (want == contract.CoreEntryDebitFinal && t.CoreTransactionID != "" && a.CoreTransactionID != t.CoreTransactionID):
			// A VOID for a paid transfer gave money back that left; a
			// DEBIT_FINAL for a failed one kept money that never left.
			outcome = func() {
				log.ErrorContext(ctx, "core acknowledgement doesn't match the transfer", append(attrs, "outcome", "failure", "reason", "mismatch",
					"want_core_entry", want, "debit_transaction_id", t.CoreTransactionID)...)
			}
			return nil
		}
		done, err := tx.SetCoreAckDone(ctx, t.ID, a.CoreEntry, a.CoreTransactionID)
		if err != nil {
			return err
		}
		if !done { // acknowledged before, under another event id
			outcome = func() {
				log.InfoContext(ctx, "core acknowledgement already recorded", append(attrs, "outcome", "success", "duplicate", true)...)
			}
			return nil
		}
		detail, _ := json.Marshal(a)
		if err := record(ctx, tx, &t, contract.EventCoreAcknowledged, c.now(), contract.JournalPayload{Detail: detail}); err != nil {
			return err
		}
		outcome = func() {
			log.InfoContext(ctx, "core acknowledged the transfer", append(attrs, "outcome", "success", "duplicate", false, "version", t.Version)...)
		}
		return nil
	})
	if err != nil && !errors.Is(err, errAckSkip) {
		log.ErrorContext(ctx, "core acknowledgement not recorded", append(attrs, "outcome", "failure", "reason", "pg_error", "error", err)...)
		return err
	}
	if outcome != nil {
		outcome()
	}
	return nil
}
