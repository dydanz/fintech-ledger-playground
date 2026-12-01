//go:build integration

package service_test

import (
	"errors"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// parked drives a transfer to NEEDS_MANUAL_REVIEW at the inquiry deadline.
func (e *denv) parked() string {
	e.t.Helper()
	e.banks["bmw-a"].answers = []contract.BankResult{processing}
	e.banks["bmw-a"].inquiry = processing
	id := e.receiveAt("022", "750965.00")
	e.drive(id, transfer.NeedsManualReview)
	return id
}

// RUNBOOK, NEEDS_MANUAL_REVIEW: once ops knows the bank's answer, they
// resolve the transfer. It finishes like any other: one result to the core,
// journaled, with who resolved it (TransferResolved).
func TestResolveParkedTransfer(t *testing.T) {
	for _, c := range []struct {
		status  contract.Status
		reason  contract.Reason
		state   transfer.State
		attempt string
	}{
		{contract.StatusSucceeded, "", transfer.Succeeded, "SUCCEEDED"},
		{contract.StatusFailed, contract.ReasonBankRejected, transfer.Failed, "FAILED"},
	} {
		t.Run(string(c.status), func(t *testing.T) {
			e := newDispatchEnv(t, dopts{inquiryFor: 300 * time.Millisecond})
			id := e.parked()
			tr, err := service.Resolve(e.ctx, e.store, service.Resolution{TransferID: id, Status: c.status, Reason: c.reason,
				BankReference: "BANK-REF-9", Actor: "ops-alice"})
			if err != nil || tr.State != c.state || tr.CoreAck != "pending" {
				t.Fatalf("resolve: %+v %v", tr, err)
			}
			r := e.oneResult(id, c.status, c.reason, "bmw-a")
			if r.BankReference != "BANK-REF-9" || r.Rail != "BIFAST" {
				t.Fatalf("result %+v", r)
			}
			j := e.journal(id)
			if j[len(j)-2] != contract.EventTransferResolved || j[len(j)-1] != map[contract.Status]string{contract.StatusSucceeded: contract.EventTransferSucceeded,
				contract.StatusFailed: contract.EventTransferFailed}[c.status] {
				t.Fatalf("journal %v", j)
			}
			if as := e.attempts(id); as[len(as)-1].Status != c.attempt || as[len(as)-1].BankReference != "BANK-REF-9" {
				t.Fatalf("attempt %+v", as[len(as)-1])
			}
			e.wantEvent("transfer.resolve", map[string]any{"outcome": "success", "transfer_id": id, "status": string(c.status),
				"actor": "ops-alice", "level": "warn"})
		})
	}
}

func TestResolveRefusals(t *testing.T) {
	e := newDispatchEnv(t, dopts{})
	open := e.receiveAt("022", "750965.00")
	e.drive(open, transfer.Succeeded)
	if _, err := service.Resolve(e.ctx, e.store, service.Resolution{TransferID: open, Status: contract.StatusFailed,
		Reason: contract.ReasonOther, Actor: "ops"}); !errors.Is(err, service.ErrNotParked) {
		t.Fatalf("a terminal transfer: %v", err)
	}
	e.wantEvent("transfer.resolve", map[string]any{"outcome": "denied", "reason": "not_parked"})
	if len(e.results(open)) != 1 {
		t.Fatal("a refused resolution sent a result")
	}
	for name, r := range map[string]service.Resolution{
		"no actor":           {TransferID: open, Status: contract.StatusSucceeded},
		"not final":          {TransferID: open, Status: contract.StatusProcessing, Actor: "ops"},
		"FAILED, no reason":  {TransferID: open, Status: contract.StatusFailed, Actor: "ops"},
		"unknown reason":     {TransferID: open, Status: contract.StatusFailed, Reason: "OOPS", Actor: "ops"},
		"SUCCEEDED + reason": {TransferID: open, Status: contract.StatusSucceeded, Reason: contract.ReasonOther, Actor: "ops"},
		"bad id":             {TransferID: "x", Status: contract.StatusSucceeded, Actor: "ops"},
	} {
		if _, err := service.Resolve(e.ctx, e.store, r); !errors.Is(err, service.ErrInvalidResolution) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
