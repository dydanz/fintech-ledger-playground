//go:build integration

package service_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/breaker"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// withLimits gives bmw its bulkhead in a routes file (O5.3).
func withLimits(routes, bmw, limits string) string {
	from := "{name: " + bmw + ", rails: [BIFAST], declared_sla: {"
	if !strings.Contains(routes, from) {
		panic("no " + bmw + " in the routes")
	}
	i := strings.Index(routes, from)
	j := strings.Index(routes[i:], "}}") + i + 1
	return routes[:j] + ", limits: " + limits + routes[j:]
}

// candidatesOf is the transfer's stored routes' bank middlewares, in order.
func (e *denv) candidatesOf(id string) []string {
	e.t.Helper()
	tr, _, err := e.store.GetTransfer(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var r routing.Result
	if err := json.Unmarshal(tr.Routing, &r); err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, c := range r.Candidates {
		out = append(out, c.BankMiddleware)
	}
	return out
}

func (e *denv) stateOf(id string) transfer.State {
	e.t.Helper()
	tr, _, err := e.store.GetTransfer(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return tr.State
}

// O5.3, T§9.5: bank C holds its calls (1.5 s). Its pool (concurrency 2) has
// two of its three transfers in flight and the third waiting, and a
// dispatcher run doesn't wait for them (RunWait 100 ms): transfers to A
// sent meanwhile finish at A's own latency, while C's are still out. C's
// then finish too, each sent once.
func TestBulkheadIsolatesSlowBank(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: withLimits(hintRoutes, "bmw-c", "{concurrency: 2}"), mode: service.RoutingActive,
		health: &liveHealth{}, runWait: 100 * time.Millisecond})
	e.banks["bmw-c"].delay = 1500 * time.Millisecond
	var slow []string
	for range 3 {
		slow = append(slow, e.receiveHint("bmw-c", "750965.00"))
	}
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := e.dispatch.RunDispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("the run waited %s for bank C", d)
	}
	var fast []string
	for range 3 {
		fast = append(fast, e.receiveAt("022", "750965.00"))
	}
	sent := time.Now()
	for _, id := range fast {
		e.drive(id, transfer.Succeeded)
	}
	if d := time.Since(sent); d > 700*time.Millisecond {
		t.Fatalf("transfers to A took %s with bank C hung, want A's own latency", d)
	}
	for _, id := range fast {
		if as := e.attempts(id); len(as) != 1 || as[0].BankMiddleware != "bmw-a" {
			t.Fatalf("%s: %+v, want one attempt through bmw-a", id, as)
		}
	}
	if n := e.banks["bmw-c"].calls(); n != 2 {
		t.Fatalf("bank C got %d calls while hung, want 2 (its pool)", n)
	}
	var waiting int
	for _, id := range slow {
		switch s := e.stateOf(id); s {
		case transfer.Dispatching:
		case transfer.Routed:
			waiting++
		default:
			t.Fatalf("C's transfer %s: %s while C is hung", id, s)
		}
	}
	if waiting != 1 {
		t.Fatalf("%d of C's transfers waiting for its pool, want 1", waiting)
	}
	for _, id := range slow {
		e.drive(id, transfer.Succeeded)
		if as := e.attempts(id); len(as) != 1 || as[0].BankMiddleware != "bmw-c" {
			t.Fatalf("%s: %+v, want one attempt through bmw-c", id, as)
		}
	}
	if n := e.banks["bmw-c"].calls(); n != 3 {
		t.Fatalf("bank C got %d calls, want each transfer once", n)
	}
	var full, room int
	for _, l := range e.events("transfer.bulkhead") {
		if l["bank_middleware"] != "bmw-c" {
			t.Fatalf("transfer.bulkhead for %v: only C's pool filled", l["bank_middleware"])
		}
		switch {
		case l["outcome"] == "failure" && l["reason"] == "pool_full" && l["level"] == "warn" && l["limit"] == 2.0:
			full++
		case l["outcome"] == "success" && l["reason"] == "pool_available" && l["limited_reason"] == "pool_full":
			room++
		default:
			t.Fatalf("transfer.bulkhead %v", l)
		}
	}
	if full == 0 || full != room {
		t.Fatalf("transfer.bulkhead: %d starts, %d ends, want each time without room logged once each way: %v", full, room, e.events("transfer.bulkhead"))
	}
}

