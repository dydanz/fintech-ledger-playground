//go:build integration

package service_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
)

const originRouting = `
version: 1
currency: IDR
rail_order: [BIFAST, RTGS]
bank_middlewares:
  - {name: bmw-a, rails: [BIFAST, RTGS]}
limits:
  BIFAST: {max: 250000000}
service_classes:
  instant:    {match: {max: 250000000}, deadline: 15m, target_p95: 60s}
  high_value: {match: {min: 250000001}, deadline: 30m, target_p95: 30m}
  standard:   {deadline: 4h, target_p95: 2h}
rules: [rail_capability]
`

// newOriginEnv is newEnv with an intake that knows originRouting's classes.
func newOriginEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	c, err := routing.Parse([]byte(originRouting))
	if err != nil {
		t.Fatal(err)
	}
	e.intake = service.NewIntake(e.store).WithClasses(func() *routing.Config { return c.Config() }, 30*time.Minute)
	return e
}

// withOrigin rewrites cmd's payload with origin o (nil removes it).
func withOrigin(t *testing.T, cmd contract.Envelope, o *contract.Origin) contract.Envelope {
	t.Helper()
	var p contract.TransferRequested
	if err := cmd.DecodePayload(&p); err != nil {
		t.Fatal(err)
	}
	p.Origin = o
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Payload = b
	cmd.EventID = uuid.Must(uuid.NewV7()).String()
	return cmd
}

func within(t *testing.T, got *time.Time, from time.Time, d time.Duration) {
	t.Helper()
	if got == nil || got.Before(from.Add(d-5*time.Second)) || got.After(from.Add(d+5*time.Second)) {
		t.Fatalf("sla_deadline = %v, want about %v + %v", got, from, d)
	}
}

