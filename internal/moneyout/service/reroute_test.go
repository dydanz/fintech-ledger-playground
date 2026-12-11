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
