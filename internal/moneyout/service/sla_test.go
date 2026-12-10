//go:build integration

package service_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// O1.4: the terminal state change carries the transfer's age since it was
// received, its class and whether it met the class's target.
func TestTerminalEventCarriesAge(t *testing.T) {
	e := newDispatchEnv(t, dopts{})
	c, err := routing.Parse([]byte(dispatchRoutes + `
service_classes:
  instant: {match: {}, deadline: 15m, target_p95: 60s}
`))
	if err != nil {
		t.Fatal(err)
	}
	e.intake = service.NewIntake(e.store).WithClasses(func() *routing.Config { return c.Config() }, 30*time.Minute)
	id := e.receiveAt("022", "750965.00")
	tr := e.drive(id, transfer.Succeeded)
	if tr.SLATargetMs == nil || *tr.SLATargetMs != 60_000 || tr.CompletedAt == nil || tr.CompletedAt.Before(tr.CreatedAt) {
		t.Fatalf("stored target %v, completed %v", tr.SLATargetMs, tr.CompletedAt)
	}
	var final map[string]any
	for _, r := range e.events("transfer.state_change") {
		if r["to_state"] == "SUCCEEDED" {
			final = r
		}
		if r["to_state"] == "ROUTED" && (r["age_ms"] != nil || r["sla_met"] != nil) {
			t.Fatalf("a non-terminal change carries SLI fields: %v", r)
		}
	}
	age, _ := final["age_ms"].(float64)
	if final == nil || final["service_class"] != "instant" || final["sla_met"] != true || age < 0 || age > 30_000 {
		t.Fatalf("terminal state change = %v", final)
	}
	if final["result_reason"] != nil {
		t.Fatalf("a SUCCEEDED change carries result_reason: %v", final)
	}
	// A FAILED change names its reason (SLI-3 leaves beneficiary refusals out).
	e.banks["bmw-a"].answers = []contract.BankResult{invalidAcct}
	id = e.receiveAt("022", "750966.00")
	e.drive(id, transfer.Failed)
	var failed map[string]any
	for _, r := range e.events("transfer.state_change") {
		if r["to_state"] == "FAILED" {
			failed = r
		}
	}
	if failed == nil || failed["result_reason"] != "INVALID_ACCOUNT" || failed["sla_met"] != true {
		t.Fatalf("FAILED state change = %v", failed)
	}
	// A transfer older than its class's target missed it.
	slow := newDispatchEnv(t, dopts{})
	tight, err := routing.Parse([]byte(dispatchRoutes + `
service_classes:
  instant: {match: {}, deadline: 15m, target_p95: 1ms}
`))
	if err != nil {
		t.Fatal(err)
	}
	slow.intake = service.NewIntake(slow.store).WithClasses(func() *routing.Config { return tight.Config() }, 30*time.Minute)
	id = slow.receiveAt("022", "750965.00")
	time.Sleep(20 * time.Millisecond)
	slow.drive(id, transfer.Succeeded)
	missed := false
	for _, r := range slow.events("transfer.state_change") {
		if r["to_state"] == "SUCCEEDED" {
			missed = r["sla_met"] == false
		}
	}
	if !missed {
		t.Fatalf("a transfer past a 1ms target: sla_met not false: %v", slow.events("transfer.state_change"))
	}
	// Without a target (no service_classes) there is no verdict.
	plain := newDispatchEnv(t, dopts{})
	id = plain.receiveAt("022", "750965.00")
	plain.drive(id, transfer.Succeeded)
	for _, r := range plain.events("transfer.state_change") {
		if r["to_state"] == "SUCCEEDED" && (r["sla_met"] != nil || r["age_ms"] == nil || r["service_class"] != "instant") {
			t.Fatalf("terminal change without a target = %v", r)
		}
	}
}

// slaTransfer inserts a finished transfer of class, its age and its one
// attempt (bmw, status, reason); "" bmw means no attempt (no candidate).
func (e *env) slaTransfer(class string, age, target time.Duration, state, bmw, reason string) {
	e.t.Helper()
	id := uuid.NewString()
	attempt := 0
	if bmw != "" {
		attempt = 1
	}
	if _, err := e.store.DB().Exec(e.ctx, `INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state,
			requested_at, created_at, service_class, sla_target_ms, completed_at, current_attempt)
		VALUES ($1, 'h', 100, 'IDR', '022', '0201245681', $2, $7::timestamptz, $7::timestamptz, $3, $4, $7::timestamptz + $5 * interval '1 ms', $6)`,
		id, state, class, target.Milliseconds(), age.Milliseconds(), attempt, e.slaBase()); err != nil {
		e.t.Fatal(err)
	}
	if bmw == "" {
		return
	}
	status := "SUCCEEDED"
	if state == "FAILED" {
		status = "FAILED"
	}
	if _, err := e.store.DB().Exec(e.ctx, `INSERT INTO attempts (transfer_id, attempt_no, request_id, bank_middleware, rail, status, reason, created_at)
		VALUES ($1, 1, gen_random_uuid(), $2, 'BIFAST', $3, nullif($4, ''), $5::timestamptz + interval '300 ms')`, id, bmw, status, reason, e.slaBase()); err != nil {
		e.t.Fatal(err)
	}
}

