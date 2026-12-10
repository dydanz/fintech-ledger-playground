package contract_test

import (
	"errors"
	"strings"
	"testing"

	"fintech-ledger-playground/internal/moneyout/contract"
)

// TestOriginValidate covers origin's own checks (T§7.4): every field is
// optional, a class must be one the contract names, a client id is short and
// plain.
func TestOriginValidate(t *testing.T) {
	for name, o := range map[string]contract.Origin{
		"empty":       {},
		"client only": {ClientID: "payments"},
		"instant":     {ClientID: "payments", ServiceClass: "instant"},
		"standard":    {ServiceClass: "standard"},
		"high_value":  {ServiceClass: "high_value"},
		"hint":        {ClientID: "ops-1", RoutingHint: &contract.RoutingHint{PreferBankMiddleware: "bank-middleware-a"}},
		"64 chars":    {ClientID: strings.Repeat("a", 64)},
	} {
		if err := o.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, o := range map[string]contract.Origin{
		"unknown class":   {ServiceClass: "express"},
		"class case":      {ServiceClass: "Instant"},
		"client too long": {ClientID: strings.Repeat("a", 65)},
		"client upper":    {ClientID: "Payments"},
		"client space":    {ClientID: "pay ments"},
		"hint empty":      {RoutingHint: &contract.RoutingHint{}},
		"hint bad name":   {RoutingHint: &contract.RoutingHint{PreferBankMiddleware: "Bank A"}},
	} {
		if err := o.Validate(); !errors.Is(err, contract.ErrInvalidCommand) {
			t.Errorf("%s: %v, want ErrInvalidCommand", name, err)
		}
	}
}

// A command's origin is validated with the command.
func TestCommandValidatesOrigin(t *testing.T) {
	p := contract.TransferRequested{Command: contract.CommandDoTransfer, TransferID: "01a1d000-0000-7000-8000-000000000001",
		Amount: contract.Amount{Value: "100", Currency: "IDR"}, Beneficiary: contract.Beneficiary{BankCode: "014", AccountNo: "0201245681"}}
	p.RequestedAt = p.RequestedAt.AddDate(2026, 0, 0)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	p.Origin = &contract.Origin{ServiceClass: "express"}
	if err := p.Validate(); !errors.Is(err, contract.ErrInvalidCommand) {
		t.Fatalf("unknown class: %v", err)
	}
}
