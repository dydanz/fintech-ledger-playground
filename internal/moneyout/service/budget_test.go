//go:build integration

package service_test

import (
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// budgetRoutes is rerouteRoutes with sla_feasible last among its filters
// (O5.2), and bmw-d declaring a 1 s time to final: with 5 s left, bmw-a
// and bmw-c (10 s) can't finish, bmw-d can.
var budgetRoutes = strings.Replace(strings.Replace(rerouteRoutes, "amount_rail_limits, route_drained]",
	"amount_rail_limits, route_drained, sla_feasible]", 1),
	"availability: 99.0, p95_final: 10s", "availability: 99.0, p95_final: 1s", 1)

// slowRoutes is rerouteRoutes with sla_feasible: every route takes 10 s.
var slowRoutes = strings.Replace(rerouteRoutes, "amount_rail_limits, route_drained]",
	"amount_rail_limits, route_drained, sla_feasible]", 1)

// setDeadline moves the transfer's sla_deadline (set at intake from the
// class) to d from now; negative: passed.
func (e *denv) setDeadline(id string, d time.Duration) {
	e.t.Helper()
	if _, err := e.store.DB().Exec(e.ctx, `UPDATE transfers SET sla_deadline = now() + $2::interval WHERE transfer_id = $1`,
		id, d.String()); err != nil {
		e.t.Fatal(err)
	}
}

// slaLines is the transfer's transfer.sla lines, as reason[/step].
func (e *denv) slaLines(id string) []string {
	var out []string
	for _, l := range e.events("transfer.sla") {
		if l["transfer_id"] != id {
			continue
		}
		s, _ := l["reason"].(string)
		if step, ok := l["step"].(string); ok {
			s += "/" + step
		}
		if l["level"] != "warn" || l["outcome"] != "failure" {
			s += "(" + l["level"].(string) + ")"
		}
		out = append(out, s)
	}
	return out
}

func joined(as []string) string { return strings.Join(as, " ") }

func routesOf(e *denv, id string) []string {
	var out []string
	for _, a := range e.attempts(id) {
		out = append(out, a.BankMiddleware+":"+a.Status)
	}
	return out
}

// Review Focus 2, T§9.2: a transfer whose deadline passes while an attempt
// is open is never failed for it (the bank may be paying). It goes on
// being inquired, transfer.sla deadline_passed_open is logged once, and the
// bank's later answer finishes it, with one result. In every routing mode.
func TestDeadlineKeepsOpenAttempt(t *testing.T) {
	for _, mode := range []service.RoutingMode{service.RoutingActive, service.RoutingV1} {
		t.Run(string(mode), func(t *testing.T) {
			e := newDispatchEnv(t, dopts{routes: slowRoutes, mode: mode, health: &liveHealth{}, inquiryFor: time.Minute})
			e.banks["bmw-a"].answers = []contract.BankResult{accepted}
			e.banks["bmw-a"].inquiry = processing
			id := e.receiveAt("022", "750965.00")
			e.drive(id, transfer.Processing)
			e.setDeadline(id, -time.Second)
			for range 5 {
				for _, run := range []func() error{func() error { return e.dispatch.RunDispatch(e.ctx) }, func() error { return e.dispatch.RunInquiries(e.ctx) }} {
					if err := run(); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(25 * time.Millisecond)
			}
			tr, _, err := e.store.GetTransfer(e.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if tr.State != transfer.Processing || len(e.results(id)) != 0 {
				t.Fatalf("past its deadline with an attempt open: %s, %d results; want PROCESSING, none", tr.State, len(e.results(id)))
			}
			if got := joined(e.slaLines(id)); got != "deadline_passed_open" {
				t.Fatalf("transfer.sla %q, want one deadline_passed_open", got)
			}
			for _, l := range e.events("transfer.sla") {
				if l["transfer_id"] == id && (l["bank_middleware"] != "bmw-a" || l["state"] != "PROCESSING" || l["service_class"] != "instant" || l["age_ms"] == nil) {
					t.Fatalf("transfer.sla line %v: want bank_middleware, state, service_class, age_ms", l)
				}
			}
			e.banks["bmw-a"].inquiry = succeeded
			e.drive(id, transfer.Succeeded)
			e.oneResult(id, contract.StatusSucceeded, "", "bmw-a")
			if got := joined(e.slaLines(id)); got != "deadline_passed_open" {
				t.Fatalf("transfer.sla after the answer %q, want still one", got)
			}
		})
	}
}

// T§9.2: with 5 s left, a same-node retry on bmw-a (10 s) can't finish, so
// it isn't started (transfer.sla no_time, step same_node_retry); the
// failover goes to bmw-d (1 s), the only route that can, and sla_feasible
// drops bmw-c (10 s) from the re-ranking. Routing v1 has no time budget:
// it retries bmw-a, then fails over in its stored order.
func TestNoRetryPastDeadline(t *testing.T) {
	for _, tc := range []struct {
		mode service.RoutingMode
		want string
		sla  string
	}{
		{service.RoutingActive, "bmw-a:FAILED bmw-d:SUCCEEDED", "no_time/same_node_retry"},
		{service.RoutingV1, "bmw-a:FAILED bmw-a:FAILED bmw-a:FAILED bmw-c:SUCCEEDED", ""},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			e := newDispatchEnv(t, dopts{routes: budgetRoutes, mode: tc.mode, health: &liveHealth{}, down: []string{"bmw-a"}})
			id := e.receiveAt("022", "750965.00")
			if err := e.router.Run(e.ctx); err != nil {
				t.Fatal(err)
			}
			e.setDeadline(id, 5*time.Second)
			e.drive(id, transfer.Succeeded, transfer.Failed)
			if got := joined(routesOf(e, id)); got != tc.want {
				t.Fatalf("attempts %s, want %s", got, tc.want)
			}
			if got := joined(e.slaLines(id)); got != tc.sla {
				t.Fatalf("transfer.sla %q, want %q", got, tc.sla)
			}
			if tc.mode != service.RoutingActive {
				return
			}
			tr, _, _ := e.store.GetTransfer(e.ctx, id)
			if !strings.Contains(string(tr.Reroutes), `"rule": "sla_feasible", "reason": "past_deadline", "bank_middleware": "bmw-c"`) {
				t.Fatalf("reroutes %s: want bmw-c dropped by sla_feasible past_deadline", tr.Reroutes)
			}
		})
	}
}

// T§9.2: with 5 s left and every other route taking 10 s, a definite
// failure on bmw-a isn't failed over: the transfer fails with the
// attempt's reason (one result, the core voids the debit), and
// transfer.sla no_time says why (step failover).
func TestNoFailoverPastDeadline(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: slowRoutes, mode: service.RoutingActive, health: &liveHealth{}})
	e.banks["bmw-a"].answers = []contract.BankResult{railDown}
	id := e.receiveAt("022", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.setDeadline(id, 5*time.Second)
	e.drive(id, transfer.Succeeded, transfer.Failed)
	if got := joined(routesOf(e, id)); got != "bmw-a:FAILED" {
		t.Fatalf("attempts %s, want only bmw-a", got)
	}
	e.oneResult(id, contract.StatusFailed, contract.ReasonRailUnavailable, "bmw-a")
	if got := joined(e.slaLines(id)); got != "no_time/failover" {
		t.Fatalf("transfer.sla %q, want no_time/failover", got)
	}
	for _, l := range e.events("transfer.sla") {
		if l["transfer_id"] == id && (l["bank_middleware"] != "bmw-c" || l["result_reason"] != "RAIL_UNAVAILABLE" || l["sla_deadline"] == nil) {
			t.Fatalf("transfer.sla line %v: want the route it didn't take (bmw-c), the result reason, the deadline", l)
		}
	}
	if e.banks["bmw-c"].calls()+e.banks["bmw-d"].calls() != 0 {
		t.Fatal("failed over past the deadline")
	}
}