// slaBase is when the SLA tests' transfers were received: an hour ago,
// the same instant for all, so the decision latency is exactly 300 ms.
func (e *env) slaBase() time.Time { return slaEpoch }

var slaEpoch = time.Now().Add(-time.Hour).Truncate(time.Second)

func slaFor(t *testing.T, rows []repository.SLAClass, class string) repository.SLAClass {
	t.Helper()
	for _, r := range rows {
		if r.Class == class {
			return r
		}
	}
	t.Fatalf("no %s in %+v", class, rows)
	return repository.SLAClass{}
}

// O1.4, SLI-3: a beneficiary's refusal is a correct answer, not a failure of
// the service: it leaves the denominator.
func TestSLAExcludesBeneficiaryRefusals(t *testing.T) {
	e := newEnv(t)
	e.slaTransfer("instant", 2*time.Second, time.Minute, "SUCCEEDED", "bank-middleware-a", "")
	e.slaTransfer("instant", 90*time.Second, time.Minute, "SUCCEEDED", "bank-middleware-c", "")
	e.slaTransfer("instant", time.Second, time.Minute, "FAILED", "bank-middleware-a", "INVALID_ACCOUNT")
	e.slaTransfer("instant", time.Second, time.Minute, "FAILED", "bank-middleware-a", "RAIL_UNAVAILABLE")
	e.slaTransfer("instant", 0, time.Minute, "FAILED", "", "") // no candidate
	rows, err := e.store.SLA(e.ctx, "", time.Now().Add(-2*time.Hour), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r := slaFor(t, rows, "instant")
	if r.Total != 5 || r.Terminal != 5 || r.Succeeded != 2 || r.BeneficiaryRefusals != 1 {
		t.Fatalf("counts = %+v", r)
	}
	if r.SuccessRatio == nil || *r.SuccessRatio != 0.5 { // 2 ÷ (5 − 1)
		t.Fatalf("SLI-3 = %v, want 0.5", r.SuccessRatio)
	}
	if r.WithTarget != 5 || r.Met != 4 || r.Attainment == nil || *r.Attainment != 0.8 {
		t.Fatalf("SLI-2 attainment = %d/%d %v, want 4/5", r.Met, r.WithTarget, r.Attainment)
	}
	if r.DecisionP99Ms == nil || *r.DecisionP99Ms < 299 || *r.DecisionP99Ms > 301 {
		t.Fatalf("SLI-1 p99 = %v, want 300 ms", r.DecisionP99Ms)
	}
}

// O1.4, T§3.3: a class whose transfers all went through one bank middleware
// is flagged; one spread over several isn't.
func TestSLAFlagsSingleBankClass(t *testing.T) {
	e := newEnv(t)
	e.slaTransfer("instant", time.Second, time.Minute, "SUCCEEDED", "bank-middleware-a", "")
	e.slaTransfer("instant", time.Second, time.Minute, "SUCCEEDED", "bank-middleware-c", "")
	e.slaTransfer("high_value", time.Minute, 30*time.Minute, "SUCCEEDED", "bank-middleware-d", "")
	e.slaTransfer("high_value", time.Minute, 30*time.Minute, "SUCCEEDED", "bank-middleware-d", "")
	rows, err := e.store.SLA(e.ctx, "", time.Now().Add(-2*time.Hour), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	hv, in := slaFor(t, rows, "high_value"), slaFor(t, rows, "instant")
	if hv.SingleBankMiddleware != "bank-middleware-d" || len(hv.Routes) != 1 || hv.Routes[0].Attempts != 2 {
		t.Fatalf("high_value = %+v", hv)
	}
	if in.SingleBankMiddleware != "" || len(in.Routes) != 2 {
		t.Fatalf("instant = %+v", in)
	}
	only, err := e.store.SLA(e.ctx, "high_value", time.Now().Add(-2*time.Hour), time.Now())
	if err != nil || len(only) != 1 || only[0].Class != "high_value" {
		t.Fatalf("class filter: %+v %v", only, err)
	}
}
