//go:build integration

package service_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/breaker"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// rerouteRoutes is a version 2 file with three BIFAST routes that the
// engine v2 ranks bmw-a, bmw-c, bmw-d by their declared availability while
// nothing is measured. Routing v1 keeps the same, configured, order.
const rerouteRoutes = `
version: 2
currency: IDR
rail_order: [BIFAST]
bank_middlewares:
  - {name: bmw-a, rails: [BIFAST], declared_sla: {availability: 99.9, p95_final: 10s}}
  - {name: bmw-c, rails: [BIFAST], declared_sla: {availability: 99.5, p95_final: 10s}}
  - {name: bmw-d, rails: [BIFAST], declared_sla: {availability: 99.0, p95_final: 10s}}
limits:
  BIFAST: {max: 250000000}
service_classes:
  instant: {match: {max: 250000000}, rails: [BIFAST], target_p95: 60s, deadline: 15m, weights: {risk: 1}}
  high_value: {match: {min: 250000001}, rails: [BIFAST], target_p95: 30m, deadline: 30m, weights: {risk: 1}}
filters: [bmw_enabled, rail_capability, amount_rail_limits, route_drained]
scorers: [risk]
`

// liveHealth is a health snapshot a test changes while transfers are in
// flight, as the instance's refresh would.
type liveHealth struct {
	mu     sync.Mutex
	routes map[string]routing.RouteHealth // by "<bmw>/<rail>"; missing: healthy, nothing measured
}

func (h *liveHealth) RouteHealth(bmw, rail string, _ time.Duration) routing.RouteHealth {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r, ok := h.routes[bmw+"/"+rail]; ok {
		return r
	}
	return routing.RouteHealth{State: "healthy"}
}
func (h *liveHealth) SnapshotAt() time.Time { return time.Now() }

func (h *liveHealth) set(route string, r routing.RouteHealth) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.routes == nil {
		h.routes = map[string]routing.RouteHealth{}
	}
	h.routes[route] = r
}

// degraded is a route that failed half of its last 200 calls.
var degraded = routing.RouteHealth{State: "degraded", Calls: 200, Bad: 100, Finals: 200, FinalP95: 2 * time.Second}

type rerouteEntry struct {
	AfterAttempt int            `json:"after_attempt"`
	FromIndex    int            `json:"from_index"`
	Routing      routing.Result `json:"routing"`
}

func reroutesOf(t *testing.T, tr repository.Transfer) []rerouteEntry {
	t.Helper()
	var out []rerouteEntry
	if len(tr.Reroutes) == 0 {
		return nil
	}
	if err := json.Unmarshal(tr.Reroutes, &out); err != nil {
		t.Fatalf("reroutes %s: %v", tr.Reroutes, err)
	}
	return out
}

func who(as []repository.Attempt) string {
	var out []string
	for _, a := range as {
		out = append(out, a.BankMiddleware+":"+a.Status)
	}
	return strings.Join(out, " ")
}

