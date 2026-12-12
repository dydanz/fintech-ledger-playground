//go:build integration

package service_test

import (
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// gateRoutes is rerouteRoutes with health_gate last among its filters (O5.1).
var gateRoutes = strings.Replace(rerouteRoutes, "amount_rail_limits, route_drained]",
	"amount_rail_limits, route_drained, health_gate]", 1)

// lateSnapshot is a health view whose snapshot is built once the env's
// store exists; healthy until then.
type lateSnapshot struct{ s *health.Snapshot }

func (v *lateSnapshot) RouteHealth(b, r string, target time.Duration) routing.RouteHealth {
	if v.s == nil {
		return routing.RouteHealth{State: "healthy"}
	}
	return v.s.RouteHealth(b, r, target)
}

func (v *lateSnapshot) SnapshotAt() time.Time {
	if v.s == nil {
		return time.Time{}
	}
	return v.s.SnapshotAt()
}

// O5.1, T§9: a bank says money moved on an attempt MOM had failed over
// from. Besides parking the transfer (Review Focus 1), its route is
// quarantined: route_health degraded with reason late_event, journaled and
// logged at error level, kept degraded by the refresh whatever its numbers
// say, and the engine v2's health_gate keeps new transfers off it while
// another route remains.
func TestLateEventQuarantines(t *testing.T) {
	view := &lateSnapshot{}
	e := newDispatchEnv(t, dopts{routes: gateRoutes, mode: service.RoutingActive, health: view})
	chain, err := routing.Parse([]byte(gateRoutes))
	if err != nil {
		t.Fatal(err)
	}
	snap := health.NewSnapshot(e.store, func() *routing.Config { return chain.Config() }, nil, health.DefaultThresholds)
	if err := snap.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	view.s = snap

	e.banks["bmw-a"].answers = []contract.BankResult{railDown}
	e.banks["bmw-c"].answers = []contract.BankResult{accepted}
	e.banks["bmw-c"].inquiry = processing
	id := e.receiveAt("022", "750965.00")
	e.drive(id, transfer.Accepted, transfer.Processing)
	first := e.attempts(id)[0]
	if first.BankMiddleware != "bmw-a" {
		t.Fatalf("first attempt through %s, want bmw-a", first.BankMiddleware)
	}
	if err := e.dispatch.ReceiveBankEvent(e.ctx, bankEvent(t, id, first.RequestID, "bmw-a", succeeded)); err != nil {
		t.Fatal(err)
	}
	rows, err := e.store.ListRouteHealth(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var row string
	for _, r := range rows {
		if r.BankMiddleware == "bmw-a" && r.Rail == "BIFAST" {
			row = r.State + "/" + r.Reason
		}
	}
	if row != "degraded/late_event" {
		t.Fatalf("bmw-a/BIFAST route_health %q, want degraded/late_event", row)
	}
	var logged bool
	for _, l := range e.events("transfer.route_health") {
		if l["bank_middleware"] == "bmw-a" && l["reason"] == "late_event" {
			logged = l["level"] == "error" && l["outcome"] == "failure" && l["to_state"] == "degraded"
		}
	}
	if !logged {
		t.Fatalf("no error-level transfer.route_health late_event: %v", e.events("transfer.route_health"))
	}

	for range 2 { // good numbers or none, the quarantine holds
		if err := snap.Refresh(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if h := snap.Route("bmw-a", "BIFAST"); h.State != health.Degraded || h.StateReason != "late_event" {
		t.Fatalf("after refresh: %s %s, want degraded late_event", h.State, h.StateReason)
	}

	e.banks["bmw-c"].answers = []contract.BankResult{succeeded}
	next := e.receiveAt("022", "750965.00")
	e.drive(next, transfer.Succeeded)
	if as := e.attempts(next); len(as) != 1 || as[0].BankMiddleware == "bmw-a" {
		t.Fatalf("new transfer: %+v, want one attempt, not through the quarantined bmw-a", as)
	}
	tr, _, _ := e.store.GetTransfer(e.ctx, next)
	var gated bool
	for _, d := range decisionOf(t, tr.Routing).Decisions {
		if d.Rule == routing.RuleHealthGate && d.BankMiddleware == "bmw-a" && !d.Kept && d.Reason == "degraded" {
			gated = true
		}
	}
	if !gated {
		t.Fatalf("decision %s: health_gate didn't drop bmw-a as degraded", tr.Routing)
	}
}
