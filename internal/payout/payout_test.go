package payout_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/payout"
)

const (
	transferID = "0193a0c4-7b1e-7c2a-9d3e-4f5a6b7c8d9e"
	accountID  = "0193a0c4-0000-7000-8000-000000000001"
	debitID    = "0193a0c4-0000-7000-8000-0000000000aa"
)

func validRequest() payout.Request {
	return payout.Request{ClientID: "payments", TransferID: transferID, AccountID: accountID, Amount: 2_500_000, Currency: "IDR",
		Beneficiary: contract.Beneficiary{BankCode: "014", AccountNo: "0201245681"}, Metadata: json.RawMessage(`{"remark":"rent"}`)}
}

func TestRequestValidate(t *testing.T) {
	if err := validRequest().Validate(); err != nil {
		t.Fatalf("valid request: %v", err)
	}
	// The adapter's own messages, not only the contract's: a caller learns the limit.
	for want, mutate := range map[string]func(*payout.Request){
		"amount must be an integer from 1 to 1000000000000": func(r *payout.Request) { r.Amount = 0 },
		`currency "USD" is not supported`:                   func(r *payout.Request) { r.Currency = "USD" },
	} {
		r := validRequest()
		mutate(&r)
		if err := r.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	for name, mutate := range map[string]func(*payout.Request){
		"upper-case transfer_id":  func(r *payout.Request) { r.TransferID = strings.ToUpper(transferID) },
		"no transfer_id":          func(r *payout.Request) { r.TransferID = "" },
		"bad account_id":          func(r *payout.Request) { r.AccountID = "acct-1" },
		"zero amount":             func(r *payout.Request) { r.Amount = 0 },
		"negative amount":         func(r *payout.Request) { r.Amount = -5 },
		"over the core's maximum": func(r *payout.Request) { r.Amount = 1_000_000_000_001 },
		"currency not IDR":        func(r *payout.Request) { r.Currency = "USD" },
		"bank code not 3 digits":  func(r *payout.Request) { r.Beneficiary.BankCode = "14" },
		"account no with letters": func(r *payout.Request) { r.Beneficiary.AccountNo = "02012x5681" },
		"metadata not an object":  func(r *payout.Request) { r.Metadata = json.RawMessage(`["a"]`) },
		"metadata null":           func(r *payout.Request) { r.Metadata = json.RawMessage(`null`) },
		"metadata over 4 KiB":     func(r *payout.Request) { r.Metadata = json.RawMessage(`{"a":"` + strings.Repeat("x", 4096) + `"}`) },
		"reserved metadata key":   func(r *payout.Request) { r.Metadata = json.RawMessage(`{"core_transaction_id":"x"}`) },
	} {
		t.Run(name, func(t *testing.T) {
			r := validRequest()
			mutate(&r)
			if err := r.Validate(); !errors.Is(err, payout.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestRequestHash(t *testing.T) {
	a := validRequest()
	a.Metadata = json.RawMessage(`{"remark":"rent","n":12345678901234567890}`)
	b := a
	b.Metadata = json.RawMessage(`{ "n": 12345678901234567890, "remark": "rent" }`)
	if a.Hash() != b.Hash() {
		t.Fatal("key order or spacing changed the hash")
	}
	c := a
	c.Metadata = json.RawMessage(`{"remark":"rent","n":12345678901234567891}`)
	if a.Hash() == c.Hash() {
		t.Fatal("a large number lost precision")
	}
	for name, mutate := range map[string]func(*payout.Request){
		"amount":      func(r *payout.Request) { r.Amount++ },
		"account":     func(r *payout.Request) { r.AccountID = debitID },
		"beneficiary": func(r *payout.Request) { r.Beneficiary.AccountNo = "0201245682" },
		"client":      func(r *payout.Request) { r.ClientID = "ops" },
		"no metadata": func(r *payout.Request) { r.Metadata = nil },
	} {
		d := a
		mutate(&d)
		if d.Hash() == a.Hash() {
			t.Errorf("%s doesn't change the hash", name)
		}
	}
}

func TestCommand(t *testing.T) {
	created := time.Date(2026, 11, 29, 2, 15, 0, 123_456_789, time.FixedZone("WIB", 7*3600))
	p := payout.Payout{TransferID: transferID, AccountID: accountID, Amount: 2_500_000, Currency: "IDR",
		Beneficiary: contract.Beneficiary{BankCode: "014", AccountNo: "0201245681"}, Metadata: json.RawMessage(`{"remark":"rent"}`),
		DebitTransactionID: debitID, TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", CreatedAt: created}
	e, err := payout.Command(p, created.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if e.EventType != contract.EventTransferRequested || e.StreamType != contract.StreamTransfer || e.StreamID != transferID ||
		e.StreamVersion != 1 || e.TraceID != p.TraceID {
		t.Fatalf("envelope: %+v", e)
	}
	var cmd contract.TransferRequested
	if err := e.DecodePayload(&cmd); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Validate(); err != nil {
		t.Fatalf("MOM would refuse the command: %v", err)
	}
	if cmd.Amount != (contract.Amount{Value: "2500000.00", Currency: "IDR"}) || cmd.Beneficiary != p.Beneficiary ||
		!cmd.RequestedAt.Equal(created.Truncate(time.Millisecond)) || cmd.RequestedAt.Location() != time.UTC {
		t.Fatalf("command: %+v", cmd)
	}
	var meta map[string]string
	if err := json.Unmarshal(cmd.Metadata, &meta); err != nil || meta["remark"] != "rent" || meta["core_transaction_id"] != debitID || len(meta) != 2 {
		t.Fatalf("metadata = %s (%v)", cmd.Metadata, err)
	}

	p.Metadata = nil
	e, _ = payout.Command(p, created)
	_ = e.DecodePayload(&cmd)
	if string(cmd.Metadata) != `{"core_transaction_id":"`+debitID+`"}` {
		t.Fatalf("metadata without the caller's = %s", cmd.Metadata)
	}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		name string
		a    payout.Answer
		err  error
		want payout.Verdict
		why  string
	}{
		{"settled", payout.Answer{HTTPStatus: 201, TransactionID: debitID, TransactionStatus: "SETTLED"}, nil, payout.Settled, ""},
		{"201 without an id", payout.Answer{HTTPStatus: 201, TransactionStatus: "SETTLED"}, nil, payout.Rejected, "invalid_response"},
		{"201 not settled", payout.Answer{HTTPStatus: 201, TransactionID: debitID, TransactionStatus: "PENDING"}, nil, payout.Rejected, "invalid_response"},
		{"insufficient funds", payout.Answer{HTTPStatus: 422, Code: "insufficient_funds"}, nil, payout.Refused, "insufficient_funds"},
		{"frozen", payout.Answer{HTTPStatus: 422, Code: "account_frozen"}, nil, payout.Refused, "account_frozen"},
		{"no such account", payout.Answer{HTTPStatus: 404, Code: "account_not_found"}, nil, payout.Refused, "account_not_found"},
		{"invalid input", payout.Answer{HTTPStatus: 400, Code: "invalid_input"}, nil, payout.Refused, "invalid_input"},
		{"currency", payout.Answer{HTTPStatus: 400, Code: "currency_unsupported"}, nil, payout.Refused, "currency_unsupported"},
		// Not a known refusal: never final (a wrong URL's 404, a new code).
		{"an unknown 422", payout.Answer{HTTPStatus: 422, Code: "something_new"}, nil, payout.Rejected, "core_rejected"},
		{"a route 404", payout.Answer{HTTPStatus: 404, Code: "not_found"}, nil, payout.Rejected, "core_rejected"},
		{"a 404 without a body", payout.Answer{HTTPStatus: 404}, nil, payout.Rejected, "core_rejected"},
		// The key was used for another debit: money may have moved under it. Never "refused".
		{"key reused", payout.Answer{HTTPStatus: 422, Code: "idempotency_key_reused"}, nil, payout.Rejected, "core_rejected"},
		{"bad token", payout.Answer{HTTPStatus: 401, Code: "unauthorized"}, nil, payout.Rejected, "core_rejected"},
		{"no grant", payout.Answer{HTTPStatus: 403, Code: "forbidden"}, nil, payout.Rejected, "core_rejected"},
		{"pending", payout.Answer{HTTPStatus: 202, TransactionID: debitID, TransactionStatus: "PENDING"}, nil, payout.Retry, "ledger_pending"},
		{"in progress", payout.Answer{HTTPStatus: 409, Code: "request_in_progress"}, nil, payout.Retry, "ledger_pending"},
		{"throttled", payout.Answer{HTTPStatus: 429}, nil, payout.Retry, "ledger_unavailable"},
		{"unavailable", payout.Answer{HTTPStatus: 503, Code: "ledger_unavailable"}, nil, payout.Retry, "ledger_unavailable"},
		{"500", payout.Answer{HTTPStatus: 500}, nil, payout.Retry, "ledger_unavailable"},
		{"no answer", payout.Answer{}, errors.New("dial tcp: connection refused"), payout.Retry, "ledger_unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			v, why := payout.Classify(c.a, c.err)
			if v != c.want || why != c.why {
				t.Fatalf("Classify = %v %q, want %v %q", v, why, c.want, c.why)
			}
		})
	}
}
