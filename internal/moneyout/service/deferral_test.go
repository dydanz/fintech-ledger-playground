//go:build integration

package service_test

import (
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/breaker"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// deferRoutes is policyRoutes with breaker_open after client_policy, as the
// shipped file has it.
var deferRoutes = strings.Replace(policyRoutes, "client_policy]", "client_policy, breaker_open]", 1)

// deadlineIn moves the transfer's sla_deadline (set at intake from the
// class) to d from now, so a deferral reaches it within a test.
func (e deferEnv) deadlineIn(id string, d time.Duration) {
	e.t.Helper()
	if _, err := e.store.DB().Exec(e.ctx, `UPDATE transfers SET sla_deadline = now() + $2::interval WHERE transfer_id = $1`,
		id, d.String()); err != nil {
		e.t.Fatal(err)
	}
}

type deferEnv struct {
	*denv
	health *liveHealth
	pin    policy.Policy
}

// newDeferEnv is an active-mode env whose client payments has a hard pin to
// pinned (bmw-c when none) with on_unavailable, deferring rechecks every
// 30 ms unless o says otherwise.
func newDeferEnv(t *testing.T, routes string, on policy.OnUnavailable, o dopts, pinned ...string) deferEnv {
	t.Helper()
	view, health := &lateCache{}, &liveHealth{}
	o.routes, o.mode, o.policies, o.health = routes, service.RoutingActive, view, health
	if o.deferRecheck == 0 {
		o.deferRecheck = 30 * time.Millisecond
	}
	e := newDispatchEnv(t, o)
	cache := policy.NewCache(e.store)
	view.c = cache
	pin := pinTo("bmw-c")
	if len(pinned) > 0 {
		pin.BankMiddlewares = pinned
	}
	pin.OnUnavailable = on
	env := policy.Env{Now: time.Now(), MaxDays: 90, Routes: []policy.Route{{BankMiddleware: "bmw-a", Rail: "BIFAST"},
		{BankMiddleware: "bmw-c", Rail: "BIFAST"}, {BankMiddleware: "bmw-d", Rail: "BIFAST"}}}
	p, err := service.NewPolicies(e.store).Add(e.ctx, pin, env)
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	return deferEnv{denv: e, health: health, pin: p}
}

var drained = routing.RouteHealth{State: "down", Drained: true}

// drainedFast is a drained route measured at 100 ms to final (O5.2).
var drainedFast = routing.RouteHealth{State: "down", Drained: true, Calls: 50, Finals: 50, FinalP95: 100 * time.Millisecond}

// runJobs runs the router, the dispatcher and the inquiries once each.
func (e deferEnv) runJobs() {
	e.t.Helper()
	if e.breakers != nil {
		if err := e.breakers.Refresh(e.ctx); err != nil {
			e.t.Fatal(err)
		}
	}
	for _, run := range []func() error{func() error { return e.router.Run(e.ctx) }, func() error { return e.dispatch.RunDispatch(e.ctx) },
		func() error { return e.dispatch.RunInquiries(e.ctx) }} {
		if err := run(); err != nil {
			e.t.Fatal(err)
		}
	}
}

// journal is the transfer's journal event types, in order.
func (e deferEnv) journal(id string) []string {
	var out []string
	for _, r := range e.outboxRows(id) {
		if r.topic == contract.TopicJournal {
			out = append(out, r.env.EventType)
		}
	}
	return out
}

func count(xs []string, x string) int {
	n := 0
	for _, y := range xs {
		if y == x {
			n++
		}
	}
	return n
}

// logged is the transfer's lines of event, by outcome/reason.
func (e deferEnv) logged(event, id string) []string {
	var out []string
	for _, l := range e.events(event) {
		if l["transfer_id"] == id {
			r, _ := l["reason"].(string)
			out = append(out, l["outcome"].(string)+"/"+r)
		}
	}
	return out
}

// O4.3, T§9.4: a hard pin (defer) whose only route is drained keeps the
// transfer ROUTED with next_dispatch_at, journaled once as
// TransferDeferred; rechecks that still find nothing change nothing else;
// once the route is back it's rerouted (cause deferral_ended) and paid
// through the pinned route, with one result.
func TestDeferredUntilRouteReturns(t *testing.T) {
	e := newDeferEnv(t, deferRoutes, policy.Defer, dopts{})
	e.health.set("bmw-c/BIFAST", drained)
	id := e.receiveOrigin("payments", "750965.00")
	other := e.receiveOrigin("refunds", "750965.00")
	for range 10 { // a few rechecks, while bmw-c is drained
		e.runJobs()
		time.Sleep(35 * time.Millisecond)
	}
	tr, as, err := e.store.GetTransfer(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if tr.State != transfer.Routed || len(as) != 0 || tr.NextDispatchAt == nil {
		t.Fatalf("while drained: state %s, %d attempts, next_dispatch_at %v; want ROUTED, none, set", tr.State, len(as), tr.NextDispatchAt)
	}
	if tr.SLADeadline == nil || tr.NextDispatchAt.After(*tr.SLADeadline) {
		t.Fatalf("next_dispatch_at %v past the deadline %v", tr.NextDispatchAt, tr.SLADeadline)
	}
	if j := e.journal(id); count(j, contract.EventTransferDeferred) != 1 || count(j, contract.EventTransferRerouted) != 0 {
		t.Fatalf("journal while waiting %v, want one TransferDeferred and no reroute", j)
	}
	if got := e.logged("transfer.defer", id); strings.Join(got, " ") != "success/pin_unavailable" {
		t.Fatalf("transfer.defer %v, want one success/pin_unavailable", got)
	}
	if got := e.logged("transfer.route", id); strings.Join(got, " ") != "denied/deferred" {
		t.Fatalf("transfer.route %v, want denied/deferred", got)
	}
	for _, l := range e.events("transfer.defer") {
		if ids, _ := l["policies"].([]any); len(ids) != 1 || ids[0] != e.pin.ID || l["next_dispatch_at"] == nil || l["sla_deadline"] == nil {
			t.Fatalf("transfer.defer line %v: want the pin, next_dispatch_at and sla_deadline", l)
		}
	}
	if as := e.attempts(other); len(as) != 1 || as[0].BankMiddleware != "bmw-a" {
		t.Fatalf("another client's transfer: %+v, want paid through bmw-a without waiting", as)
	}

	e.health.set("bmw-c/BIFAST", routing.RouteHealth{State: "healthy"})
	e.drive(id, transfer.Succeeded, transfer.Failed)
	if got := e.attempts(id); len(got) != 1 || got[0].BankMiddleware != "bmw-c" {
		t.Fatalf("attempts %+v, want one through bmw-c", got)
	}
	if got := e.logged("transfer.reroute", id); strings.Join(got, " ") != "success/" {
		t.Fatalf("transfer.reroute %v, want one success", got)
	}
	for _, l := range e.events("transfer.reroute") {
		if l["transfer_id"] == id && (l["cause"] != "deferral_ended" || l["bank_middleware"] != "bmw-c") {
			t.Fatalf("transfer.reroute %v, want cause deferral_ended to bmw-c", l)
		}
	}
	if rs := e.results(id); len(rs) != 1 || rs[0].Status != contract.StatusSucceeded {
		t.Fatalf("results %+v, want one SUCCEEDED", rs)
	}
}

// O4.3: at the deadline, a deferred transfer that never opened an attempt
// fails with RAIL_UNAVAILABLE: one TransferFailed result for the core
// (which voids the debit), logged as transfer.defer failure/deadline. It
// never goes through another route. With a recheck (1 min) longer than the
// time left, it comes up at the deadline itself, not a recheck later.
//
// bmw-c is measured at 100 ms to final, so the 1.5 s left is enough for a
// deferral to be worth starting (O5.2's time budget).
func TestDeferredFailsAtDeadline(t *testing.T) {
	e := newDeferEnv(t, deferRoutes, policy.Defer, dopts{deferRecheck: time.Minute})
	e.health.set("bmw-c/BIFAST", drainedFast)
	id := e.receiveOrigin("payments", "750965.00")
	e.deadlineIn(id, 1500*time.Millisecond)
	tr := e.drive(id, transfer.Failed, transfer.Succeeded)
	if tr.State != transfer.Failed {
		t.Fatalf("state %s, want FAILED", tr.State)
	}
	if as := e.attempts(id); len(as) != 0 {
		t.Fatalf("attempts %+v, want none (never another route)", as)
	}
	if !time.Now().After(*tr.SLADeadline) {
		t.Fatalf("failed before its deadline %v", tr.SLADeadline)
	}
	rs := e.results(id)
	if len(rs) != 1 || rs[0].Status != contract.StatusFailed || rs[0].Reason != contract.ReasonRailUnavailable {
		t.Fatalf("results %+v, want one FAILED RAIL_UNAVAILABLE", rs)
	}
	if got := e.logged("transfer.defer", id); strings.Join(got, " ") != "success/pin_unavailable failure/deadline" {
		t.Fatalf("transfer.defer %v, want the deferral then failure/deadline", got)
	}
	for _, l := range e.events("transfer.defer") {
		if l["reason"] == "deadline" && (l["level"] != "warn" || l["result_reason"] != "RAIL_UNAVAILABLE") {
			t.Fatalf("deadline line %v, want warn with result_reason RAIL_UNAVAILABLE", l)
		}
	}
	if j := e.journal(id); count(j, contract.EventTransferDeferred) != 1 || count(j, contract.EventTransferFailed) != 1 {
		t.Fatalf("journal %v, want one TransferDeferred and one TransferFailed", j)
	}
}

// O4.3: a hard pin with on_unavailable fail doesn't wait: FAILED at routing,
// transfer.route denied/policy_unsatisfiable, no deferral.
func TestPinFailFast(t *testing.T) {
	e := newDeferEnv(t, deferRoutes, policy.Fail, dopts{})
	e.health.set("bmw-c/BIFAST", drained)
	id := e.receiveOrigin("payments", "750965.00")
	e.runJobs()
	tr, as, err := e.store.GetTransfer(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if tr.State != transfer.Failed || len(as) != 0 {
		t.Fatalf("state %s with %d attempts, want FAILED at routing", tr.State, len(as))
	}
	if rs := e.results(id); len(rs) != 1 || rs[0].Reason != contract.ReasonRailUnavailable {
		t.Fatalf("results %+v, want one RAIL_UNAVAILABLE", rs)
	}
	if got := e.logged("transfer.route", id); strings.Join(got, " ") != "denied/policy_unsatisfiable" {
		t.Fatalf("transfer.route %v, want denied/policy_unsatisfiable", got)
	}
	if got := e.logged("transfer.defer", id); len(got) != 0 {
		t.Fatalf("transfer.defer %v, want none", got)
	}
}

// O4.3: a defer pin whose routes can never take the transfer (bmw-c is
// BIFAST-only and this amount is above BIFAST's limit) fails at once: there
// is nothing to wait for.
func TestPinWithNoPossibleRouteFailsAtOnce(t *testing.T) {
	e := newDeferEnv(t, deferRoutes, policy.Defer, dopts{})
	id := e.receiveOrigin("payments", "300000000.00")
	e.runJobs()
	if tr, _, _ := e.store.GetTransfer(e.ctx, id); tr.State != transfer.Failed {
		t.Fatalf("state %s, want FAILED", tr.State)
	}
	if got := e.logged("transfer.route", id); strings.Join(got, " ") != "denied/policy_unsatisfiable" {
		t.Fatalf("transfer.route %v, want denied/policy_unsatisfiable", got)
	}
}

// O4.3: the pinned route's breaker opens after routing and before the
// dispatch. The dispatcher, finding no route left, defers instead of
// failing, and dispatches through the pinned route once its breaker closes.
func TestDeferredWhenPinnedBreakerOpensBeforeDispatch(t *testing.T) {
	e := newDeferEnv(t, deferRoutes, policy.Defer, dopts{breaker: breakerCfg()})
	id := e.receiveOrigin("payments", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.breakers.Force(e.ctx, "bmw-c", "BIFAST", breaker.Open, "test-ops"); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		e.runJobs()
		time.Sleep(35 * time.Millisecond)
	}
	tr, as, _ := e.store.GetTransfer(e.ctx, id)
	if tr.State != transfer.Routed || len(as) != 0 {
		t.Fatalf("with bmw-c's breaker open: %s, %d attempts; want ROUTED, none", tr.State, len(as))
	}
	if got := e.logged("transfer.defer", id); strings.Join(got, " ") != "success/pin_unavailable" {
		t.Fatalf("transfer.defer %v, want one deferral", got)
	}
	if _, err := e.breakers.Force(e.ctx, "bmw-c", "BIFAST", breaker.Closed, "test-ops"); err != nil {
		t.Fatal(err)
	}
	e.drive(id, transfer.Succeeded, transfer.Failed)
	if got := e.attempts(id); len(got) != 1 || got[0].BankMiddleware != "bmw-c" {
		t.Fatalf("attempts %+v, want one through bmw-c", got)
	}
}

// O4.3: a transfer pinned to bmw-c and bmw-d fails on bmw-c and fails over
// to bmw-d, whose breaker then opens before the dispatch. It waits for
// bmw-d (never trying bmw-c again, though bmw-c is up), then is paid there.
func TestDeferredAfterFailoverNeverRetriesTriedRoute(t *testing.T) {
	e := newDeferEnv(t, deferRoutes, policy.Defer, dopts{breaker: breakerCfg()}, "bmw-c", "bmw-d")
	e.banks["bmw-c"].answers = []contract.BankResult{railDown}
	id := e.receiveOrigin("payments", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.dispatch.RunDispatch(e.ctx); err != nil { // bmw-c fails; the failover re-scoring leaves bmw-d
		t.Fatal(err)
	}
	if _, err := e.breakers.Force(e.ctx, "bmw-d", "BIFAST", breaker.Open, "test-ops"); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		e.runJobs()
		time.Sleep(35 * time.Millisecond)
	}
	tr, as, _ := e.store.GetTransfer(e.ctx, id)
	if tr.State != transfer.AttemptFailed || len(as) != 1 {
		t.Fatalf("with bmw-d's breaker open: %s, %d attempts; want ATTEMPT_FAILED after bmw-c only", tr.State, len(as))
	}
	if got := e.logged("transfer.defer", id); strings.Join(got, " ") != "success/pin_unavailable" {
		t.Fatalf("transfer.defer %v, want one deferral", got)
	}
	if _, err := e.breakers.Force(e.ctx, "bmw-d", "BIFAST", breaker.Closed, "test-ops"); err != nil {
		t.Fatal(err)
	}
	e.drive(id, transfer.Succeeded, transfer.Failed)
	var got []string
	for _, a := range e.attempts(id) {
		got = append(got, a.BankMiddleware+":"+string(a.Status))
	}
	if strings.Join(got, " ") != "bmw-c:FAILED bmw-d:SUCCEEDED" {
		t.Fatalf("attempts %v, want bmw-c then bmw-d", got)
	}
}

// Routing v1 never defers: the same drained pin has no effect there.
func TestRoutingV1NeverDefers(t *testing.T) {
	view, health := &lateCache{}, &liveHealth{}
	e := newDispatchEnv(t, dopts{routes: deferRoutes, mode: service.RoutingV1, policies: view, health: health, deferRecheck: 30 * time.Millisecond})
	view.c = policy.NewCache(e.store)
	if _, err := service.NewPolicies(e.store).Add(e.ctx, pinTo("bmw-c"), policy.Env{Now: time.Now(), MaxDays: 90,
		Routes: []policy.Route{{BankMiddleware: "bmw-c", Rail: "BIFAST"}}}); err != nil {
		t.Fatal(err)
	}
	if err := view.c.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	health.set("bmw-c/BIFAST", drained)
	id := e.receiveOrigin("payments", "750965.00")
	e.drive(id, transfer.Succeeded, transfer.Failed)
	if as := e.attempts(id); len(as) != 1 || as[0].BankMiddleware != "bmw-a" {
		t.Fatalf("v1 attempts %+v, want bmw-a", as)
	}
	if got := e.events("transfer.defer"); len(got) != 0 {
		t.Fatalf("transfer.defer in v1: %v", got)
	}
}
