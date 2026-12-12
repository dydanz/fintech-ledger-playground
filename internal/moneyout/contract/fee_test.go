package contract_test

import (
	"encoding/json"
	"testing"

	"fintech-ledger-playground/internal/moneyout/contract"
)

// A bank's fee (orchestrator O3.2, T§6.3) is money like an amount, except
// that it may be zero.
func TestParseFee(t *testing.T) {
	for _, tc := range []struct {
		value, currency string
		want            int64
		ok              bool
	}{
		{"1500.00", "IDR", 1500, true},
		{"6500", "IDR", 6500, true},
		{"0.00", "IDR", 0, true},
		{"0", "IDR", 0, true},
		{"0.5", "IDR", 0, false},   // IDR has no minor unit
		{"-1.00", "IDR", 0, false}, // never negative
		{"00.00", "IDR", 0, false},
		{"1,500", "IDR", 0, false},
		{"", "IDR", 0, false},
		{"1500.00", "USD", 0, false}, // not an accepted currency
		{"0.00", "USD", 0, false},    // a zero fee too
		{"1500.00", "", 0, false},
	} {
		m, err := contract.ParseFee(contract.Amount{Value: tc.value, Currency: tc.currency})
		if (err == nil) != tc.ok || (tc.ok && (m.Amount != tc.want || m.Currency != tc.currency)) {
			t.Errorf("ParseFee(%q %q) = %+v, %v; want %d ok=%v", tc.value, tc.currency, m, err, tc.want, tc.ok)
		}
	}
}

// fee is optional and additive: a result without it reads and writes as
// before, and the model's own rules don't look at it (a bad fee is MOM's
// to ignore, never a reason to refuse the status).
func TestBankResultFeeIsOptional(t *testing.T) {
	var r contract.BankResult
	if err := json.Unmarshal([]byte(`{"status":"SUCCEEDED","retry_elsewhere":false,"reached_bank":true,"fee":{"value":"2500.00","currency":"IDR"}}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.Fee == nil || r.Fee.Value != "2500.00" || r.Fee.Currency != "IDR" || r.Validate() != nil {
		t.Fatalf("fee = %+v, validate %v", r.Fee, r.Validate())
	}
	b, _ := json.Marshal(contract.BankResult{Status: contract.StatusSucceeded, ReachedBank: true})
	if string(b) != `{"status":"SUCCEEDED","retry_elsewhere":false,"reached_bank":true}` {
		t.Fatalf("a result without a fee = %s", b)
	}
	r.Fee = &contract.Amount{Value: "oops", Currency: "XYZ"}
	if r.Validate() != nil {
		t.Fatal("a malformed fee must not make the status invalid")
	}
}
