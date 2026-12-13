//go:build integration

package health_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/repository"
)

// journal is every RouteHealthChanged in the outbox for route, in order.
func (e *jenv) journal(route string) []map[string]any {
	e.t.Helper()
	rows, err := e.pool.Query(e.ctx, `SELECT payload FROM outbox ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			e.t.Fatal(err)
		}
		var env contract.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			e.t.Fatal(err)
		}
		if env.EventType != contract.EventRouteHealthChanged || env.StreamID != route || env.StreamType != contract.StreamRoute {
			continue
		}
		var p map[string]any
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			e.t.Fatal(err)
		}
		p["stream_version"] = env.StreamVersion
		out = append(out, p)
	}
	return out
}

// events is every log line of event, as maps.
func (e *jenv) events(event string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["event"] == event {
			out = append(out, m)
		}
	}
	return out
}

func known(b, r string) bool { return (b == "bmw-a" || b == "bmw-c") && r == "BIFAST" }

// T§11.1: a drain is one RouteHealthChanged (who, why) and one
// transfer.route_health line (who, never the reason text); the route is
// down and drained in every instance's snapshot after a refresh, and the
// route_drained filter drops it. Undrain brings it back healthy, once.
func TestDrainJournaledAndLogged(t *testing.T) {
	e := newJobEnv(t)
	now := time.Now()
	req := health.DrainRequest{BankMiddleware: "bmw-a", Rail: "BIFAST", Drain: true, By: "ops-alice",
		Reason: "bank A planned core banking upgrade", Known: known}
	if changed, err := health.Drain(e.ctx, e.store, req, now); err != nil || !changed {
		t.Fatalf("drain: %v %v", changed, err)
	}
	if changed, err := health.Drain(e.ctx, e.store, req, now); err != nil || changed {
		t.Fatalf("second drain: changed %v, %v; want no change", changed, err)
	}
	j := e.journal("bmw-a/BIFAST")
	if len(j) != 1 || j[0]["to_state"] != "down" || j[0]["reason"] != "drained" || j[0]["actor"] != "ops-alice" ||
		j[0]["drain_reason"] != req.Reason || j[0]["stream_version"] != int64(1) {
		t.Fatalf("journal = %+v", j)
	}
	logs := e.events("transfer.route_health")
	if len(logs) != 2 || logs[0]["outcome"] != "failure" || logs[0]["reason"] != "drained" || logs[0]["level"] != "warn" ||
		logs[0]["actor"] != "ops-alice" || logs[1]["changed"] != false {
		t.Fatalf("logs = %+v", logs)
	}
	if strings.Contains(e.logs.String(), "core banking") {
		t.Fatal("the drain reason text was logged")
	}

	snap := health.NewSnapshot(e.store, configOf(t, twoRoutes), noBreakers{}, health.DefaultThresholds)
	if err := snap.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	if a := snap.Route("bmw-a", "BIFAST"); a.State != health.Down || !a.Drained || a.DrainedBy != "ops-alice" {
		t.Fatalf("snapshot = %+v", a)
	}
	if h := snap.RouteHealth("bmw-a", "BIFAST", 0); !h.Drained || h.State != "down" {
		t.Fatalf("routing view = %+v", h)
	}
	if len(e.journal("bmw-a/BIFAST")) != 1 {
		t.Fatal("the refresh journaled a drained route again")
	}

	req.Drain, req.Reason = false, "upgrade finished, checked with bank A"
	if changed, err := health.Drain(e.ctx, e.store, req, now); err != nil || !changed {
		t.Fatalf("undrain: %v %v", changed, err)
	}
	j = e.journal("bmw-a/BIFAST")
	if len(j) != 2 || j[1]["to_state"] != "healthy" || j[1]["reason"] != "undrained" || j[1]["drained"] != false {
		t.Fatalf("journal after undrain = %+v", j)
	}
	if err := snap.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	if a := snap.Route("bmw-a", "BIFAST"); a.State != health.Healthy || a.Drained {
		t.Fatalf("after undrain = %+v", a)
	}
	// Routing sees it as back from down, since then: the recovery ramp
	// (O5.6). A route that never left healthy isn't.
	if h := snap.RouteHealth("bmw-a", "BIFAST", 0); !h.Recovered || h.Since.Sub(now).Abs() > time.Second {
		t.Fatalf("routing view after undrain = %+v, want recovered since %s", h, now)
	}
	if h := snap.RouteHealth("bmw-c", "BIFAST", 0); h.Recovered || h.State != "healthy" {
		t.Fatalf("bmw-c = %+v, want healthy and never recovered", h)
	}
}

// Who and why are required; a route routing.yaml doesn't have is refused.
// Each refusal is a denied transfer.route_health, and nothing is written.
func TestDrainRefusals(t *testing.T) {
	e := newJobEnv(t)
	for name, c := range map[string]struct {
		req    health.DrainRequest
		reason string
	}{
		"no by":         {health.DrainRequest{BankMiddleware: "bmw-a", Rail: "BIFAST", Drain: true, Reason: "a long enough reason"}, "invalid_input"},
		"short reason":  {health.DrainRequest{BankMiddleware: "bmw-a", Rail: "BIFAST", Drain: true, By: "ops", Reason: "  maint   "}, "reason_required"},
		"unknown route": {health.DrainRequest{BankMiddleware: "bmw-z", Rail: "BIFAST", Drain: true, By: "ops", Reason: "a long enough reason"}, "invalid_input"},
	} {
		e.logs.Reset()
		c.req.Known = known
		if _, err := health.Drain(e.ctx, e.store, c.req, time.Now()); !errors.Is(err, health.ErrInvalidDrain) {
			t.Errorf("%s: %v, want ErrInvalidDrain", name, err)
		}
		logs := e.events("transfer.route_health")
		if len(logs) != 1 || logs[0]["outcome"] != "denied" || logs[0]["reason"] != c.reason || logs[0]["level"] != "warn" {
			t.Errorf("%s: logs = %+v", name, logs)
		}
	}
	if rows, err := e.store.ListRouteHealth(e.ctx); err != nil || len(rows) != 0 {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
}

// A state change is written once across instances: two snapshots that see
// the same degraded route both try, one journals and logs it, and both
// show it degraded. A breaker opening takes it down, at error level.
func TestStateChangeWrittenOnce(t *testing.T) {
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
	cfg := configOf(t, twoRoutes)
	one := health.NewSnapshot(e.store, cfg, noBreakers{}, health.DefaultThresholds)
	two := health.NewSnapshot(e.store, cfg, noBreakers{}, health.DefaultThresholds)
	for _, s := range []*health.Snapshot{one, two, one} {
		if err := s.Refresh(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if j := e.journal("bmw-a/BIFAST"); len(j) != 1 || j[0]["to_state"] != "degraded" || j[0]["reason"] != "low_success" {
		t.Fatalf("journal = %+v", j)
	}
	if logs := e.events("transfer.route_health"); len(logs) != 1 || logs[0]["outcome"] != "failure" || logs[0]["level"] != "warn" ||
		logs[0]["success_rate"] != 0.9 {
		t.Fatalf("logs = %+v", logs)
	}
	if one.Route("bmw-a", "BIFAST").State != health.Degraded || two.Route("bmw-a", "BIFAST").State != health.Degraded {
		t.Fatal("instances disagree")
	}
	open := health.NewSnapshot(e.store, cfg, openBreaker{"bmw-a/BIFAST"}, health.DefaultThresholds)
	if err := open.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	logs := e.events("transfer.route_health")
	if last := logs[len(logs)-1]; last["to_state"] != "down" || last["reason"] != "breaker_open" || last["level"] != "error" {
		t.Fatalf("breaker open: %+v", last)
	}
	rows, err := e.store.ListRouteHealth(e.ctx)
	if err != nil || len(rows) != 1 || rows[0].State != "down" || rows[0].Version != 2 {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
	// A stale writer loses: the row moved past the version it read.
	if err := e.store.InTx(e.ctx, func(tx *repository.Tx) error {
		ev, _ := contract.NewEvent(contract.EventRouteHealthChanged, contract.StreamRoute, "bmw-a/BIFAST", 2, now, "", map[string]any{})
		return tx.SaveRouteHealth(e.ctx, 1, repository.RouteHealthRow{BankMiddleware: "bmw-a", Rail: "BIFAST", State: "healthy", Since: now}, ev)
	}); !errors.Is(err, repository.ErrVersionConflict) {
		t.Fatalf("stale write: %v, want ErrVersionConflict", err)
	}
}

type openBreaker struct{ route string }

func (o openBreaker) Open(b, r string) bool { return b+"/"+r == o.route }

// O6.1 (T§11.3): Refresh notes each class's coverage. With bmw-a/BIFAST
// drained, a class carried on BI-FAST has one route up (bmw-c): one
// transfer.class_routes single_route line per such class, none on the
// next refresh, and a success line once bmw-a is back. GET /routes/health
// shows the same on Classes.
func TestClassRoutesNotedOnRefresh(t *testing.T) {
	e := newJobEnv(t)
	now := time.Now()
	snap := health.NewSnapshot(e.store, configOf(t, twoRoutes), noBreakers{}, health.DefaultThresholds)
	if err := snap.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.events("transfer.class_routes"); len(got) != 0 {
		t.Fatalf("both routes up: want no line, got %+v", got)
	}
	req := health.DrainRequest{BankMiddleware: "bmw-a", Rail: "BIFAST", Drain: true, By: "ops-alice",
		Reason: "bank A planned core banking upgrade", Known: known}
	if _, err := health.Drain(e.ctx, e.store, req, now); err != nil {
		t.Fatal(err)
	}
	if err := snap.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	single := e.events("transfer.class_routes")
	if len(single) == 0 {
		t.Fatal("bmw-a drained: want a single_route line, got none")
	}
	for _, l := range single {
		if l["outcome"] != "failure" || l["reason"] != "single_route" || l["level"] != "warn" ||
			l["bank_middleware"] != "bmw-c" || l["rail"] != "BIFAST" || l["routes_up"] != float64(1) || l["routes_open"] != float64(2) {
			t.Fatalf("line = %+v", l)
		}
	}
	for _, c := range snap.Classes() {
		if c.Status() != health.ReasonSingleRoute {
			t.Fatalf("Classes() = %+v, want single_route", c)
		}
	}
	if err := snap.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(e.events("transfer.class_routes")); n != len(single) {
		t.Fatalf("still single: %d lines, want %d", n, len(single))
	}
	req.Drain, req.Reason = false, "upgrade finished, checked with bank A"
	if _, err := health.Drain(e.ctx, e.store, req, now); err != nil {
		t.Fatal(err)
	}
	if err := snap.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	all := e.events("transfer.class_routes")
	if len(all) != 2*len(single) {
		t.Fatalf("after undrain: %d lines, want %d", len(all), 2*len(single))
	}
	for _, l := range all[len(single):] {
		if l["outcome"] != "success" || l["previous"] != "single_route" || l["level"] != "info" {
			t.Fatalf("recovery line = %+v", l)
		}
	}
}