// T§9.2: a transfer whose deadline passes before any attempt (it waited)
// fails at the dispatcher with RAIL_UNAVAILABLE, no bank called, one result
// (transfer.sla deadline_failed). Routing v1 dispatches it as before.
func TestDeadlineFailsWaitingTransfer(t *testing.T) {
	for _, mode := range []service.RoutingMode{service.RoutingActive, service.RoutingV1} {
		t.Run(string(mode), func(t *testing.T) {
			e := newDispatchEnv(t, dopts{routes: slowRoutes, mode: mode, health: &liveHealth{}})
			id := e.receiveAt("022", "750965.00")
			if err := e.router.Run(e.ctx); err != nil {
				t.Fatal(err)
			}
			e.setDeadline(id, -time.Second)
			tr := e.drive(id, transfer.Succeeded, transfer.Failed)
			if mode != service.RoutingActive {
				if tr.State != transfer.Succeeded || len(e.slaLines(id)) != 0 {
					t.Fatalf("v1: %s, transfer.sla %v; want SUCCEEDED as before, no line", tr.State, e.slaLines(id))
				}
				return
			}
			if tr.State != transfer.Failed || len(e.attempts(id)) != 0 || e.banks["bmw-a"].calls() != 0 {
				t.Fatalf("%s, %d attempts; want FAILED with no attempt", tr.State, len(e.attempts(id)))
			}
			e.oneResult(id, contract.StatusFailed, contract.ReasonRailUnavailable, "")
			if got := joined(e.slaLines(id)); got != "deadline_failed" {
				t.Fatalf("transfer.sla %q, want deadline_failed", got)
			}
		})
	}
}

