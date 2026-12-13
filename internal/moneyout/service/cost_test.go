//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// bmw-a is the cheapest; bmw-c, then bmw-d (orchestrator T§6.1, O3.1).
const pricedRoutes = `
version: 2
currency: IDR
rail_order: [BIFAST]
bank_middlewares:
  - {name: bmw-a, rails: [BIFAST], declared_sla: {availability: 99.5, p95_final: 10s}}
  - {name: bmw-c, rails: [BIFAST], declared_sla: {availability: 99.5, p95_final: 10s}}
  - {name: bmw-d, rails: [BIFAST], declared_sla: {availability: 99.5, p95_final: 10s}}
limits:
  BIFAST: {max: 250000000}
service_classes:
  instant: {match: {max: 250000000}, rails: [BIFAST], target_p95: 60s, deadline: 15m, max_risk: 0.05,
            weights: {risk: 0.5, cost: 0.5}}
  high_value: {match: {min: 250000001}, rails: [BIFAST], target_p95: 30m, deadline: 30m, weights: {risk: 0.5, cost: 0.5}}
pricing:
  bmw-a: {BIFAST: {flat: 1000}}
  bmw-c: {BIFAST: {flat: 2500}}
  bmw-d: {BIFAST: {flat: 4000}}
filters: [bmw_enabled, rail_capability, amount_rail_limits, route_drained]
scorers: [risk, cost]
`

