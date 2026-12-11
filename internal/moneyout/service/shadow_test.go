//go:build integration

package service_test

import (
	"encoding/json"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
)

// shadowRoutes is a version 2 file where routing v1 and the engine v2
// disagree on the first route for a small transfer to bank 022: v1 keeps the
// configured order (bmw-a first), v2's risk scorer prefers bmw-d, whose
// declared availability is higher (no calls measured: the prior decides).
// To bank 014 both put bmw-b's INTRABANK first.
const shadowRoutes = `
version: 2
currency: IDR
rail_order: [INTRABANK, BIFAST, RTOL, SKNBI, RTGS]
bank_middlewares:
  - {name: bmw-a, rails: [BIFAST, RTOL], declared_sla: {availability: 97.0, p95_final: 10s}}
  - {name: bmw-b, rails: [INTRABANK], home_bank: "014", declared_sla: {availability: 99.99, p95_final: 5s}}
  - {name: bmw-d, rails: [BIFAST, SKNBI, RTGS], declared_sla: {availability: 99.9, p95_final: 10s}}
limits:
  BIFAST: {max: 250000000}
  RTOL: {max: 50000000}
  SKNBI: {max: 1000000000}
  RTGS: {min: 100000000}
service_classes:
  instant: {match: {max: 250000000}, rails: [INTRABANK, BIFAST, RTOL], target_p95: 60s, deadline: 15m, weights: {risk: 1}}
  high_value: {match: {min: 250000001}, rails: [RTGS, SKNBI], target_p95: 30m, deadline: 30m, weights: {risk: 1}}
filters: [bmw_enabled, rail_capability, amount_rail_limits, rail_window, route_drained, breaker_open]
scorers: [risk, preference]
`

// modeRoutes gives both chains of one file, as routing.Watcher does.
type modeRoutes struct{ v1, v2 *routing.Chain }

func (m modeRoutes) Chain() *routing.Chain { return m.v1 }
func (m modeRoutes) ChainFor(mode routing.Mode) *routing.Chain {
	if mode == routing.ModeV2 {
		return m.v2
	}
	return m.v1
}

func (e *env) modeRouter(mode service.RoutingMode) *service.Router {
	e.t.Helper()
	deps := routing.Deps{Health: noMeasurements{}}
	v1, err := routing.ParseMode([]byte(shadowRoutes), deps, routing.ModeV1)
	if err != nil {
		e.t.Fatal(err)
	}
	v2, err := routing.ParseMode([]byte(shadowRoutes), deps, routing.ModeV2)
	if err != nil {
		e.t.Fatal(err)
	}
	return service.NewRouter(e.store, modeRoutes{v1, v2}, func() time.Time { return midweek }).WithMode(mode)
}

// noMeasurements is a health snapshot with no calls on any route: risk is
// the declared prior.
type noMeasurements struct{}

func (noMeasurements) RouteHealth(string, string, time.Duration) routing.RouteHealth {
	return routing.RouteHealth{State: "healthy"}
}
func (noMeasurements) SnapshotAt() time.Time { return midweek }

func decisionOf(t *testing.T, raw json.RawMessage) routing.Result {
	t.Helper()
	var r routing.Result
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("decision %s: %v", raw, err)
	}
	return r
}

func first(r routing.Result) string {
	if len(r.Candidates) == 0 {
		return ""
	}
	return r.Candidates[0].BankMiddleware + "/" + r.Candidates[0].Rail
}

