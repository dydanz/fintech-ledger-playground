//go:build integration

package payout_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/payout"
)

// O1.2: a payout that stays DEBITING and is debited later by the resume
// job sends the class its caller asked for: the class is stored, not only
// held by the request.
func TestResumedDebitKeepsClass(t *testing.T) {
	e := newEnv(t)
	acct := e.account(5_000_000)
	r := e.request(acct, 2_500_000)
	r.ServiceClass = "high_value"
	e.inject(faultLost503)
	if p, _, err := e.svc.Request(e.ctx, r); err != nil || p.Stage != payout.StageDebiting {
		t.Fatalf("first attempt: %+v %v", p, err)
	}
	if got := e.int(`SELECT count(*) FROM payout.payouts WHERE transfer_id = $1 AND service_class = 'high_value'`, r.TransferID); got != 1 {
		t.Fatalf("stored class rows = %d", got)
	}
	time.Sleep(20 * time.Millisecond)
	if err := e.svc.Resume(e.ctx); err != nil {
		t.Fatal(err)
	}
	cmds := e.commands(r.TransferID)
	if len(cmds) != 1 || cmds[0].Origin == nil || *cmds[0].Origin != (contract.Origin{ClientID: "payments", ServiceClass: "high_value"}) {
		t.Fatalf("commands = %+v", cmds)
	}

	// Without a class: NULL in the table, client only in the command.
	plain := e.request(acct, 1_000)
	if p, _, err := e.svc.Request(e.ctx, plain); err != nil || p.Stage != payout.StageRequested {
		t.Fatalf("plain: %+v %v", p, err)
	}
	if got := e.int(`SELECT count(*) FROM payout.payouts WHERE transfer_id = $1 AND service_class IS NULL`, plain.TransferID); got != 1 {
		t.Fatalf("NULL class rows = %d", got)
	}
	if cmds := e.commands(plain.TransferID); len(cmds) != 1 || *cmds[0].Origin != (contract.Origin{ClientID: "payments"}) {
		t.Fatalf("plain commands = %+v", cmds)
	}
}