// O2.4, T§8.4: bmw-a refuses with RAIL_UNAVAILABLE (retry elsewhere). The
// stored second route, bmw-c, has degraded since routing. In active mode the
// failover runs the chain again over the routes not yet tried, with the
// snapshot as it is now, and goes to bmw-d; the new ranking is appended to
// the transfer and journaled as TransferRerouted. In v1 and shadow mode the
// stored list acts, as before O2.4: bmw-c.
func TestFailoverPicksBestNow(t *testing.T) {
	for _, c := range []struct {
		mode service.RoutingMode
		want string
	}{
		{service.RoutingActive, "bmw-a:FAILED bmw-d:SUCCEEDED"},
		{service.RoutingShadow, "bmw-a:FAILED bmw-c:SUCCEEDED"},
		{service.RoutingV1, "bmw-a:FAILED bmw-c:SUCCEEDED"},
	} {
		t.Run(string(c.mode), func(t *testing.T) {
			h := &liveHealth{}
			e := newDispatchEnv(t, dopts{routes: rerouteRoutes, health: h, mode: c.mode})
			e.banks["bmw-a"].answers = []contract.BankResult{railDown}
			e.banks["bmw-a"].onTransfer = func(contract.TransferRequest) { h.set("bmw-c/BIFAST", degraded) }
			id := e.receiveAt("022", "1000000.00")
			tr := e.drive(id, transfer.Succeeded, transfer.Failed)
			if got := who(e.attempts(id)); got != c.want {
				t.Fatalf("attempts %s, want %s", got, c.want)
			}
			rr := reroutesOf(t, tr)
			j := strings.Join(e.journal(id), " ")
			if c.mode != service.RoutingActive {
				if len(rr) != 0 || strings.Contains(j, "TransferRerouted") {
					t.Fatalf("%s mode rerouted: %s; journal %s", c.mode, tr.Reroutes, j)
				}
				return
			}
			if j != "TransferReceived TransferRouted AttemptDispatching AttemptFailed TransferRerouted AttemptDispatching TransferSucceeded" {
				t.Fatalf("journal = %s", j)
			}
			if len(rr) != 1 || rr[0].AfterAttempt != 1 || rr[0].FromIndex != 1 || rr[0].Routing.Version != 2 ||
				first(rr[0].Routing) != "bmw-d/BIFAST" || len(rr[0].Routing.Candidates) != 2 {
				t.Fatalf("reroutes = %s", tr.Reroutes)
			}
			if !slices.ContainsFunc(rr[0].Routing.Decisions, func(d routing.Decision) bool {
				return d.BankMiddleware == "bmw-a" && d.Rule == "already_tried" && !d.Kept
			}) {
				t.Fatalf("bmw-a not dropped as already tried: %s", tr.Reroutes)
			}
			e.wantEvent("transfer.reroute", map[string]any{"transfer_id": id, "outcome": "success", "attempt_no": float64(1),
				"from_bank_middleware": "bmw-a", "from_rail": "BIFAST", "result_reason": "RAIL_UNAVAILABLE",
				"bank_middleware": "bmw-d", "rail": "BIFAST", "candidates": float64(2), "service_class": "instant"})
			e.oneResult(id, contract.StatusSucceeded, "", "bmw-d")
		})
	}
}

// Review Focus 1: while an attempt is open (UNKNOWN after a timeout), no
// failover and no re-scoring happens, however the routes change and
// however often the dispatcher runs; the database refuses a second open
// attempt even if code tried. Only the attempt's definite failure, found
// by the inquiry, reroutes, racing the dispatcher.
func TestRerouteNeverWhileAttemptOpen(t *testing.T) {
	h := &liveHealth{}
	e := newDispatchEnv(t, dopts{routes: rerouteRoutes, health: h, mode: service.RoutingActive, timeout: 200 * time.Millisecond})
	e.banks["bmw-a"].delay = time.Second
	e.banks["bmw-a"].inquiry = unknownRes
	id := e.receiveAt("022", "1000000.00")
	e.drive(id, transfer.Unknown)
	h.set("bmw-a/BIFAST", degraded)
	h.set("bmw-c/BIFAST", degraded)
	for range 20 {
		if err := e.dispatch.RunDispatch(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if as := e.attempts(id); len(as) != 1 || as[0].Status != "UNKNOWN" {
		t.Fatalf("attempts while UNKNOWN: %s", who(as))
	}
	if tr, _, _ := e.store.GetTransfer(e.ctx, id); len(tr.Reroutes) != 0 {
		t.Fatalf("rerouted while UNKNOWN: %s", tr.Reroutes)
	}
	err := e.store.InTx(e.ctx, func(tx *repository.Tx) error {
		_, err := tx.InsertAttempt(e.ctx, repository.Attempt{TransferID: id, AttemptNo: 2, RequestID: "01a210a5-5380-7000-8000-0000000000f2",
			BankMiddleware: "bmw-d", Rail: "BIFAST", Status: "DISPATCHING"})
		return err
	})
	if !errors.Is(err, repository.ErrAttemptOpen) { // the unique index attempts_one_open
		t.Fatalf("a second open attempt was not refused: %v", err)
	}

	// The inquiry now finds a definite failure while dispatchers run.
	e.banks["bmw-a"].mu.Lock()
	e.banks["bmw-a"].inquiry = railDown
	e.banks["bmw-a"].mu.Unlock()
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = e.dispatch.RunDispatch(e.ctx)
				}
			}
		}()
	}
	tr := e.drive(id, transfer.Succeeded, transfer.Failed)
	close(stop)
	wg.Wait()
	if got := who(e.attempts(id)); got != "bmw-a:FAILED bmw-d:SUCCEEDED" {
		t.Fatalf("attempts %s", got)
	}
	if rr := reroutesOf(t, tr); len(rr) != 1 || first(rr[0].Routing) != "bmw-d/BIFAST" {
		t.Fatalf("reroutes = %s", tr.Reroutes)
	}
}

