//go:build integration

package service_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// cutoffRoutes has one route, bmw-d/SKNBI, open 08:00-15:00 WIB every day;
// instant and standard both use it, only standard is deferrable (O5.5).
const cutoffRoutes = `
version: 2
currency: IDR
rail_order: [BIFAST, SKNBI]
bank_middlewares:
  - {name: bmw-a, rails: [BIFAST], declared_sla: {availability: 99.9, p95_final: 10s}}
  - {name: bmw-c, rails: [BIFAST], declared_sla: {availability: 99.5, p95_final: 10s}}
  - {name: bmw-d, rails: [SKNBI], declared_sla: {availability: 99.0, p95_final: 10s}}
windows:
  SKNBI: {open: "08:00", close: "15:00"}
service_classes:
  instant:    {match: {max: 250000000}, rails: [SKNBI], target_p95: 60s, deadline: 15m, weights: {risk: 1}}
  standard:   {rails: [SKNBI], target_p95: 4h, deadline: 24h, deferrable: true, weights: {risk: 1}}
  high_value: {match: {min: 250000001}, rails: [SKNBI], target_p95: 30m, deadline: 30m, weights: {risk: 1}}
filters: [bmw_enabled, rail_capability, amount_rail_limits, rail_window, maintenance_window, route_drained]
scorers: [risk]
`

var wibZone = time.FixedZone("WIB", 7*60*60)

// clock is a test clock the router and the dispatcher share.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }

// newCutoffEnv is an active-mode env on cutoffRoutes whose router and
// dispatcher read a clock set to 07:00 WIB today (SKNBI closed, opening at
// 08:00), with deferrals rechecked every minute.
func newCutoffEnv(t *testing.T) (*denv, *clock, time.Time) {
	t.Helper()
	e := newDispatchEnv(t, dopts{routes: cutoffRoutes, mode: service.RoutingActive, health: &liveHealth{}, deferRecheck: time.Minute})
	y, m, d := time.Now().In(wibZone).Date()
	t0 := time.Date(y, m, d, 7, 0, 0, 0, wibZone)
	c := &clock{t: t0}
	e.router = service.NewRouter(e.store, e.src, c.now).WithMode(service.RoutingActive).WithDeferRecheck(time.Minute)
	e.dispatch.WithClock(c.now)
	e.intake = service.NewIntake(e.store).WithClasses(func() *routing.Config { return e.src.Chain().Config() }, 30*time.Minute)
	return e, c, t0
}

