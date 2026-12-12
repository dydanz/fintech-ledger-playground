//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/testutil/pgtest"
)

const policyReason = "bank A contract for payments until year end"

func policyEnv() policy.Env {
	return policy.Env{Now: time.Now(), MaxDays: 90, Routes: []policy.Route{{BankMiddleware: "bank-middleware-a", Rail: "BIFAST"},
		{BankMiddleware: "bank-middleware-c", Rail: "BIFAST"}}}
}

func pinTo(bmw string) policy.Policy {
	return policy.Policy{ClientID: "payments", Kind: policy.Pin, Mode: policy.Hard, BankMiddlewares: []string{bmw},
		Rails: []string{"BIFAST"}, ValidUntil: time.Now().Add(72 * time.Hour), Reason: policyReason, CreatedBy: "ops-alice"}
}

// policyJournal is every PolicyChanged in the outbox, in order.
func (e *env) policyJournal() []contract.Envelope {
	var out []contract.Envelope
	for _, ev := range e.outbox() {
		if ev.EventType == contract.EventPolicyChanged {
			out = append(out, ev)
		}
	}
	return out
}

// T§7.2, T§11.2: an add and a retire are each one PolicyChanged (stream
// policy, versions 1 then 2, with who and why) and one
// transfer.policy_change at info with the actor; the reason text is never
// logged. Retiring again changes nothing.
func TestPolicyAddAndRetire(t *testing.T) {
	e := newEnv(t)
	svc := service.NewPolicies(e.store)
	p, err := svc.Add(e.ctx, pinTo("bank-middleware-a"), policyEnv())
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == "" || p.OnUnavailable != policy.Defer || p.Version != 1 {
		t.Fatalf("added = %+v", p)
	}
	live, err := svc.List(e.ctx, "payments", false, time.Now())
	if err != nil || len(live) != 1 || live[0].ID != p.ID || live[0].Reason != policyReason || live[0].OnUnavailable != policy.Defer {
		t.Fatalf("list = %+v, %v", live, err)
	}
	if _, changed, err := svc.Retire(e.ctx, p.ID, "ops-bob", "contract ended early by the bank", time.Now()); err != nil || !changed {
		t.Fatalf("retire = %v, %v", changed, err)
	}
	if _, changed, err := svc.Retire(e.ctx, p.ID, "ops-bob", "contract ended early by the bank", time.Now()); err != nil || changed {
		t.Fatalf("retire again = %v, %v; want unchanged", changed, err)
	}
	if live, _ := svc.List(e.ctx, "payments", false, time.Now()); len(live) != 0 {
		t.Fatalf("live after retire = %+v", live)
	}
	all, err := svc.List(e.ctx, "", true, time.Now())
	if err != nil || len(all) != 1 || !all[0].Retired() || all[0].RetiredBy != "ops-bob" || all[0].Version != 2 {
		t.Fatalf("all = %+v, %v", all, err)
	}

	j := e.policyJournal()
	if len(j) != 2 || j[0].StreamType != contract.StreamPolicy || j[0].StreamID != p.ID || j[0].StreamVersion != 1 || j[1].StreamVersion != 2 {
		t.Fatalf("journal = %+v", j)
	}
	var added struct {
		Action string        `json:"action"`
		Policy policy.Policy `json:"policy"`
	}
	if err := json.Unmarshal(j[0].Payload, &added); err != nil || added.Action != "add" || added.Policy.Reason != policyReason ||
		added.Policy.CreatedBy != "ops-alice" {
		t.Fatalf("added payload = %s", j[0].Payload)
	}
	var retired map[string]string
	if err := json.Unmarshal(j[1].Payload, &retired); err != nil || retired["action"] != "retire" || retired["retired_by"] != "ops-bob" ||
		retired["retire_reason"] != "contract ended early by the bank" || retired["policy_id"] != p.ID {
		t.Fatalf("retired payload = %s", j[1].Payload)
	}

	lines := e.events("transfer.policy_change")
	if len(lines) != 3 {
		t.Fatalf("transfer.policy_change lines = %d, want 3: %v", len(lines), lines)
	}
	for i, want := range []struct{ action, actor string }{{"add", "ops-alice"}, {"retire", "ops-bob"}, {"retire", "ops-bob"}} {
		l := lines[i]
		if l["level"] != "info" || l["outcome"] != "success" || l["action"] != want.action || l["actor"] != want.actor ||
			l["policy_id"] != p.ID || l["client_id"] != "payments" || l["kind"] != "pin" {
			t.Errorf("line %d = %v", i, l)
		}
	}
	if lines[1]["changed"] != true || lines[2]["changed"] != false {
		t.Errorf("changed = %v, %v; want true, false", lines[1]["changed"], lines[2]["changed"])
	}
	if strings.Contains(e.logs.String(), "bank A contract") || strings.Contains(e.logs.String(), "ended early") {
		t.Fatal("a reason text was logged")
	}
}