// O1.2: the API takes service_class, refuses an unknown one with
// invalid_input before any money moves, and a retry with another class is
// transfer_id_reused.
func TestPayoutAPIServiceClass(t *testing.T) {
	e := newEnv(t)
	acct := e.account(5_000)
	id := uuid.NewString()
	body := func(class string) string {
		return `{"transfer_id":"` + id + `","account_id":"` + acct + `","amount":1000,"currency":"IDR",` +
			`"beneficiary":{"bank_code":"014","account_no":"0201245681"}` + class + `}`
	}
	if w := e.http("POST", "/internal/v1/payouts", paymentsToken, body(`,"service_class":"express"`)); w.Code != 400 ||
		jsonField(t, w, "error", "code") != "invalid_input" {
		t.Fatalf("unknown class: %d %s", w.Code, w.Body)
	}
	e.wantEvent("payout.request", map[string]any{"outcome": "denied", "reason": "invalid_input", "level": "warn"})
	if e.balance(acct) != 5_000 {
		t.Fatal("money moved for a refused request")
	}
	if w := e.http("POST", "/internal/v1/payouts", paymentsToken, body(`,"service_class":"standard"`)); w.Code != 201 {
		t.Fatalf("standard: %d %s", w.Code, w.Body)
	}
	if w := e.http("POST", "/internal/v1/payouts", paymentsToken, body(`,"service_class":"standard"`)); w.Code != 201 {
		t.Fatalf("same retry: %d %s", w.Code, w.Body)
	}
	for name, b := range map[string]string{"other class": body(`,"service_class":"instant"`), "class dropped": body("")} {
		if w := e.http("POST", "/internal/v1/payouts", paymentsToken, b); w.Code != 409 ||
			!strings.Contains(w.Body.String(), "transfer_id_reused") {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if cmds := e.commands(id); len(cmds) != 1 || cmds[0].Origin.ServiceClass != "standard" {
		t.Fatalf("commands = %+v", cmds)
	}
}

// O4.4, T§7.3, Q8: a routing_hint is refused with invalid_input unless the
// client is granted it (PAYOUT_ROUTE_HINT_CLIENTS): nothing is stored and no
// money moves. A granted client's hint is stored, counts for idempotency,
// and reaches MOM in the command's origin, also from the resume job.
func TestHintRefusedWithoutGrant(t *testing.T) {
	e := newEnv(t)
	acct := e.account(5_000_000)
	body := func(id, hint string) string {
		return `{"transfer_id":"` + id + `","account_id":"` + acct + `","amount":1000,"currency":"IDR",` +
			`"beneficiary":{"bank_code":"014","account_no":"0201245681"}` + hint + `}`
	}
	refused := uuid.NewString()
	for name, c := range map[string]struct{ tok, hint string }{
		"not granted":           {otherToken, `,"routing_hint":{"prefer_bank_middleware":"bank-middleware-a"}`},
		"empty":                 {paymentsToken, `,"routing_hint":{"prefer_bank_middleware":""}`},
		"not a bank middleware": {paymentsToken, `,"routing_hint":{"prefer_bank_middleware":"Bank A"}`},
		"unknown field":         {paymentsToken, `,"routing_hint":{"prefer_bank_middleware":"bank-middleware-a","force":true}`},
	} {
		if w := e.http("POST", "/internal/v1/payouts", c.tok, body(refused, c.hint)); w.Code != 400 || jsonField(t, w, "error", "code") != "invalid_input" {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	e.wantEvent("payout.request", map[string]any{"outcome": "denied", "reason": "invalid_input", "level": "warn", "client_id": "other",
		"routing_hint_granted": false})
	if got := e.int(`SELECT count(*) FROM payout.payouts WHERE transfer_id = $1`, refused); got != 0 || e.balance(acct) != 5_000_000 {
		t.Fatalf("a refused hint stored %d payouts, balance %d", got, e.balance(acct))
	}

	id := uuid.NewString()
	hint := `,"routing_hint":{"prefer_bank_middleware":"bank-middleware-c"}`
	if w := e.http("POST", "/internal/v1/payouts", paymentsToken, body(id, hint)); w.Code != 201 {
		t.Fatalf("granted: %d %s", w.Code, w.Body)
	}
	want := contract.Origin{ClientID: "payments", RoutingHint: &contract.RoutingHint{PreferBankMiddleware: "bank-middleware-c"}}
	if cmds := e.commands(id); len(cmds) != 1 || cmds[0].Origin == nil || cmds[0].Origin.RoutingHint == nil ||
		*cmds[0].Origin.RoutingHint != *want.RoutingHint || cmds[0].Origin.ClientID != "payments" {
		t.Fatalf("commands = %+v", cmds)
	}
	for name, b := range map[string]string{"other hint": body(id, `,"routing_hint":{"prefer_bank_middleware":"bank-middleware-a"}`),
		"hint dropped": body(id, "")} {
		if w := e.http("POST", "/internal/v1/payouts", paymentsToken, b); w.Code != 409 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := e.http("POST", "/internal/v1/payouts", paymentsToken, body(id, hint)); w.Code != 201 {
		t.Fatalf("same retry: %d %s", w.Code, w.Body)
	}

	// From the resume job: the hint is stored, not only held by the request.
	r := e.request(acct, 2_000)
	r.RoutingHint, r.HintGiven = "bank-middleware-d", true
	e.inject(faultLost503)
	if p, _, err := e.svc.Request(e.ctx, r); err != nil || p.Stage != payout.StageDebiting {
		t.Fatalf("first attempt: %+v %v", p, err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := e.svc.Resume(e.ctx); err != nil {
		t.Fatal(err)
	}
	if cmds := e.commands(r.TransferID); len(cmds) != 1 || cmds[0].Origin == nil || cmds[0].Origin.RoutingHint == nil ||
		cmds[0].Origin.RoutingHint.PreferBankMiddleware != "bank-middleware-d" {
		t.Fatalf("resumed commands = %+v", cmds)
	}
}