// T§8.5: in shadow mode routing v1 still decides (routing, and so the
// dispatch), and the engine v2's decision is stored beside it.
func TestShadowStoresBothActsOnV1(t *testing.T) {
	e := newEnv(t)
	id := e.receiveAt("022", "1000000.00")
	if err := e.modeRouter(service.RoutingShadow).Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	tr, _, err := e.store.GetTransfer(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	acted, shadow := decisionOf(t, tr.Routing), decisionOf(t, tr.RoutingShadow)
	if tr.RoutingMode != "shadow" {
		t.Fatalf("routing_mode %q, want shadow", tr.RoutingMode)
	}
	if acted.Version != 0 || first(acted) != "bmw-a/BIFAST" {
		t.Fatalf("acted on %s (decision v%d), want routing v1's bmw-a/BIFAST", first(acted), acted.Version)
	}
	if shadow.Version != 2 || first(shadow) != "bmw-d/BIFAST" || len(shadow.Scores) == 0 {
		t.Fatalf("shadow %s (decision v%d), want the engine v2's bmw-d/BIFAST with scores", first(shadow), shadow.Version)
	}
}

// T§8.5: active switches over: the engine v2 decides, nothing is shadowed.
func TestActiveActsOnV2(t *testing.T) {
	e := newEnv(t)
	id := e.receiveAt("022", "1000000.00")
	if err := e.modeRouter(service.RoutingActive).Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	tr, _, err := e.store.GetTransfer(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	acted := decisionOf(t, tr.Routing)
	if tr.RoutingMode != "active" || acted.Version != 2 || first(acted) != "bmw-d/BIFAST" || tr.RoutingShadow != nil {
		t.Fatalf("mode %q acted on %s (v%d), shadow %s; want active, bmw-d/BIFAST v2, no shadow", tr.RoutingMode, first(acted), acted.Version, tr.RoutingShadow)
	}
	e.wantEvent("transfer.route", map[string]any{"transfer_id": id, "routing_mode": "active", "bank_middleware": "bmw-d",
		"service_class": "instant"})
}

// v1, the default, runs routing v1 alone and stores no shadow.
func TestV1ModeStoresNoShadow(t *testing.T) {
	e := newEnv(t)
	id := e.receiveAt("022", "1000000.00")
	if err := e.modeRouter(service.RoutingV1).Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	tr, _, err := e.store.GetTransfer(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if acted := decisionOf(t, tr.Routing); tr.RoutingMode != "v1" || acted.Version != 0 || first(acted) != "bmw-a/BIFAST" || tr.RoutingShadow != nil {
		t.Fatalf("mode %q acted on %s (v%d), shadow %s", tr.RoutingMode, first(acted), acted.Version, tr.RoutingShadow)
	}
	for _, r := range e.events("transfer.route") {
		if _, ok := r["shadow_diff"]; ok {
			t.Fatalf("shadow_diff logged in v1 mode: %v", r)
		}
	}
}

// T§8.5, T§11.2: a transfer.route line in shadow mode says whether the
// engine v2's first route differs (shadow_diff) and which it is, so the
// dashboard counts differences by first candidate; with the same first
// route it says false.
func TestShadowDiffLogged(t *testing.T) {
	e := newEnv(t)
	diff := e.receiveAt("022", "1000000.00") // v1 bmw-a, v2 bmw-d
	same := e.receiveAt("014", "1000000.00") // INTRABANK at the home bank: both bmw-b
	if err := e.modeRouter(service.RoutingShadow).Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.wantEvent("transfer.route", map[string]any{"transfer_id": diff, "outcome": "success", "routing_mode": "shadow",
		"bank_middleware": "bmw-a", "rail": "BIFAST", "shadow_diff": true, "shadow_bank_middleware": "bmw-d", "shadow_rail": "BIFAST",
		"service_class": "instant", "client_id": ""})
	e.wantEvent("transfer.route", map[string]any{"transfer_id": same, "routing_mode": "shadow", "bank_middleware": "bmw-b",
		"shadow_diff": false})
	for _, r := range e.events("transfer.route") {
		if r["transfer_id"] == diff {
			if _, ok := r["shadow_score"]; !ok {
				t.Fatalf("no shadow_score: %v", r)
			}
			if _, ok := r["shadow_risk"]; !ok {
				t.Fatalf("no shadow_risk: %v", r)
			}
		}
	}
}
