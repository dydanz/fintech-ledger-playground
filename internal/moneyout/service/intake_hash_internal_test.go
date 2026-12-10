package service

import (
	"encoding/json"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
)

// preO1Command is a command as the core sent it before O1: no origin.
func preO1Command() contract.TransferRequested {
	return contract.TransferRequested{Command: contract.CommandDoTransfer, TransferID: "0193a1d0-0000-7000-8000-000000000001",
		Amount: contract.Amount{Value: "2500000.00", Currency: "IDR"}, Beneficiary: contract.Beneficiary{BankCode: "014", AccountNo: "0201245681"},
		RequestedAt: time.Date(2026, 12, 10, 1, 2, 3, 0, time.UTC), Metadata: json.RawMessage(`{"remark":"INV-1","core_transaction_id":"x"}`)}
}

// preO1Hash is payloadHash(preO1Command()) as computed by main at bb16a9a,
// before origin existed. A stored transfer from before O1 must hash the same
// when its command is replayed, or the replay would be a conflict.
const preO1Hash = "d94883ac51b5a3ef9ce06d3acb432b8f84abd1abca9beda7c72c0e3580a25a15"

func TestPayloadHashUnchangedWithoutOrigin(t *testing.T) {
	got, err := payloadHash(preO1Command())
	if err != nil || got != preO1Hash {
		t.Fatalf("payloadHash = %s, %v; want %s (the pre-O1 hash)", got, err, preO1Hash)
	}
}