// O1.1: a command with origin stores its client and the class it asked for,
// and the deadline that class sets.
func TestIntakeAcceptsOrigin(t *testing.T) {
	e := newOriginEnv(t)
	id := uuid.NewString()
	start := time.Now()
	cmd := withOrigin(t, command(t, id, "2500000.00"), &contract.Origin{ClientID: "payments", ServiceClass: "standard"})
	tr, out, err := e.intake.Receive(e.ctx, cmd)
	if err != nil || out != service.Created {
		t.Fatalf("receive: %v %v", out, err)
	}
	stored, _, err := e.store.GetTransfer(e.ctx, id)
	if err != nil || stored.ClientID != "payments" || stored.ServiceClass != "standard" || tr.ServiceClass != "standard" {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	within(t, stored.SLADeadline, start, 4*time.Hour)
	got := e.events("transfer.receive")
	if len(got) != 1 || got[0]["client_id"] != "payments" || got[0]["service_class"] != "standard" || got[0]["class_asked"] != true {
		t.Fatalf("transfer.receive = %v", got)
	}
}

// O1.1: without origin, the class comes from the amount bands, and there is
// no client.
func TestIntakeWithoutOriginDerivesClass(t *testing.T) {
	e := newOriginEnv(t)
	small, large := uuid.NewString(), uuid.NewString()
	start := time.Now()
	for _, c := range []contract.Envelope{command(t, small, "250000000"), command(t, large, "250000001")} {
		if _, out, err := e.intake.Receive(e.ctx, c); err != nil || out != service.Created {
			t.Fatalf("receive: %v %v", out, err)
		}
	}
	s, _, _ := e.store.GetTransfer(e.ctx, small)
	l, _, _ := e.store.GetTransfer(e.ctx, large)
	if s.ServiceClass != "instant" || l.ServiceClass != "high_value" || s.ClientID != "" || l.ClientID != "" {
		t.Fatalf("classes = %q/%q, clients %q/%q", s.ServiceClass, l.ServiceClass, s.ClientID, l.ClientID)
	}
	within(t, s.SLADeadline, start, 15*time.Minute)
	within(t, l.SLADeadline, start, 30*time.Minute)
	// A class asked for that the config doesn't define falls back to the
	// derived one; the intake without classes is instant with
	// MOM_INQUIRY_FOR's deadline.
	plain := newEnv(t)
	id := uuid.NewString()
	plain.intake.Receive(plain.ctx, withOrigin(t, command(t, id, "900000000"), &contract.Origin{ServiceClass: "high_value"}))
	p, _, _ := plain.store.GetTransfer(plain.ctx, id)
	if p.ServiceClass != "instant" {
		t.Fatalf("class without service_classes = %q", p.ServiceClass)
	}
	within(t, p.SLADeadline, start, 30*time.Minute)
	if got := plain.events("transfer.receive"); len(got) != 1 || got[0]["class_asked"] != false {
		t.Fatalf("transfer.receive = %v", got)
	}
}

// O1.1: origin is part of what makes two commands the same transfer, but
// only when it is there: a command from before O1 replayed is still a
// duplicate (TestPayloadHashUnchangedWithoutOrigin pins its hash).
func TestOriginInPayloadHash(t *testing.T) {
	e := newOriginEnv(t)
	id := uuid.NewString()
	if _, out, _ := e.intake.Receive(e.ctx, command(t, id, "2500000")); out != service.Created {
		t.Fatalf("first: %v", out)
	}
	if _, out, err := e.intake.Receive(e.ctx, command(t, id, "2500000")); err != nil || out != service.Duplicate {
		t.Fatalf("pre-O1 replay: %v %v, want duplicate", out, err)
	}
	// An empty origin is the same as none.
	if _, out, _ := e.intake.Receive(e.ctx, withOrigin(t, command(t, id, "2500000"), &contract.Origin{})); out != service.Duplicate {
		t.Fatalf("empty origin: %v, want duplicate", out)
	}
	if _, out, _ := e.intake.Receive(e.ctx, withOrigin(t, command(t, id, "2500000"), &contract.Origin{ClientID: "payments"})); out != service.Conflict {
		t.Fatalf("origin added: %v, want conflict", out)
	}

	other := uuid.NewString()
	asked := withOrigin(t, command(t, other, "2500000"), &contract.Origin{ClientID: "payments", ServiceClass: "instant"})
	e.intake.Receive(e.ctx, asked)
	if _, out, _ := e.intake.Receive(e.ctx, withOrigin(t, asked, &contract.Origin{ClientID: "payments", ServiceClass: "instant"})); out != service.Duplicate {
		t.Fatalf("same origin: %v, want duplicate", out)
	}
	if _, out, _ := e.intake.Receive(e.ctx, withOrigin(t, asked, &contract.Origin{ClientID: "payments", ServiceClass: "standard"})); out != service.Conflict {
		t.Fatalf("other class: %v, want conflict", out)
	}
	if _, out, _ := e.intake.Receive(e.ctx, withOrigin(t, asked, nil)); out != service.Conflict {
		t.Fatalf("origin dropped: %v, want conflict", out)
	}
	tr, _, _ := e.store.GetTransfer(e.ctx, other)
	if tr.ServiceClass != "instant" || tr.ClientID != "payments" {
		t.Fatalf("transfer changed by a conflict: %+v", tr)
	}
}

// O1.1: a class the contract doesn't know, or a bad client id, refuses the
// command (transfer.receive invalid_input) and stores nothing.
func TestOriginRejectsUnknownClass(t *testing.T) {
	e := newOriginEnv(t)
	for name, o := range map[string]*contract.Origin{
		"unknown class": {ServiceClass: "express"},
		"bad client":    {ClientID: "Payments Team"},
	} {
		if _, out, err := e.intake.Receive(e.ctx, withOrigin(t, command(t, uuid.NewString(), "100"), o)); err != nil || out != service.Invalid {
			t.Errorf("%s: %v %v, want invalid", name, out, err)
		}
	}
	unknownField := command(t, uuid.NewString(), "100")
	unknownField.Payload = json.RawMessage(strings.Replace(string(unknownField.Payload), `"command"`, `"origin":{"bank":"x"},"command"`, 1))
	if _, out, _ := e.intake.Receive(e.ctx, unknownField); out != service.Invalid {
		t.Errorf("unknown origin field: %v, want invalid", out)
	}
	if n := len(e.outbox()); n != 0 {
		t.Fatalf("outbox = %d rows", n)
	}
	got := e.events("transfer.receive")
	if len(got) != 3 {
		t.Fatalf("transfer.receive = %v", got)
	}
	for _, r := range got {
		if r["outcome"] != "denied" || r["reason"] != "invalid_input" || r["level"] != "warn" {
			t.Fatalf("transfer.receive = %v", r)
		}
	}
}