// O2.4: nothing left after the re-scoring (the other routes were drained
// since routing): FAILED with the attempt's reason, as when the stored list
// runs out, and one result to the core. The empty ranking is still
// appended and journaled.
func TestRerouteEmptyFails(t *testing.T) {
	h := &liveHealth{}
	e := newDispatchEnv(t, dopts{routes: rerouteRoutes, health: h, mode: service.RoutingActive})
	e.banks["bmw-a"].answers = []contract.BankResult{railDown}
	e.banks["bmw-a"].onTransfer = func(contract.TransferRequest) {
		h.set("bmw-c/BIFAST", routing.RouteHealth{State: "down", Drained: true})
		h.set("bmw-d/BIFAST", routing.RouteHealth{State: "down", Drained: true})
	}
	id := e.receiveAt("022", "1000000.00")
	tr := e.drive(id, transfer.Succeeded, transfer.Failed)
	if tr.State != transfer.Failed || who(e.attempts(id)) != "bmw-a:FAILED" {
		t.Fatalf("%s, attempts %s", tr.State, who(e.attempts(id)))
	}
	e.oneResult(id, contract.StatusFailed, contract.ReasonRailUnavailable, "bmw-a")
	if rr := reroutesOf(t, tr); len(rr) != 1 || len(rr[0].Routing.Candidates) != 0 {
		t.Fatalf("reroutes = %s", tr.Reroutes)
	}
	if j := strings.Join(e.journal(id), " "); j != "TransferReceived TransferRouted AttemptDispatching AttemptFailed TransferRerouted TransferFailed" {
		t.Fatalf("journal = %s", j)
	}
	e.wantEvent("transfer.reroute", map[string]any{"transfer_id": id, "outcome": "denied", "reason": "no_candidate",
		"result_reason": "RAIL_UNAVAILABLE", "from_bank_middleware": "bmw-a"})
}