// O5.3, T§9.5: bmw-a's limits.timeout (200 ms) is shorter than the HTTP
// client's (2 s). A call that runs past it is UNKNOWN (transfer.dispatch
// timeout), inquired, and never sent again or elsewhere; the inquiry's
// answer finishes it.
func TestRouteTimeoutMeansUnknown(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: withLimits(rerouteRoutes, "bmw-a", "{timeout: 200ms}"), mode: service.RoutingActive,
		health: &liveHealth{}})
	e.banks["bmw-a"].delay = time.Second
	e.banks["bmw-a"].inquiry = unknownRes
	id := e.receiveAt("022", "750965.00")
	e.drive(id, transfer.Unknown)
	var timedOut bool
	for _, l := range e.events("transfer.dispatch") {
		if l["transfer_id"] == id {
			d, _ := l["duration_ms"].(float64)
			timedOut = l["reason"] == "timeout" && d < 900
		}
	}
	if !timedOut {
		t.Fatalf("transfer.dispatch %v, want reason timeout within limits.timeout", e.events("transfer.dispatch"))
	}
	e.banks["bmw-a"].inquiry = succeeded
	e.drive(id, transfer.Succeeded)
	if n := e.banks["bmw-a"].calls(); n != 1 {
		t.Fatalf("bmw-a got %d transfer calls, want 1 (never re-sent)", n)
	}
	if e.banks["bmw-c"].calls()+e.banks["bmw-d"].calls() != 0 {
		t.Fatal("an UNKNOWN attempt was sent elsewhere")
	}
	e.oneResult(id, contract.StatusSucceeded, "", "bmw-a")
}

