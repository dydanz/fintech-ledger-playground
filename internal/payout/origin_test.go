package payout_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/payout"
)

// O1.2: the command carries origin: the caller always, the class only when
// the caller asked for one (MOM derives it otherwise).
func TestPayoutCommandCarriesOrigin(t *testing.T) {
	created := time.Date(2026, 12, 10, 2, 15, 0, 0, time.UTC)
	p := payout.Payout{TransferID: transferID, ClientID: "payments", AccountID: accountID, Amount: 2_500_000, Currency: "IDR",
		Beneficiary: contract.Beneficiary{BankCode: "014", AccountNo: "0201245681"}, DebitTransactionID: debitID, CreatedAt: created,
		ServiceClass: "high_value"}
	decode := func(p payout.Payout) (contract.TransferRequested, string) {
		t.Helper()
		e, err := payout.Command(p, created)
		if err != nil {
			t.Fatal(err)
		}
		var cmd contract.TransferRequested
		if err := e.DecodePayload(&cmd); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Validate(); err != nil {
			t.Fatalf("MOM would refuse the command: %v", err)
		}
		return cmd, string(e.Payload)
	}
	cmd, _ := decode(p)
	if cmd.Origin == nil || *cmd.Origin != (contract.Origin{ClientID: "payments", ServiceClass: "high_value"}) {
		t.Fatalf("origin = %+v", cmd.Origin)
	}
	p.ServiceClass = ""
	cmd, raw := decode(p)
	if cmd.Origin == nil || *cmd.Origin != (contract.Origin{ClientID: "payments"}) {
		t.Fatalf("origin without a class = %+v", cmd.Origin)
	}
	if want := `"origin":{"client_id":"payments"}`; !strings.Contains(raw, want) {
		t.Fatalf("payload %s doesn't contain %s", raw, want)
	}
}

// O1.2: service_class is optional, and one of the contract's classes.
func TestPayoutServiceClassValidated(t *testing.T) {
	for _, c := range []string{"", "instant", "standard", "high_value"} {
		r := validRequest()
		r.ServiceClass = c
		if err := r.Validate(); err != nil {
			t.Errorf("%q: %v", c, err)
		}
	}
	for _, c := range []string{"express", "Instant", " instant"} {
		r := validRequest()
		r.ServiceClass = c
		if err := r.Validate(); !errors.Is(err, payout.ErrInvalid) {
			t.Errorf("%q: %v, want ErrInvalid", c, err)
		}
	}
}

// preO12Hash is validRequest().Hash() as main computed it at bb16a9a,
// before service_class existed: a caller retrying a payout made before O1.2
// must still get a replay, not a conflict.
const preO12Hash = "0a905ef48bf51e0b3c3d555777c0ee8f0d20ee7d9122067b5bcee674ebedfeef"

func TestPayoutHashUnchangedWithoutClass(t *testing.T) {
	r := validRequest()
	if got := r.Hash(); got != preO12Hash {
		t.Fatalf("hash = %s, want the pre-O1.2 %s", got, preO12Hash)
	}
	r.ServiceClass = "instant"
	if r.Hash() == preO12Hash {
		t.Fatal("asking for a class doesn't change the hash: a retry with another class would replay")
	}
	s := r
	s.ServiceClass = "standard"
	if s.Hash() == r.Hash() {
		t.Fatal("two classes hash the same")
	}
}
