//go:build integration

package health_test

import (
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/health"
)

// bankRoutes gives bmw-a two rails, so one can be observed and the other not.
const bankRoutes = `
version: 1
currency: IDR
rail_order: [BIFAST, RTOL]
bank_middlewares:
  - {name: bmw-a, rails: [BIFAST, RTOL]}
  - {name: bmw-c, rails: [BIFAST]}
rules: [bmw_enabled, route_drained]
`

// O5.1 (the bank-level signal, end of O2): bmw-a/BIFAST's own numbers make
// it degraded; bmw-a/RTOL has no calls, so it takes its bank's state
// (bank_degraded), is scored on BIFAST's numbers, and goes down with it when
// BIFAST's breaker opens (bank_down). bmw-c, another bank, isn't touched.
func TestBankSignalReachesUnobservedRail(t *testing.T) {
	e := newJobEnv(t)
	now := time.Now().UTC()
	for i := range 30 {
		id := e.attempt("bmw-a", now.Add(-2*time.Minute))
		status := `'SUCCEEDED', reason = NULL`
		if i%10 == 9 {
			status = `'FAILED', reason = 'RAIL_UNAVAILABLE'`
		}
		e.exec(`UPDATE attempts SET status = `+status+`, reached_bank = true, first_answer_at = created_at + interval '400 ms',
			final_at = created_at + interval '2 s' WHERE transfer_id = $1`, id)
	}
	if err := health.NewJob(e.store).Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	cfg := configOf(t, bankRoutes)
	snap := health.NewSnapshot(e.store, cfg, noBreakers{}, health.DefaultThresholds)
	if err := snap.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	if h := snap.Route("bmw-a", "BIFAST"); h.State != health.Degraded || h.StateReason != "low_success" {
		t.Fatalf("bmw-a/BIFAST %s %s, want degraded low_success", h.State, h.StateReason)
	}
	if h := snap.Route("bmw-a", "RTOL"); h.State != health.Degraded || h.StateReason != "bank_degraded" {
		t.Fatalf("bmw-a/RTOL %s %s, want degraded bank_degraded", h.State, h.StateReason)
	}
	if h := snap.Route("bmw-c", "BIFAST"); h.State != health.Healthy {
		t.Fatalf("bmw-c/BIFAST %s, want healthy", h.State)
	}
	if rh := snap.RouteHealth("bmw-a", "RTOL", time.Minute); rh.Calls != 30 || rh.Bad != 3 {
		t.Fatalf("bmw-a/RTOL scored on %d calls, %d bad; want BIFAST's 30 and 3", rh.Calls, rh.Bad)
	}
	if rh := snap.RouteHealth("bmw-c", "BIFAST", time.Minute); rh.Calls != 0 {
		t.Fatalf("bmw-c/BIFAST scored on %d calls, want its own 0", rh.Calls)
	}
	if j := e.journal("bmw-a/RTOL"); len(j) != 1 || j[0]["to_state"] != "degraded" || j[0]["reason"] != "bank_degraded" {
		t.Fatalf("RTOL journal = %+v", j)
	}
	var rtol []map[string]any
	for _, l := range e.events("transfer.route_health") {
		if l["rail"] == "RTOL" {
			rtol = append(rtol, l)
		}
	}
	if len(rtol) != 1 || rtol[0]["reason"] != "bank_degraded" || rtol[0]["outcome"] != "failure" || rtol[0]["level"] != "warn" {
		t.Fatalf("RTOL transfer.route_health = %+v", rtol)
	}

	open := health.NewSnapshot(e.store, cfg, openBreaker{"bmw-a/BIFAST"}, health.DefaultThresholds)
	if err := open.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	if h := open.Route("bmw-a", "RTOL"); h.State != health.Down || h.StateReason != "bank_down" {
		t.Fatalf("breaker open: bmw-a/RTOL %s %s, want down bank_down", h.State, h.StateReason)
	}
	if h := open.Route("bmw-c", "BIFAST"); h.State != health.Healthy {
		t.Fatalf("breaker open: bmw-c/BIFAST %s, want healthy", h.State)
	}
}
