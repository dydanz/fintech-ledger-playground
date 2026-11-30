//go:build integration

package service_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

const coreDebit = "01a1d000-0000-7000-8000-00000000c0de" // command()'s metadata.core_transaction_id

// finished drives a transfer from the core (with core_transaction_id) to a
// terminal state, with its core_ack pending.
func (e *denv) finished(bank contract.BankResult, want transfer.State) string {
	e.t.Helper()
	e.banks["bmw-a"].answers = []contract.BankResult{bank}
	id := uuid.Must(uuid.NewV7()).String()
	if _, _, err := e.intake.Receive(e.ctx, command(e.t, id, "750965.00")); err != nil {
		e.t.Fatal(err)
	}
	if tr := e.drive(id, want); tr.CoreAck != "pending" {
		e.t.Fatalf("core_ack = %s before the ack", tr.CoreAck)
	}
	return id
}

func ack(t *testing.T, transferID, entry, coreTx string) contract.Envelope {
	t.Helper()
	ev, err := contract.NewEvent(contract.EventTransferAcknowledged, contract.StreamTransfer, transferID, 2, time.Now(), "",
		contract.TransferAcknowledged{TransferID: transferID, ResultEventID: uuid.NewString(), CoreEntry: entry, CoreTransactionID: coreTx})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

// P§3.4a #4: a transfer is complete once MOM records the core's ack.
func TestCoreAckCompletesTransfer(t *testing.T) {
	e := newDispatchEnv(t, dopts{})
	acks := service.NewCoreAcks(e.store)
	for _, c := range []struct {
		bank   contract.BankResult
		state  transfer.State
		entry  string
		coreTx string
	}{
		{succeeded, transfer.Succeeded, contract.CoreEntryDebitFinal, coreDebit},
		{invalidAcct, transfer.Failed, contract.CoreEntryVoid, "01a1d000-0000-7000-8000-0000000000f0"},
	} {
		id := e.finished(c.bank, c.state)
		before, _, _ := e.store.GetTransfer(e.ctx, id)
		a := ack(t, id, c.entry, c.coreTx)
		if err := acks.Receive(e.ctx, a); err != nil {
			t.Fatal(err)
		}
		tr, _, _ := e.store.GetTransfer(e.ctx, id)
		if tr.CoreAck != "done" || tr.CoreAckEntry != c.entry || tr.CoreAckTransactionID != c.coreTx || tr.CoreAckedAt == nil ||
			tr.State != c.state || tr.Version != before.Version+1 {
			t.Fatalf("%s: transfer %+v", c.entry, tr)
		}
		j := e.journal(id)
		if j[len(j)-1] != contract.EventCoreAcknowledged {
			t.Fatalf("journal = %v", j)
		}
		e.wantEvent("transfer.core_ack", map[string]any{"outcome": "success", "transfer_id": id, "core_entry": c.entry,
			"core_transaction_id": c.coreTx, "duplicate": false})

		// Redelivered (the relay is at least once): nothing changes.
		if err := acks.Receive(e.ctx, a); err != nil {
			t.Fatal(err)
		}
		if again, _, _ := e.store.GetTransfer(e.ctx, id); again.Version != tr.Version || len(e.journal(id)) != len(j) {
			t.Fatalf("a redelivered ack changed the transfer: v%d → v%d", tr.Version, again.Version)
		}
		e.wantEvent("transfer.core_ack", map[string]any{"outcome": "success", "transfer_id": id, "duplicate": true})

		// The same ack under another event id (re-sent after a purge): done already, nothing journaled.
		e.logs.Reset()
		if err := acks.Receive(e.ctx, ack(t, id, c.entry, c.coreTx)); err != nil {
			t.Fatal(err)
		}
		if again, _, _ := e.store.GetTransfer(e.ctx, id); again.Version != tr.Version || len(e.journal(id)) != len(j) {
			t.Fatalf("a re-sent ack changed the transfer: v%d → v%d", tr.Version, again.Version)
		}
		e.wantEvent("transfer.core_ack", map[string]any{"outcome": "success", "transfer_id": id, "duplicate": true})
	}
}

// An ack that doesn't match the transfer's outcome is never recorded: a VOID
// for a transfer the bank paid means the core returned money that left.
func TestMismatchedCoreAckIsNotRecorded(t *testing.T) {
	e := newDispatchEnv(t, dopts{})
	acks := service.NewCoreAcks(e.store)
	ok := e.finished(succeeded, transfer.Succeeded)
	failed := e.finished(invalidAcct, transfer.Failed)
	for name, a := range map[string]contract.Envelope{
		"VOID for SUCCEEDED":         ack(t, ok, contract.CoreEntryVoid, uuid.NewString()),
		"DEBIT_FINAL for FAILED":     ack(t, failed, contract.CoreEntryDebitFinal, coreDebit),
		"DEBIT_FINAL, another debit": ack(t, ok, contract.CoreEntryDebitFinal, uuid.NewString()),
	} {
		e.logs.Reset()
		if err := acks.Receive(e.ctx, a); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		e.wantEvent("transfer.core_ack", map[string]any{"outcome": "failure", "reason": "mismatch", "level": "error"})
		// Redelivered, it's the same occurrence: logged once, so the alert counts it once.
		e.logs.Reset()
		if err := acks.Receive(e.ctx, a); err != nil {
			t.Fatalf("%s again: %v", name, err)
		}
		if n := len(e.events("transfer.core_ack")); n != 1 {
			t.Fatalf("%s redelivered: %d events", name, n)
		}
		e.wantEvent("transfer.core_ack", map[string]any{"outcome": "success", "duplicate": true})
	}
	for _, id := range []string{ok, failed} {
		if tr, _, _ := e.store.GetTransfer(e.ctx, id); tr.CoreAck != "pending" {
			t.Fatalf("%s core_ack = %s after mismatched acks", id, tr.CoreAck)
		}
	}
	// The right ack still completes it afterwards.
	if err := acks.Receive(e.ctx, ack(t, ok, contract.CoreEntryDebitFinal, coreDebit)); err != nil {
		t.Fatal(err)
	}
	if tr, _, _ := e.store.GetTransfer(e.ctx, ok); tr.CoreAck != "done" {
		t.Fatalf("core_ack = %s", tr.CoreAck)
	}
}

func TestCoreAckRefusals(t *testing.T) {
	e := newDispatchEnv(t, dopts{})
	acks := service.NewCoreAcks(e.store)
	open := e.receiveAt("022", "750965.00") // RECEIVED: no result sent yet
	bad, _ := contract.NewEvent(contract.EventTransferSucceeded, contract.StreamTransfer, open, 2, time.Now(), "", map[string]string{"x": "y"})
	badID := ack(t, open, contract.CoreEntryDebitFinal, coreDebit)
	badID.EventID = "not-a-uuid"
	for _, c := range []struct {
		name   string
		ev     contract.Envelope
		reason string
	}{
		{"unknown transfer", ack(t, uuid.NewString(), contract.CoreEntryDebitFinal, coreDebit), "unknown_transfer"},
		{"wrong event type", bad, "invalid_input"},
		{"unknown core entry", ack(t, open, "CREDIT", coreDebit), "invalid_input"},
		{"no core transaction", ack(t, open, contract.CoreEntryVoid, ""), "invalid_input"},
		{"event id not a UUID", badID, "invalid_input"},
	} {
		e.logs.Reset()
		if err := acks.Receive(e.ctx, c.ev); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		e.wantEvent("transfer.core_ack", map[string]any{"outcome": "denied", "reason": c.reason, "level": "warn"})
	}
	e.logs.Reset()
	if err := acks.Receive(e.ctx, ack(t, open, contract.CoreEntryDebitFinal, coreDebit)); err != nil {
		t.Fatal(err)
	}
	e.wantEvent("transfer.core_ack", map[string]any{"outcome": "failure", "reason": "not_terminal", "level": "error"})
	if tr, _, _ := e.store.GetTransfer(e.ctx, open); tr.CoreAck != "none" {
		t.Fatalf("core_ack = %s on an open transfer", tr.CoreAck)
	}
}

// wantEvent fails unless some logged event has every field in fields.
func (e *env) wantEvent(name string, fields map[string]any) {
	e.t.Helper()
	for _, r := range e.events(name) {
		ok := true
		for k, v := range fields {
			if r[k] != v {
				ok = false
				break
			}
		}
		if ok {
			return
		}
	}
	e.t.Fatalf("no %s with %v in:\n%s", name, fields, e.logs)
}
