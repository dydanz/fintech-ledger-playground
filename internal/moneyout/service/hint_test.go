//go:build integration

package service_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// hintRoutes is rerouteRoutes where preference weighs as much as risk, so a
// hint moves a route ahead of a slightly better one.
var hintRoutes = strings.NewReplacer(
	"rails: [BIFAST], target_p95: 60s, deadline: 15m, weights: {risk: 1}", "rails: [BIFAST], target_p95: 60s, deadline: 15m, weights: {risk: 0.5, preference: 0.5}",
	"scorers: [risk]", "scorers: [risk, preference]").Replace(rerouteRoutes)

// receiveHint stores a command whose origin hints bmw, for a beneficiary at
// bank 022.
func (e *env) receiveHint(bmw, amount string) string {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	cmd, err := contract.NewEvent(contract.EventTransferRequested, contract.StreamTransfer, id, 1, time.Now(), "4bf92f3577b34da6a3ce929d0e0e4736",
		contract.TransferRequested{Command: contract.CommandDoTransfer, TransferID: id, Amount: contract.Amount{Value: amount, Currency: "IDR"},
			Beneficiary: contract.Beneficiary{BankCode: "022", AccountNo: "0201245681"}, RequestedAt: time.Now().UTC(),
			Origin: &contract.Origin{ClientID: "payments", RoutingHint: &contract.RoutingHint{PreferBankMiddleware: bmw}}})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, _, err := e.intake.Receive(e.ctx, cmd); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// O4.4: a command's origin.routing_hint is stored on the transfer and read
// by the engine v2 at routing and again at a failover's re-scoring. bmw-d is
// drained when the transfer is routed, so bmw-a goes first; bmw-a fails, and
// with bmw-d back the re-scoring puts the hinted bmw-d ahead of bmw-c (which
// would win without the hint).
func TestHintReachesRoutingAndFailover(t *testing.T) {
	health := &liveHealth{}
	health.set("bmw-d/BIFAST", routing.RouteHealth{State: "down", Drained: true})
	e := newDispatchEnv(t, dopts{routes: hintRoutes, mode: service.RoutingActive, health: health})
	id := e.receiveHint("bmw-d", "750965.00")
	if tr, _, err := e.store.GetTransfer(e.ctx, id); err != nil || tr.RoutingHint != "bmw-d" {
		t.Fatalf("stored hint %q, %v", tr.RoutingHint, err)
	}
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	health.set("bmw-d/BIFAST", routing.RouteHealth{State: "healthy"})
	e.banks["bmw-a"].answers = []contract.BankResult{railDown}
	e.drive(id, transfer.Succeeded, transfer.Failed)
	var got []string
	for _, a := range e.attempts(id) {
		got = append(got, a.BankMiddleware+":"+string(a.Status))
	}
	if strings.Join(got, " ") != "bmw-a:FAILED bmw-d:SUCCEEDED" {
		t.Fatalf("attempts %v, want bmw-a then the hinted bmw-d", got)
	}
	var routed bool
	for _, l := range e.events("transfer.route") {
		if l["transfer_id"] == id {
			routed = l["routing_hint"] == "bmw-d"
		}
	}
	if !routed {
		t.Fatalf("transfer.route doesn't carry routing_hint: %v", e.events("transfer.route"))
	}
	tr, _, _ := e.store.GetTransfer(e.ctx, id)
	rr := reroutesOf(t, tr)
	if len(rr) != 1 {
		t.Fatalf("reroutes %+v", rr)
	}
	for _, s := range rr[0].Routing.Scores {
		if s.BankMiddleware == "bmw-d" && s.Reasons["preference"] != "hint" {
			t.Fatalf("the re-scoring's bmw-d score %+v, want preference hint", s)
		}
	}

	// Without a hint, the same failover goes to bmw-c.
	health.set("bmw-d/BIFAST", routing.RouteHealth{State: "down", Drained: true})
	plain := e.receiveOrigin("payments", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	health.set("bmw-d/BIFAST", routing.RouteHealth{State: "healthy"})
	e.banks["bmw-a"].answers = []contract.BankResult{railDown}
	e.drive(plain, transfer.Succeeded, transfer.Failed)
	if as := e.attempts(plain); len(as) != 2 || as[1].BankMiddleware != "bmw-c" {
		t.Fatalf("without a hint: %+v, want bmw-a then bmw-c", as)
	}
}

// O4.4: the router reads the hint too: with every route up, the hinted
// bmw-c goes ahead of bmw-a, which leads without a hint.
func TestHintMovesFirstRoute(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: hintRoutes, mode: service.RoutingActive, health: &liveHealth{}})
	plain := e.receiveOrigin("payments", "750965.00")
	hinted := e.receiveHint("bmw-c", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{plain: "bmw-a/BIFAST", hinted: "bmw-c/BIFAST"} {
		tr, _, err := e.store.GetTransfer(e.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got := first(decisionOf(t, tr.Routing)); got != want {
			t.Fatalf("first route %s, want %s (hint %q)", got, want, tr.RoutingHint)
		}
	}
	tr, _, _ := e.store.GetTransfer(e.ctx, hinted)
	for _, s := range decisionOf(t, tr.Routing).Scores {
		if s.BankMiddleware == "bmw-c" && s.Reasons["preference"] != "hint" {
			t.Fatalf("bmw-c score %+v, want preference hint", s)
		}
	}
}

// O4.4 with O4.3: a deferred transfer's recheck reads the hint as well.
// The hard pin names bmw-c and bmw-d, both drained at routing; when both
// are back, the hinted bmw-d takes it, where bmw-c would without a hint.
func TestHintKeptThroughDeferral(t *testing.T) {
	routes := strings.NewReplacer(
		"rails: [BIFAST], target_p95: 60s, deadline: 15m, weights: {risk: 1}", "rails: [BIFAST], target_p95: 60s, deadline: 15m, weights: {risk: 0.5, preference: 0.5}",
		"scorers: [risk]", "scorers: [risk, preference]").Replace(deferRoutes)
	e := newDeferEnv(t, routes, policy.Defer, dopts{}, "bmw-c", "bmw-d")
	e.health.set("bmw-c/BIFAST", drained)
	e.health.set("bmw-d/BIFAST", drained)
	hinted := e.receiveHint("bmw-d", "750965.00")
	plain := e.receiveOrigin("payments", "750965.00")
	e.runJobs()
	for _, id := range []string{hinted, plain} {
		if tr, _, _ := e.store.GetTransfer(e.ctx, id); tr.State != transfer.Routed || tr.NextDispatchAt == nil {
			t.Fatalf("while drained: %s, next_dispatch_at %v; want deferred", tr.State, tr.NextDispatchAt)
		}
	}
	e.health.set("bmw-c/BIFAST", routing.RouteHealth{State: "healthy"})
	e.health.set("bmw-d/BIFAST", routing.RouteHealth{State: "healthy"})
	time.Sleep(35 * time.Millisecond)
	e.drive(hinted, transfer.Succeeded, transfer.Failed)
	e.drive(plain, transfer.Succeeded, transfer.Failed)
	if as := e.attempts(hinted); len(as) != 1 || as[0].BankMiddleware != "bmw-d" {
		t.Fatalf("hinted: %+v, want one attempt through bmw-d", as)
	}
	if as := e.attempts(plain); len(as) != 1 || as[0].BankMiddleware != "bmw-c" {
		t.Fatalf("without a hint: %+v, want one attempt through bmw-c", as)
	}
}
