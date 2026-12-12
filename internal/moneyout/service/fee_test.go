//go:build integration

package service_test

import (
	"testing"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

func withFee(r contract.BankResult, value, currency string) contract.BankResult {
	r.Fee = &contract.Amount{Value: value, Currency: currency}
	return r
}

func (e *denv) attempt(id string, no int) repository.Attempt {
	e.t.Helper()
	for _, a := range e.attempts(id) {
		if a.AttemptNo == no {
			return a
		}
	}
	e.t.Fatalf("%s has no attempt %d", id, no)
	return repository.Attempt{}
}

// O3.2 (T§6.3): the fee a bank reports is stored on the attempt as
// actual_fee, from any answer (a bank event, the synchronous answer or an
// inquiry, zero included), and the success's cost is that fee.
func TestBankEventWithFeeAccepted(t *testing.T) {
	e := newDispatchEnv(t, dopts{})
	e.banks["bmw-a"].answers = []contract.BankResult{accepted}
	e.banks["bmw-a"].inquiry = processing
	id := e.receiveAt("022", "750965.00")
	e.drive(id, transfer.Accepted, transfer.Processing)
	if err := e.dispatch.ReceiveBankEvent(e.ctx, bankEvent(t, id, e.attempts(id)[0].RequestID, "bmw-a", withFee(succeeded, "1500.00", "IDR"))); err != nil {
		t.Fatal(err)
	}
	e.drive(id, transfer.Succeeded)
	if a := e.attempt(id, 1); a.ActualFee == nil || *a.ActualFee != 1500 || a.FeeCurrency != "IDR" {
		t.Fatalf("attempt fee = %v %q, want 1500 IDR", a.ActualFee, a.FeeCurrency)
	}
	e.wantEvent("transfer.state_change", map[string]any{"transfer_id": id, "to_state": "SUCCEEDED", "cost": float64(1500)})

	// The synchronous answer, with a zero fee.
	e.banks["bmw-a"].answers = []contract.BankResult{withFee(succeeded, "0.00", "IDR")}
	sync := e.receiveAt("022", "100000.00")
	e.drive(sync, transfer.Succeeded)
	if a := e.attempt(sync, 1); a.ActualFee == nil || *a.ActualFee != 0 || a.FeeCurrency != "IDR" {
		t.Fatalf("synchronous fee = %v %q, want 0 IDR", a.ActualFee, a.FeeCurrency)
	}

	// An inquiry's answer.
	e.banks["bmw-a"].answers = []contract.BankResult{accepted}
	e.banks["bmw-a"].inquiry = withFee(succeeded, "2900", "IDR")
	inq := e.receiveAt("022", "200000.00")
	e.drive(inq, transfer.Succeeded)
	if a := e.attempt(inq, 1); a.ActualFee == nil || *a.ActualFee != 2900 || a.FeeCurrency != "IDR" {
		t.Fatalf("inquired fee = %v %q, want 2900 IDR", a.ActualFee, a.FeeCurrency)
	}
	if n := len(e.events("transfer.fee")); n != 0 {
		t.Fatalf("%d transfer.fee refusals for good fees", n)
	}
}

// A fee in another currency than the transfer's, or not money at all, is
// logged and ignored: the status still applies (T§6.3).
func TestFeeInOtherCurrencyRefused(t *testing.T) {
	e := newDispatchEnv(t, dopts{})
	e.banks["bmw-a"].answers = []contract.BankResult{accepted}
	e.banks["bmw-a"].inquiry = processing
	id := e.receiveAt("022", "750965.00")
	e.drive(id, transfer.Accepted, transfer.Processing)
	if err := e.dispatch.ReceiveBankEvent(e.ctx, bankEvent(t, id, e.attempts(id)[0].RequestID, "bmw-a", withFee(succeeded, "1.50", "USD"))); err != nil {
		t.Fatal(err)
	}
	e.drive(id, transfer.Succeeded)
	e.oneResult(id, contract.StatusSucceeded, "", "bmw-a")
	if a := e.attempt(id, 1); a.ActualFee != nil || a.FeeCurrency != "" {
		t.Fatalf("a USD fee on an IDR transfer was stored: %v %q", *a.ActualFee, a.FeeCurrency)
	}
	e.wantEvent("transfer.fee", map[string]any{"outcome": "denied", "reason": "currency_mismatch", "transfer_id": id,
		"attempt_no": float64(1), "bank_middleware": "bmw-a", "fee_currency": "USD", "currency": "IDR", "level": "warn"})

	e.banks["bmw-a"].answers = []contract.BankResult{withFee(succeeded, "-5", "IDR")}
	bad := e.receiveAt("022", "100000.00")
	e.drive(bad, transfer.Succeeded)
	if a := e.attempt(bad, 1); a.ActualFee != nil {
		t.Fatalf("a malformed fee was stored: %v", *a.ActualFee)
	}
	e.wantEvent("transfer.fee", map[string]any{"outcome": "denied", "reason": "invalid_fee", "transfer_id": bad, "bank_middleware": "bmw-a"})
}