// A same-node retry whose deadline passes while it waits for its backoff
// fails with the last attempt's reason and route.
func TestDeadlineFailsWithLastReason(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: slowRoutes, mode: service.RoutingActive, health: &liveHealth{}, down: []string{"bmw-a"},
		retryBase: 2 * time.Second})
	id := e.receiveAt("022", "750965.00")
	tr := e.drive(id, transfer.AttemptFailed)
	if tr.NextDispatchAt == nil {
		t.Fatalf("no same-node retry planned: %+v", tr)
	}
	e.setDeadline(id, -time.Second)
	if _, err := e.store.DB().Exec(e.ctx, `UPDATE transfers SET next_dispatch_at = now() WHERE transfer_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	e.drive(id, transfer.Failed, transfer.Succeeded)
	if got := joined(routesOf(e, id)); got != "bmw-a:FAILED" {
		t.Fatalf("attempts %s, want one", got)
	}
	e.oneResult(id, contract.StatusFailed, contract.ReasonRailUnavailable, "bmw-a")
	if got := joined(e.slaLines(id)); got != "deadline_failed" {
		t.Fatalf("transfer.sla %q, want deadline_failed", got)
	}
}

// T§9.2, §9.4: a hard pin (defer) whose only route is drained waits only if
// that route, once back, could finish by the deadline. bmw-c takes 10 s
// (declared) and 3 s are left: the transfer fails at once instead of
// waiting (transfer.route policy_unsatisfiable with no_time), never
// deferred, one result. With 10 minutes left it waits as in O4.3.
func TestDeferralNotStartedPastDeadline(t *testing.T) {
	e := newDeferEnv(t, deferRoutes, policy.Defer, dopts{deferRecheck: time.Minute})
	e.health.set("bmw-c/BIFAST", drained)
	late := e.receiveOrigin("payments", "750965.00")
	e.setDeadline(late, 3*time.Second)
	early := e.receiveOrigin("payments", "750965.00")
	e.setDeadline(early, 10*time.Minute)
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	tr, _, err := e.store.GetTransfer(e.ctx, late)
	if err != nil {
		t.Fatal(err)
	}
	if tr.State != transfer.Failed || len(e.attempts(late)) != 0 {
		t.Fatalf("too late to wait: %s; want FAILED with no attempt", tr.State)
	}
	e.oneResult(late, contract.StatusFailed, contract.ReasonRailUnavailable, "")
	if j := e.journal(late); count(j, contract.EventTransferDeferred) != 0 {
		t.Fatalf("journal %v: deferred anyway", j)
	}
	var noTime bool
	for _, l := range e.events("transfer.route") {
		if l["transfer_id"] == late {
			noTime = l["reason"] == "policy_unsatisfiable" && l["no_time"] == true
		}
	}
	if !noTime {
		t.Fatalf("transfer.route %v: want policy_unsatisfiable with no_time", e.events("transfer.route"))
	}
	if tr, _, _ := e.store.GetTransfer(e.ctx, early); tr.State != transfer.Routed || tr.NextDispatchAt == nil {
		t.Fatalf("time enough: %s, want ROUTED and deferred", tr.State)
	}
}

// T§9.2: a deferred transfer whose pinned route comes back too slow to
// finish by its deadline isn't dispatched there: it fails (transfer.sla
// no_time, step deferral), one result, no attempt.
func TestDeferralEndsTooLate(t *testing.T) {
	e := newDeferEnv(t, deferRoutes, policy.Defer, dopts{})
	e.health.set("bmw-c/BIFAST", drainedFast)
	id := e.receiveOrigin("payments", "750965.00")
	e.setDeadline(id, 5*time.Second)
	e.runJobs()
	if tr, _, _ := e.store.GetTransfer(e.ctx, id); tr.State != transfer.Routed || tr.NextDispatchAt == nil {
		t.Fatalf("while drained: %s, want deferred", tr.State)
	}
	// Back, but now 20 s to final.
	e.health.set("bmw-c/BIFAST", routing.RouteHealth{State: "healthy", Calls: 50, Finals: 50, FinalP95: 20 * time.Second})
	tr := e.drive(id, transfer.Failed, transfer.Succeeded)
	if tr.State != transfer.Failed || len(e.attempts(id)) != 0 || e.banks["bmw-c"].calls() != 0 {
		t.Fatalf("%s, %d attempts: want FAILED without calling bmw-c", tr.State, len(e.attempts(id)))
	}
	e.oneResult(id, contract.StatusFailed, contract.ReasonRailUnavailable, "")
	if got := joined(e.slaLines(id)); got != "no_time/deferral" {
		t.Fatalf("transfer.sla %q, want no_time/deferral", got)
	}
}

// T§9.2: a deferral is given up as soon as the pinned route, even once
// back, could no longer finish by the deadline (here its time to final grew
// to 20 s with 5 s left): the transfer fails at that recheck (transfer.sla
// no_time, step deferral) instead of waiting for its deadline.
func TestDeferralGivenUpWhenTooLate(t *testing.T) {
	e := newDeferEnv(t, deferRoutes, policy.Defer, dopts{})
	e.health.set("bmw-c/BIFAST", drainedFast)
	id := e.receiveOrigin("payments", "750965.00")
	e.setDeadline(id, 5*time.Second)
	e.runJobs()
	if tr, _, _ := e.store.GetTransfer(e.ctx, id); tr.State != transfer.Routed || tr.NextDispatchAt == nil {
		t.Fatalf("while drained: %s, want deferred", tr.State)
	}
	slow := drainedFast
	slow.FinalP95 = 20 * time.Second
	e.health.set("bmw-c/BIFAST", slow)
	tr := e.drive(id, transfer.Failed, transfer.Succeeded)
	if tr.State != transfer.Failed || !time.Now().Before(*tr.SLADeadline) {
		t.Fatalf("%s at %v (deadline %v): want FAILED before the deadline", tr.State, time.Now(), tr.SLADeadline)
	}
	e.oneResult(id, contract.StatusFailed, contract.ReasonRailUnavailable, "")
	if got := joined(e.slaLines(id)); got != "no_time/deferral" {
		t.Fatalf("transfer.sla %q, want no_time/deferral", got)
	}
}