// O4.1 Step 1: every denied and failure path of transfer.policy_change,
// asserted on event, outcome and reason; nothing is stored or journaled
// for them, and the reason text never reaches the log.
func TestPolicyChangeEvent(t *testing.T) {
	e := newEnv(t)
	svc := service.NewPolicies(e.store)
	first, err := svc.Add(e.ctx, pinTo("bank-middleware-a"), policyEnv())
	if err != nil {
		t.Fatal(err)
	}
	e.logs.Reset()

	short := pinTo("bank-middleware-a")
	short.Reason = "too short"
	unknown := pinTo("bank-middleware-z")
	for _, tc := range []struct {
		name   string
		run    func() error
		level  string
		out    string
		reason string
		is     error
	}{
		{"invalid input", func() error { _, err := svc.Add(e.ctx, unknown, policyEnv()); return err }, "warn", "denied", "invalid_input", service.ErrInvalidPolicy},
		{"reason required", func() error { _, err := svc.Add(e.ctx, short, policyEnv()); return err }, "warn", "denied", "reason_required", service.ErrInvalidPolicy},
		{"conflicting pin", func() error { _, err := svc.Add(e.ctx, pinTo("bank-middleware-c"), policyEnv()); return err }, "warn", "denied", "conflict", service.ErrPolicyConflict},
		{"retire without a reason", func() error {
			_, _, err := svc.Retire(e.ctx, first.ID, "ops-bob", "", time.Now())
			return err
		}, "warn", "denied", "reason_required", service.ErrInvalidPolicy},
		{"retire without --by", func() error {
			_, _, err := svc.Retire(e.ctx, first.ID, "", "contract ended early by the bank", time.Now())
			return err
		}, "warn", "denied", "invalid_input", service.ErrInvalidPolicy},
		{"retire an unknown policy", func() error {
			_, _, err := svc.Retire(e.ctx, "00000000-0000-4000-8000-000000000000", "ops-bob", "contract ended early by the bank", time.Now())
			return err
		}, "warn", "denied", "not_found", service.ErrInvalidPolicy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.logs.Reset()
			if err := tc.run(); !errors.Is(err, tc.is) {
				t.Fatalf("err = %v, want %v", err, tc.is)
			}
			lines := e.events("transfer.policy_change")
			if len(lines) != 1 || lines[0]["level"] != tc.level || lines[0]["outcome"] != tc.out || lines[0]["reason"] != tc.reason {
				t.Fatalf("lines = %v", lines)
			}
			if tc.reason == "conflict" && lines[0]["conflicts_with"] != first.ID {
				t.Errorf("conflicts_with = %v, want %s", lines[0]["conflicts_with"], first.ID)
			}
			if strings.Contains(e.logs.String(), "bank A contract") || strings.Contains(e.logs.String(), "ended early") {
				t.Fatal("a reason text was logged")
			}
		})
	}
	if live, _ := svc.List(e.ctx, "", true, time.Now()); len(live) != 1 {
		t.Fatalf("rows = %d, want only the first", len(live))
	}
	if j := e.policyJournal(); len(j) != 1 {
		t.Fatalf("PolicyChanged = %d, want only the first add's", len(j))
	}

	t.Run("pg_error", func(t *testing.T) {
		pool := pgtest.NewFrom(t, "migrations/money_out")
		broken := service.NewPolicies(repository.NewStore(pool))
		pool.Close()
		for _, run := range []func() error{
			func() error { _, err := broken.Add(e.ctx, pinTo("bank-middleware-a"), policyEnv()); return err },
			func() error {
				_, _, err := broken.Retire(e.ctx, first.ID, "ops-bob", "contract ended early by the bank", time.Now())
				return err
			},
		} {
			e.logs.Reset()
			if err := run(); err == nil || errors.Is(err, service.ErrInvalidPolicy) {
				t.Fatalf("err = %v, want a database error", err)
			}
			lines := e.events("transfer.policy_change")
			if len(lines) != 1 || lines[0]["level"] != "error" || lines[0]["outcome"] != "failure" || lines[0]["reason"] != "pg_error" {
				t.Fatalf("lines = %v", lines)
			}
		}
	})
}