// O5.3, T§9.5: bmw-c's pool (concurrency 1) is taken by a hung call. A
// second transfer hinted to C has 1.2 s left: C (500 ms to final) would
// still fit now, but not after waiting for its pool, so it takes the next
// route with room, bmw-a (100 ms), at once instead of waiting. C is never
// called for it.
func TestFullPoolTakesNextRouteWhenLate(t *testing.T) {
	health := &liveHealth{}
	health.set("bmw-c/BIFAST", routing.RouteHealth{State: "healthy", Calls: 50, Finals: 50, FinalP95: 500 * time.Millisecond})
	health.set("bmw-a/BIFAST", routing.RouteHealth{State: "healthy", Calls: 50, Finals: 50, FinalP95: 100 * time.Millisecond})
	e := newDispatchEnv(t, dopts{routes: withLimits(hintRoutes, "bmw-c", "{concurrency: 1}"), mode: service.RoutingActive,
		health: health, runWait: 100 * time.Millisecond})
	e.banks["bmw-c"].delay = 1500 * time.Millisecond
	hung := e.receiveHint("bmw-c", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.dispatch.RunDispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	late := e.receiveHint("bmw-c", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if first := e.candidatesOf(late); len(first) < 2 || first[0] != "bmw-c" {
		t.Fatalf("routes %v, want bmw-c first (hinted) and another after it", first)
	}
	e.setDeadline(late, 1200*time.Millisecond)
	if err := e.dispatch.RunDispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.decided(late)
	if as := e.attempts(late); len(as) != 1 || as[0].BankMiddleware != "bmw-a" {
		t.Fatalf("late transfer: %+v, want one attempt through bmw-a at once", as)
	}
	if e.stateOf(hung) != transfer.Dispatching {
		t.Fatalf("the hung transfer is %s: the pool wasn't full", e.stateOf(hung))
	}
	e.drive(late, transfer.Succeeded)
	e.drive(hung, transfer.Succeeded)
	if n := e.banks["bmw-c"].calls(); n != 1 {
		t.Fatalf("bank C got %d calls, want only the hung transfer's", n)
	}
}

// O5.3, T§9.5: status inquiries share their bank middleware's pool. While
// bmw-c's one place is held by a hung transfer call, an attempt of C's due
// for inquiry isn't inquired (it stays due); once the call ends it is, and
// the inquiry gives its place back, so the next transfer to C goes out.
func TestInquiriesShareThePool(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: withLimits(hintRoutes, "bmw-c", "{concurrency: 1}"), mode: service.RoutingActive,
		health: &liveHealth{}, runWait: 100 * time.Millisecond})
	c := e.banks["bmw-c"]
	c.answers = []contract.BankResult{accepted, succeeded}
	c.inquiry = processing
	pending := e.receiveHint("bmw-c", "750965.00")
	e.drive(pending, transfer.Accepted)
	c.mu.Lock()
	c.delay = 1500 * time.Millisecond
	c.mu.Unlock()
	hung := e.receiveHint("bmw-c", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.dispatch.RunDispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.stateOf(hung) != transfer.Dispatching {
		t.Fatalf("the hung transfer is %s", e.stateOf(hung))
	}
	c.mu.Lock()
	before := c.inquiries
	c.mu.Unlock()
	for range 5 {
		time.Sleep(60 * time.Millisecond)
		if err := e.dispatch.RunInquiries(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	c.mu.Lock()
	during := c.inquiries - before
	c.delay = 0
	c.inquiry = succeeded
	c.mu.Unlock()
	if during != 0 {
		t.Fatalf("bmw-c inquired %d times while its one place was taken", during)
	}
	if e.stateOf(pending) != transfer.Accepted {
		t.Fatalf("the transfer waiting for its inquiry is %s", e.stateOf(pending))
	}
	e.drive(hung, transfer.Succeeded)
	e.drive(pending, transfer.Succeeded)
	next := e.receiveHint("bmw-c", "750965.00")
	e.drive(next, transfer.Succeeded)
	if as := e.attempts(next); len(as) != 1 || as[0].BankMiddleware != "bmw-c" {
		t.Fatalf("next transfer: %+v, want through bmw-c: its place came back", as)
	}
}

// O5.3: a place taken for a route whose breaker then refuses the call is
// given back. bmw-a (concurrency 1) has its breaker open: the transfer goes
// to C. Once A's breaker is closed, the next transfer goes to A at once.
func TestBreakerRefusalGivesPlaceBack(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: withLimits(rerouteRoutes, "bmw-a", "{concurrency: 1}"), mode: service.RoutingActive,
		health: &liveHealth{}, breaker: staysOpen()})
	e.openA()
	first := e.receiveAt("022", "750965.00")
	e.drive(first, transfer.Succeeded)
	if as := e.attempts(first); len(as) != 1 || as[0].BankMiddleware == "bmw-a" {
		t.Fatalf("with A's breaker open: %+v, want another bank", as)
	}
	if _, err := e.breakers.Force(e.ctx, "bmw-a", "BIFAST", breaker.Closed, "ops-test"); err != nil {
		t.Fatal(err)
	}
	next := e.receiveAt("022", "750965.00")
	e.drive(next, transfer.Succeeded)
	if as := e.attempts(next); len(as) != 1 || as[0].BankMiddleware != "bmw-a" {
		t.Fatalf("with A's breaker closed: %+v, want bmw-a (its place given back)", as)
	}
}

// O6.2 (T§9.5): a batch's worth of transfers waiting for one slow bank's
// full pool doesn't hold back the other banks'. Bank C (concurrency 1)
// holds its calls; four transfers hinted to C fill more than a run's batch
// (2) while they wait. Transfers to bank A received after them still go out
// on the next runs: a waiting transfer comes up again only after
// poolRecheck, behind the others. Before, every run listed the same oldest
// waiting transfers and nothing else went out until C drained.
func TestFullPoolDoesNotStarveOtherBanks(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: withLimits(hintRoutes, "bmw-c", "{concurrency: 1}"), mode: service.RoutingActive,
		health: &liveHealth{}, runWait: 100 * time.Millisecond, batch: 2, inquiryFor: time.Minute})
	e.banks["bmw-c"].delay = 1500 * time.Millisecond
	var slow []string
	for range 4 {
		slow = append(slow, e.receiveHint("bmw-c", "750965.00"))
	}
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.dispatch.RunDispatch(e.ctx); err != nil { // C's one place taken, one waits
		t.Fatal(err)
	}
	// The transfer that found the pool full is pushed back a little
	// (poolRecheck), so the next runs don't spin on it; the batch (2) left
	// the other two untouched. RunDispatch returns after runWait whether or
	// not each transfer's transaction has committed (O5.3), so wait until
	// both of the batch's have: on a loaded runner with -race one took longer
	// than runWait and the check read it before its commit.
	var waiting, started int
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		waiting, started = 0, 0
		for _, id := range slow {
			tr, _, err := e.store.GetTransfer(e.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(e.attempts(id)) > 0 {
				started++
				continue
			}
			if tr.NextDispatchAt == nil {
				continue
			}
			waiting++
			if !tr.NextDispatchAt.After(time.Now()) {
				t.Fatalf("transfer %s waiting for C's pool has next_dispatch_at %v, want later than now", id, tr.NextDispatchAt)
			}
		}
		if waiting+started >= 2 || time.Now().After(end) {
			break
		}
	}
	if waiting != 1 || started != 1 {
		t.Fatalf("after the first run: %d transfers to C pushed back and %d started, want 1 and 1 (batch 2, pool 1)", waiting, started)
	}
	var fast []string
	for range 2 {
		fast = append(fast, e.receiveAt("022", "750965.00"))
	}
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if err := e.dispatch.RunDispatch(e.ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, id := range fast {
		if as := e.attempts(id); len(as) != 1 || as[0].BankMiddleware != "bmw-a" {
			t.Fatalf("transfer to A %s: %+v after 6 runs with C's transfers waiting, want one attempt through bmw-a", id, as)
		}
	}
	if n := e.banks["bmw-c"].calls(); n != 1 {
		t.Fatalf("bank C got %d calls while hung, want 1 (its pool)", n)
	}
	for _, id := range append(fast, slow...) {
		e.drive(id, transfer.Succeeded)
	}
}

