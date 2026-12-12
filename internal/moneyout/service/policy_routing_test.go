//go:build integration

package service_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// policyRoutes is rerouteRoutes with client_policy (O4.2): bmw-a has the
// best declared availability, so without a policy it goes first.
var policyRoutes = strings.Replace(rerouteRoutes, "amount_rail_limits, route_drained]",
	"amount_rail_limits, route_drained, client_policy]", 1)

// O4.2 through MOM: a policy added with the CLI's service reaches the
// router through the cache, and in active mode a transfer of that client
// goes only where its hard pin says, also at a failover; another client's
// transfer isn't affected. transfer.route and transfer.reroute name the
// policy, and the stored decision records it.
func TestClientPoliciesApplyInActiveMode(t *testing.T) {
	view := &lateCache{}
	e := newDispatchEnv(t, dopts{routes: policyRoutes, mode: service.RoutingActive, policies: view})
	cache := policy.NewCache(e.store)
	view.c = cache
	pin := pinTo("bmw-c")
	pin.BankMiddlewares = []string{"bmw-c", "bmw-d"}
	env := policy.Env{Now: time.Now(), MaxDays: 90, Routes: []policy.Route{{BankMiddleware: "bmw-a", Rail: "BIFAST"},
		{BankMiddleware: "bmw-c", Rail: "BIFAST"}, {BankMiddleware: "bmw-d", Rail: "BIFAST"}}}
	p, err := service.NewPolicies(e.store).Add(e.ctx, pin, env)
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}

	e.banks["bmw-c"].answers = []contract.BankResult{railDown} // fails over: only bmw-d is left
	pinned := e.receiveOrigin("payments", "750965.00")
	other := e.receiveOrigin("refunds", "750965.00")
	e.drive(pinned, transfer.Succeeded)
	e.drive(other, transfer.Succeeded)

	var got []string
	for _, a := range e.attempts(pinned) {
		got = append(got, a.BankMiddleware+":"+string(a.Status))
	}
	if strings.Join(got, " ") != "bmw-c:FAILED bmw-d:SUCCEEDED" {
		t.Fatalf("pinned attempts %v, want bmw-c then bmw-d (never bmw-a)", got)
	}
	if as := e.attempts(other); len(as) != 1 || as[0].BankMiddleware != "bmw-a" {
		t.Fatalf("other client's attempts %+v, want bmw-a", as)
	}
	tr, _, _ := e.store.GetTransfer(e.ctx, pinned)
	if !strings.Contains(string(tr.Routing), `"rule": "client_policy"`) || !strings.Contains(string(tr.Routing), p.ID) {
		t.Fatalf("stored decision doesn't record the pin: %s", tr.Routing)
	}
	for _, ev := range []string{"transfer.route", "transfer.reroute"} {
		var found bool
		for _, l := range e.events(ev) {
			if l["transfer_id"] == pinned {
				ids, _ := l["policies"].([]any)
				found = len(ids) == 1 && ids[0] == p.ID
			}
			if l["transfer_id"] == other && l["policies"] != nil {
				t.Errorf("%s for the other client names policies: %v", ev, l["policies"])
			}
		}
		if !found {
			t.Errorf("%s for the pinned transfer doesn't name %s: %v", ev, p.ID, e.events(ev))
		}
	}
}

// lateCache is the policy view of a cache made after the dispatch env,
// since the cache needs the env's store.
type lateCache struct{ c *policy.Cache }

func (v *lateCache) Match(r policy.Request, at time.Time) []policy.Policy { return v.c.Match(r, at) }

// receiveOrigin stores a command with origin.client_id client, for a
// beneficiary at bank 022.
func (e *env) receiveOrigin(client, amount string) string {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	cmd, err := contract.NewEvent(contract.EventTransferRequested, contract.StreamTransfer, id, 1, time.Now(), "4bf92f3577b34da6a3ce929d0e0e4736",
		contract.TransferRequested{Command: contract.CommandDoTransfer, TransferID: id, Amount: contract.Amount{Value: amount, Currency: "IDR"},
			Beneficiary: contract.Beneficiary{BankCode: "022", AccountNo: "0201245681"}, RequestedAt: time.Now().UTC(),
			Origin: &contract.Origin{ClientID: client}})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, _, err := e.intake.Receive(e.ctx, cmd); err != nil {
		e.t.Fatal(err)
	}
	return id
}