// Two adds for one client race: the per-client lock makes the second see
// the first, so exactly one of two conflicting pins is stored.
func TestPolicyConflictUnderConcurrency(t *testing.T) {
	e := newEnv(t)
	svc := service.NewPolicies(e.store)
	for round := range 10 {
		client := []string{"c0", "c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "c9"}[round]
		errs := make(chan error, 2)
		for _, bmw := range []string{"bank-middleware-a", "bank-middleware-c"} {
			go func() {
				p := pinTo(bmw)
				p.ClientID = client
				_, err := svc.Add(e.ctx, p, policyEnv())
				errs <- err
			}()
		}
		var ok, conflicts int
		for range 2 {
			switch err := <-errs; {
			case err == nil:
				ok++
			case errors.Is(err, service.ErrPolicyConflict):
				conflicts++
			default:
				t.Fatal(err)
			}
		}
		if ok != 1 || conflicts != 1 {
			t.Fatalf("round %d: %d added, %d conflicts; want 1 and 1", round, ok, conflicts)
		}
	}
}

// T§10.1: rows are retired, never deleted. The table refuses DELETE,
// TRUNCATE, any UPDATE but the retirement, and a second retirement.
func TestPolicyRetireNotDelete(t *testing.T) {
	e := newEnv(t)
	svc := service.NewPolicies(e.store)
	p, err := svc.Add(e.ctx, pinTo("bank-middleware-a"), policyEnv())
	if err != nil {
		t.Fatal(err)
	}
	db := e.store.DB()
	for _, sql := range []string{
		`DELETE FROM client_policies`,
		`TRUNCATE client_policies`,
		`UPDATE client_policies SET valid_until = valid_until + interval '1 day'`,
		`UPDATE client_policies SET bank_middlewares = '{bank-middleware-c}'`,
		`UPDATE client_policies SET reason = 'a rewritten reason text'`,
		`UPDATE client_policies SET retired_at = now(), retired_by = 'x', retire_reason = 'retired by hand', version = 2,
			valid_until = valid_until + interval '1 day'`,
	} {
		if _, err := db.Exec(e.ctx, sql); err == nil || !strings.Contains(err.Error(), "never changed or deleted") {
			t.Errorf("%s: err = %v, want refused by the trigger", sql, err)
		}
	}
	if _, _, err := svc.Retire(e.ctx, p.ID, "ops-bob", "contract ended early by the bank", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(e.ctx, `UPDATE client_policies SET retired_by = 'ops-eve', version = 3`); err == nil {
		t.Error("a second retirement was allowed")
	}
	var n int
	if err := db.QueryRow(e.ctx, `SELECT count(*) FROM client_policies WHERE retired_by = 'ops-bob' AND version = 2`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("retired rows = %d, %v", n, err)
	}
}

// T§7.2, O4.1 Step 1: a change reaches every instance's cache within a
// second through NOTIFY policy_changed, long before the reload interval.
func TestPolicyCacheReloadsOnNotify(t *testing.T) {
	e := newEnv(t)
	svc := service.NewPolicies(e.store)
	cache := policy.NewCache(e.store)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	go cache.Run(ctx, time.Hour) // only a NOTIFY can make it reload in time
	waitFor(t, time.Second, "first load", func() bool { return !cache.LoadedAt().IsZero() })

	req := policy.Request{ClientID: "payments", BeneficiaryBank: "022", Amount: 1_000_000, ServiceClass: "instant"}
	start := time.Now()
	p, err := svc.Add(e.ctx, pinTo("bank-middleware-a"), policyEnv())
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, "the added policy", func() bool { m := cache.Match(req, time.Now()); return len(m) == 1 && m[0].ID == p.ID })
	t.Logf("added policy cached after %s", time.Since(start).Round(time.Millisecond))

	start = time.Now()
	if _, _, err := svc.Retire(e.ctx, p.ID, "ops-bob", "contract ended early by the bank", time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, "the retirement", func() bool { return len(cache.Match(req, time.Now())) == 0 })
	t.Logf("retirement cached after %s", time.Since(start).Round(time.Millisecond))
}

func waitFor(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s not seen within %s", what, d)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