// O6.2 (T§9.5): a full pool is waited for only while the transfer can
// still be final within its class's target (sla_target_ms), not just by
// its deadline. C's pool is held; a transfer hinted to C with its deadline
// far off (15 min) but its 60 s target nearly spent takes bank A at once.
func TestFullPoolWaitBoundedByTarget(t *testing.T) {
	health := &liveHealth{}
	health.set("bmw-c/BIFAST", routing.RouteHealth{State: "healthy", Calls: 50, Finals: 50, FinalP95: 500 * time.Millisecond})
	health.set("bmw-a/BIFAST", routing.RouteHealth{State: "healthy", Calls: 50, Finals: 50, FinalP95: 100 * time.Millisecond})
	e := newDispatchEnv(t, dopts{routes: withLimits(hintRoutes, "bmw-c", "{concurrency: 1}"), mode: service.RoutingActive,
		health: health, runWait: 100 * time.Millisecond})
	e.banks["bmw-c"].delay = 1500 * time.Millisecond
	hung := e.receiveHint("bmw-c", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.dispatch.RunDispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	waits, late := e.receiveHint("bmw-c", "750965.00"), e.receiveHint("bmw-c", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	// Received 59 s ago: 1 s of its 60 s target left, its deadline 14 min
	// away. (This env's intake records no target: set both, as a received
	// instant transfer has them.)
	if _, err := e.store.DB().Exec(e.ctx, `UPDATE transfers SET sla_target_ms = 60000, sla_deadline = now() + interval '14 min',
		created_at = CASE WHEN transfer_id = $1 THEN now() - interval '59 s' ELSE created_at END WHERE transfer_id IN ($1, $2)`, late, waits); err != nil {
		t.Fatal(err)
	}
	if err := e.dispatch.RunDispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.decided(late, waits)
	if as := e.attempts(late); len(as) != 1 || as[0].BankMiddleware != "bmw-a" {
		t.Fatalf("transfer at its target: %+v, want one attempt through bmw-a at once", as)
	}
	if as := e.attempts(waits); len(as) != 0 {
		t.Fatalf("transfer with its target ahead: %+v, want it waiting for C's pool", as)
	}
	for _, id := range []string{hung, late, waits} {
		e.drive(id, transfer.Succeeded)
	}
	if as := e.attempts(waits); len(as) != 1 || as[0].BankMiddleware != "bmw-c" {
		t.Fatalf("waiting transfer: %+v, want one attempt through bmw-c", as)
	}
}

// O6.2: a full pool is waited for only within MOM_POOL_PATIENCE of the
// transfer being received. C's pool is held; of two transfers hinted to C
// with their target and deadline far off, the one received 3 s ago
// (patience 2 s) takes bank A at once, the one just received waits for C.
func TestFullPoolSpillsAfterPatience(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: withLimits(hintRoutes, "bmw-c", "{concurrency: 1}"), mode: service.RoutingActive,
		health: &liveHealth{}, runWait: 100 * time.Millisecond, poolPatience: 2 * time.Second})
	e.banks["bmw-c"].delay = 1500 * time.Millisecond
	hung := e.receiveHint("bmw-c", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.dispatch.RunDispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	fresh, old := e.receiveHint("bmw-c", "750965.00"), e.receiveHint("bmw-c", "750965.00")
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.DB().Exec(e.ctx, `UPDATE transfers SET created_at = now() - interval '3 s' WHERE transfer_id = $1`, old); err != nil {
		t.Fatal(err)
	}
	if err := e.dispatch.RunDispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.decided(old, fresh)
	if as := e.attempts(old); len(as) != 1 || as[0].BankMiddleware != "bmw-a" {
		t.Fatalf("transfer past its patience: %+v, want one attempt through bmw-a at once", as)
	}
	if as := e.attempts(fresh); len(as) != 0 {
		t.Fatalf("transfer within its patience: %+v, want it waiting for C's pool", as)
	}
	for _, id := range []string{hung, old, fresh} {
		e.drive(id, transfer.Succeeded)
	}
}

// decided waits (up to 10 s) until the dispatcher's run has decided each
// transfer: it has an attempt, or it was pushed back to wait for a full pool
// (next_dispatch_at). RunDispatch returns after runWait whether or not each
// transfer's transaction has committed (O5.3), so a check right after it
// can read a transfer before its commit (kind nightly on 2026-12-21,
// TestFullPoolWaitBoundedByTarget: "transfer at its target: []"). With
// runWait 1 ns the three tests that use it failed 5 times in 5 without it.
func (e *denv) decided(ids ...string) {
	e.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		n := 0
		for _, id := range ids {
			tr, as, err := e.store.GetTransfer(e.ctx, id)
			if err != nil {
				e.t.Fatal(err)
			}
			if len(as) > 0 || tr.NextDispatchAt != nil {
				n++
			}
		}
		if n == len(ids) {
			return
		}
	}
}