// Review Focus 6 and planning change 6: each attempt counts in the route's
// daily usage in the transaction that claims it, and gives it back when it
// fails without reaching the bank. Two dispatchers race over 40 transfers
// on the same routes; bmw-a, the cheapest, refuses every connection (never
// reached, retried on the node, then failover), so every one of its claims
// is given back, and bmw-c carries each transfer once. The counters equal
// the attempts that reached the bank, exactly; each attempt records its
// expected cost; each success logs its cost and the cheapest route's, for
// SLI-5.
func TestQuotaCountsInClaimTx(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: pricedRoutes, mode: service.RoutingActive, down: []string{"bmw-a"}})
	second := service.NewDispatch(e.store, e.src, e.client, e.dcfg).WithMode(e.mode)
	const n = 40
	var ids []string
	var total int64
	for i := range n {
		amount := int64(100_000 + 1_000*i)
		ids = append(ids, e.receiveAt("022", fmt.Sprintf("%d.00", amount)))
		total += amount
	}
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for _, d := range []*service.Dispatch{e.dispatch, second} {
			for _, run := range []func(context.Context) error{d.RunDispatch, d.RunInquiries} {
				wg.Go(func() { errs <- run(e.ctx) })
			}
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		done := 0
		for _, id := range ids {
			tr, _, err := e.store.GetTransfer(e.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if tr.State == transfer.Succeeded {
				done++
			}
		}
		if done == n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d succeeded; logs %s", done, n, e.logs)
		}
		time.Sleep(15 * time.Millisecond)
	}
	var onA, onC int
	var cAmount int64
	for _, id := range ids {
		tr, as, err := e.store.GetTransfer(e.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range as {
			switch a.BankMiddleware {
			case "bmw-a":
				onA++
				if a.Status != "FAILED" || a.ReachedBank || a.UsageDate != nil || a.ExpectedCost == nil || *a.ExpectedCost != 1000 {
					t.Fatalf("bmw-a attempt: %s reached %v usage_date %v expected_cost %v", a.Status, a.ReachedBank, a.UsageDate, a.ExpectedCost)
				}
			case "bmw-c":
				onC++
				cAmount += tr.Amount
				if a.Status != "SUCCEEDED" || a.UsageDate == nil || a.ExpectedCost == nil || *a.ExpectedCost != 2500 {
					t.Fatalf("bmw-c attempt: %s usage_date %v expected_cost %v", a.Status, a.UsageDate, a.ExpectedCost)
				}
			default:
				t.Fatalf("attempt on %s: bmw-c is the cheapest route left", a.BankMiddleware)
			}
		}
	}
	if onA < n || onC != n || cAmount != total {
		t.Fatalf("attempts: %d on bmw-a, %d on bmw-c (amount %d of %d)", onA, onC, cAmount, total)
	}
	usage, err := e.store.SumRouteUsage(e.ctx, time.Now().In(service.WIB), time.Now().In(service.WIB))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]int64{}
	for _, u := range usage {
		got[u.BankMiddleware] = [2]int64{u.Count, u.Amount}
	}
	if got["bmw-a"] != [2]int64{0, 0} || got["bmw-c"] != [2]int64{n, total} || got["bmw-d"] != [2]int64{0, 0} {
		t.Fatalf("route_usage_daily = %v, want bmw-a 0 (all %d claims given back), bmw-c %d / %d", got, onA, n, total)
	}
	successes := 0
	for _, line := range strings.Split(e.logs.String(), "\n") {
		if !strings.Contains(line, `"event":"transfer.state_change"`) || !strings.Contains(line, `"to_state":"SUCCEEDED"`) {
			continue
		}
		var ev struct {
			Cost     *int64 `json:"cost"`
			Cheapest *int64 `json:"cheapest_cost"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Cost == nil || *ev.Cost != 2500 || ev.Cheapest == nil || *ev.Cheapest != 1000 {
			t.Fatalf("success without its costs: %s", line)
		}
		successes++
	}
	if successes != n {
		t.Fatalf("%d successes logged with costs, want %d", successes, n)
	}
	// GET /sla's SLI-5: 40 transfers at 2,500 against the cheapest, 1,000.
	sla, err := e.store.SLA(e.ctx, "", time.Now().Add(-time.Hour), time.Now().Add(time.Minute))
	if err != nil || len(sla) != 1 {
		t.Fatalf("sla = %+v, %v", sla, err)
	}
	if c := sla[0]; c.Costed != n || c.Cost != n*2500 || c.CheapestCost != n*1000 || c.CostEfficiency == nil || *c.CostEfficiency != 2.5 ||
		c.AvgCost == nil || *c.AvgCost != 2500 {
		t.Fatalf("SLI-5: %+v", c)
	}
	for _, r := range sla[0].Routes {
		if want := map[string]int64{"bmw-a": 0, "bmw-c": n * 2500}[r.BankMiddleware]; r.Cost != want {
			t.Fatalf("route %s cost %d, want %d", r.BankMiddleware, r.Cost, want)
		}
	}
	// The health snapshot reads the usage: GET /routes/health and the
	// volume tiers' month count.
	snap := health.NewSnapshot(e.store, func() *routing.Config { return e.src.Chain().Config() }, nil, health.DefaultThresholds)
	if err := snap.Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	for _, r := range snap.All() {
		want := health.Usage{}
		if r.BankMiddleware == "bmw-c" {
			want = health.Usage{Today: health.UsageCount{Count: n, Amount: total}, Month: health.UsageCount{Count: n, Amount: total}}
		}
		if r.Usage != want || r.Pricing == nil {
			t.Fatalf("%s usage %+v pricing %v, want %+v", r.BankMiddleware, r.Usage, r.Pricing, want)
		}
	}
	if got := snap.MonthCount("bmw-c", "BIFAST", time.Now()); got != n {
		t.Fatalf("month count %d, want %d", got, n)
	}
	// And today's, for route_quota (O5.6); none on another date.
	if c, a := snap.DayUsage("bmw-c", "BIFAST", time.Now()); c != n || a != total {
		t.Fatalf("day usage %d (%d), want %d (%d)", c, a, n, total)
	}
	if c, a := snap.DayUsage("bmw-c", "BIFAST", time.Now().Add(48*time.Hour)); c != 0 || a != 0 {
		t.Fatalf("day usage on another date %d (%d), want 0", c, a)
	}
}

// The give-back happens once: an attempt already given back has nothing
// left to give, and a counted one gives back on the first call only.
func TestReleaseUsageOnce(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: pricedRoutes, mode: service.RoutingActive, down: []string{"bmw-a"}})
	id := e.receiveAt("022", "100000.00")
	e.drive(id, transfer.Succeeded)
	as := e.attempts(id)
	last := as[len(as)-1]
	var got []bool
	err := e.store.InTx(e.ctx, func(tx *repository.Tx) error {
		for _, no := range []int{as[0].AttemptNo, last.AttemptNo, last.AttemptNo} {
			ok, err := tx.ReleaseUsage(e.ctx, id, no, 100_000)
			if err != nil {
				return err
			}
			got = append(got, ok)
		}
		return nil
	})
	if err != nil || fmt.Sprint(got) != "[false true false]" || as[0].BankMiddleware != "bmw-a" || last.BankMiddleware != "bmw-c" {
		t.Fatalf("releases (bmw-a's given back already, bmw-c's twice) = %v, %v", got, err)
	}
}