// receiveClass stores a command whose origin asks for class, for a
// beneficiary at bank 022.
func (e *denv) receiveClass(class, amount string) string {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	cmd, err := contract.NewEvent(contract.EventTransferRequested, contract.StreamTransfer, id, 1, time.Now(), "4bf92f3577b34da6a3ce929d0e0e4736",
		contract.TransferRequested{Command: contract.CommandDoTransfer, TransferID: id, Amount: contract.Amount{Value: amount, Currency: "IDR"},
			Beneficiary: contract.Beneficiary{BankCode: "022", AccountNo: "0201245681"}, RequestedAt: time.Now().UTC(),
			Origin: &contract.Origin{ClientID: "payments", ServiceClass: class}})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, _, err := e.intake.Receive(e.ctx, cmd); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// cutoffOf is the transfer's routing decision's cutoff.
func (e *denv) cutoffOf(id string) *routing.Cutoff {
	e.t.Helper()
	tr, _, err := e.store.GetTransfer(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var r routing.Result
	if err := json.Unmarshal(tr.Routing, &r); err != nil {
		e.t.Fatal(err)
	}
	return r.Cutoff
}

// eventsFor is the transfer's lines of event.
func (e *denv) eventsFor(event, id string) []map[string]any {
	var out []map[string]any
	for _, l := range e.events(event) {
		if l["transfer_id"] == id {
			out = append(out, l)
		}
	}
	return out
}

// O5.5 (Q7, T§9.4): a standard transfer received after SKNBI's cut-off
// (07:00, it opens at 08:00) waits in ROUTED (transfer.defer
// window_closed) instead of failing, is not sent while the window is
// closed, and goes out once it opens (transfer.reroute deferral_ended).
func TestStandardAfterCutoffWaits(t *testing.T) {
	e, c, t0 := newCutoffEnv(t)
	id := e.receiveClass("standard", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if s := e.stateOf(id); s != transfer.Routed {
		t.Fatalf("after the cut-off: %s, want ROUTED (waiting)", s)
	}
	cut := e.cutoffOf(id)
	if cut == nil || !cut.Wait || cut.OpensAt == nil || !cut.OpensAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("cutoff %+v, want a wait until 08:00 WIB", cut)
	}
	defers := e.eventsFor("transfer.defer", id)
	if len(defers) != 1 || defers[0]["reason"] != "window_closed" || defers[0]["waiting_for"] != "window" || defers[0]["outcome"] != "success" {
		t.Fatalf("transfer.defer %v, want one window_closed", defers)
	}
	for _, at := range []time.Duration{time.Minute + time.Second, 30 * time.Minute, 59 * time.Minute} {
		c.set(t0.Add(at))
		if err := e.dispatch.RunDispatch(e.ctx); err != nil {
			t.Fatal(err)
		}
		if s := e.stateOf(id); s != transfer.Routed {
			t.Fatalf("at 07:%02d the window is closed: %s", int(at.Minutes()), s)
		}
	}
	if n := e.banks["bmw-d"].calls(); n != 0 {
		t.Fatalf("bmw-d called %d times while SKNBI was closed", n)
	}
	c.set(t0.Add(time.Hour + time.Minute))
	e.drive(id, transfer.Succeeded)
	if as := e.attempts(id); len(as) != 1 || as[0].BankMiddleware != "bmw-d" {
		t.Fatalf("attempts %+v, want one through bmw-d", as)
	}
	if rr := e.eventsFor("transfer.reroute", id); len(rr) != 1 || rr[0]["cause"] != "deferral_ended" {
		t.Fatalf("transfer.reroute %v, want deferral_ended", rr)
	}
	e.oneResult(id, contract.StatusSucceeded, "", "bmw-d")
}

// O5.5: instant is not deferrable: after the cut-off it fails at routing,
// CUTOFF, as before (TestP5_11 unchanged).
func TestInstantStillFailsFast(t *testing.T) {
	e, _, _ := newCutoffEnv(t)
	id := e.receiveClass("instant", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	tr, _, err := e.store.GetTransfer(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if tr.State != transfer.Failed || e.cutoffOf(id) != nil || len(e.eventsFor("transfer.defer", id)) != 0 {
		t.Fatalf("instant after the cut-off: %s, cutoff %+v, defer %v; want FAILED at once", tr.State, e.cutoffOf(id), e.eventsFor("transfer.defer", id))
	}
	e.oneResult(id, contract.StatusFailed, contract.ReasonCutoff, "")
}

// O5.5 with O5.2: a standard transfer whose deadline comes before the
// window opens can't wait in vain: it fails CUTOFF at routing
// (transfer.route no_candidate, no_time). One that waited and reached its
// deadline before the window opened fails CUTOFF then (transfer.defer
// deadline).
func TestCutoffDeferralRespectsDeadline(t *testing.T) {
	e, c, t0 := newCutoffEnv(t)
	short := e.receiveClass("standard", "750965.00")
	if _, err := e.store.DB().Exec(e.ctx, `UPDATE transfers SET sla_deadline = $2 WHERE transfer_id = $1`, short, t0.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if s := e.stateOf(short); s != transfer.Failed {
		t.Fatalf("deadline before the window opens: %s, want FAILED at once", s)
	}
	if r := e.eventsFor("transfer.route", short); len(r) != 1 || r[0]["reason"] != "no_candidate" || r[0]["no_time"] != true {
		t.Fatalf("transfer.route %v, want no_candidate with no_time", r)
	}
	e.oneResult(short, contract.StatusFailed, contract.ReasonCutoff, "")

	waiting := e.receiveClass("standard", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if s := e.stateOf(waiting); s != transfer.Routed {
		t.Fatalf("%s, want ROUTED (waiting)", s)
	}
	if _, err := e.store.DB().Exec(e.ctx, `UPDATE transfers SET sla_deadline = $2 WHERE transfer_id = $1`, waiting, t0.Add(40*time.Minute)); err != nil {
		t.Fatal(err)
	}
	c.set(t0.Add(41 * time.Minute))
	if err := e.dispatch.RunDispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	if s := e.stateOf(waiting); s != transfer.Failed {
		t.Fatalf("past its deadline, window still closed: %s, want FAILED", s)
	}
	if d := e.eventsFor("transfer.defer", waiting); len(d) != 2 || d[1]["reason"] != "deadline" || d[1]["result_reason"] != "CUTOFF" || d[1]["waiting_for"] != "window" {
		t.Fatalf("transfer.defer %v, want window_closed then deadline CUTOFF", d)
	}
	e.oneResult(waiting, contract.StatusFailed, contract.ReasonCutoff, "")
	if n := e.banks["bmw-d"].calls(); n != 0 {
		t.Fatalf("bmw-d called %d times", n)
	}
}