// O6.2: routing kept only the routes in the best health state: bank A's,
// healthy, with C and D degraded. A's breaker then opens before the
// dispatch, so every stored route is skipped. In active mode the dispatcher
// runs the engine v2 again over the routes the transfer hasn't tried
// (transfer.reroute no_route_left) and pays it through a degraded bank,
// rather than failing it RAIL_UNAVAILABLE (O6.2's down-a run: 14 failed so).
func TestRoutesRunOutReroutes(t *testing.T) {
	routes := strings.Replace(rerouteRoutes, "filters: [bmw_enabled, rail_capability, amount_rail_limits, route_drained]",
		"filters: [bmw_enabled, rail_capability, amount_rail_limits, route_drained, breaker_open, health_gate]", 1)
	health := &liveHealth{}
	health.set("bmw-c/BIFAST", routing.RouteHealth{State: "degraded", Calls: 50})
	health.set("bmw-d/BIFAST", routing.RouteHealth{State: "degraded", Calls: 50})
	e := newDispatchEnv(t, dopts{routes: routes, mode: service.RoutingActive, health: health, breaker: breakerCfg()})
	id := e.receiveAt("022", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.candidatesOf(id); len(got) != 1 || got[0] != "bmw-a" {
		t.Fatalf("routes %v, want only bmw-a (the one healthy route)", got)
	}
	e.openA()
	e.drive(id, transfer.Succeeded)
	as := e.attempts(id)
	if len(as) != 1 || (as[0].BankMiddleware != "bmw-c" && as[0].BankMiddleware != "bmw-d") {
		t.Fatalf("attempts %+v, want one through a degraded bank (C or D)", as)
	}
	var causes []string
	for _, l := range e.events("transfer.reroute") {
		if l["transfer_id"] == id {
			causes = append(causes, l["outcome"].(string)+"/"+l["cause"].(string))
		}
	}
	if strings.Join(causes, " ") != "success/no_route_left" {
		t.Fatalf("transfer.reroute %v, want one success/no_route_left", causes)
	}
}

// O6.2: the same, but no route is left that isn't down: the transfer
// fails RAIL_UNAVAILABLE as before, with no reroute.
func TestRoutesRunOutNoneLeftFails(t *testing.T) {
	routes := strings.Replace(withoutD(rerouteRoutes), "filters: [bmw_enabled, rail_capability, amount_rail_limits, route_drained]",
		"filters: [bmw_enabled, rail_capability, amount_rail_limits, route_drained, breaker_open, health_gate]", 1)
	e := newDispatchEnv(t, dopts{routes: routes, mode: service.RoutingActive, health: &liveHealth{}, breaker: breakerCfg()})
	id := e.receiveAt("022", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.openA()
	if _, err := e.breakers.Force(e.ctx, "bmw-c", "BIFAST", breaker.Open, "test-ops"); err != nil {
		t.Fatal(err)
	}
	tr := e.drive(id, transfer.Failed)
	if as := e.attempts(id); len(as) != 0 || tr.State != transfer.Failed {
		t.Fatalf("%s with %+v, want FAILED with no attempt", tr.State, as)
	}
	for _, l := range e.events("transfer.reroute") {
		if l["transfer_id"] == id {
			t.Fatalf("transfer.reroute %v, want none", l)
		}
	}
}

func withoutD(routes string) string {
	return strings.Replace(routes, "  - {name: bmw-d, rails: [BIFAST], declared_sla: {availability: 99.0, p95_final: 10s}}\n", "", 1)
}

// O6.2: the instance's snapshot doesn't see yet that bank A's daily quota
// is used up (another transfer just took the last of it), so routing keeps
// A alone (C and D degraded), and the dispatcher's claim then skips it. The
// rerouting leaves out the skipped route too and pays it through C or D,
// rather than appending A again or failing.
func TestRoutesRunOutSkippedRouteLeftOut(t *testing.T) {
	routes := strings.Replace(quotaRoutes("{daily_count: 1}"), "filters: [bmw_enabled, rail_capability, amount_rail_limits, route_drained]",
		"filters: [bmw_enabled, rail_capability, amount_rail_limits, route_drained, route_quota, health_gate]", 1)
	health := &liveHealth{}
	health.set("bmw-c/BIFAST", routing.RouteHealth{State: "degraded", Calls: 50})
	health.set("bmw-d/BIFAST", routing.RouteHealth{State: "degraded", Calls: 50})
	e := newDispatchEnv(t, dopts{routes: routes, mode: service.RoutingActive, health: health, usage: fixedUsage{}})
	first := e.receiveAt("022", "750965.00")
	e.drive(first, transfer.Succeeded)
	if as := e.attempts(first); len(as) != 1 || as[0].BankMiddleware != "bmw-a" {
		t.Fatalf("first transfer: %+v, want bmw-a (its quota's one transfer)", as)
	}
	id := e.receiveAt("022", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.candidatesOf(id); len(got) != 1 || got[0] != "bmw-a" {
		t.Fatalf("routes %v, want only bmw-a (the snapshot sees its quota free)", got)
	}
	e.drive(id, transfer.Succeeded)
	if as := e.attempts(id); len(as) != 1 || as[0].BankMiddleware == "bmw-a" {
		t.Fatalf("attempts %+v, want one through C or D", as)
	}
	n := 0
	for _, l := range e.events("transfer.reroute") {
		if l["transfer_id"] == id {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d transfer.reroute lines, want 1", n)
	}
}

// O6.2: a route the transfer already tried isn't tried again when its
// routes run out. Bank C fails it (definite, retry elsewhere); the
// failover's ranking keeps A alone (D degraded); A's breaker then opens.
// The rerouting leaves C out and pays it through D.
func TestRoutesRunOutNeverRetriesTriedRoute(t *testing.T) {
	routes := strings.Replace(rerouteRoutes, "filters: [bmw_enabled, rail_capability, amount_rail_limits, route_drained]",
		"filters: [bmw_enabled, rail_capability, amount_rail_limits, route_drained, breaker_open, health_gate]", 1)
	health := &liveHealth{}
	health.set("bmw-a/BIFAST", routing.RouteHealth{State: "degraded", Calls: 50})
	health.set("bmw-d/BIFAST", routing.RouteHealth{State: "degraded", Calls: 50})
	e := newDispatchEnv(t, dopts{routes: routes, mode: service.RoutingActive, health: health, breaker: breakerCfg()})
	e.banks["bmw-c"].answers = []contract.BankResult{railDown}
	id := e.receiveAt("022", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.candidatesOf(id); len(got) != 1 || got[0] != "bmw-c" {
		t.Fatalf("routes %v, want only bmw-c", got)
	}
	health.set("bmw-a/BIFAST", routing.RouteHealth{State: "healthy", Calls: 50})
	if err := e.dispatch.RunDispatch(e.ctx); err != nil { // C fails it; the failover ranks A alone
		t.Fatal(err)
	}
	e.openA()
	e.drive(id, transfer.Succeeded)
	as := e.attempts(id)
	if len(as) != 2 || as[0].BankMiddleware != "bmw-c" || as[1].BankMiddleware != "bmw-d" {
		t.Fatalf("attempts %+v, want bmw-c then bmw-d", as)
	}
}
