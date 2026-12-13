//go:build integration

package service_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/breaker"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/service"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// quotaRoutes are rerouteRoutes with bmw-a's BI-FAST capped by quota.
func quotaRoutes(quota string) string {
	return strings.Replace(rerouteRoutes, "{name: bmw-a, rails: [BIFAST], declared_sla: {availability: 99.9, p95_final: 10s}}",
		"{name: bmw-a, rails: [BIFAST], declared_sla: {availability: 99.9, p95_final: 10s}, quota: {BIFAST: "+quota+"}}", 1)
}

// usageToday is the route's count and amount in route_usage_daily today.
func (e *denv) usageToday(bmw string) (count, amount int64) {
	e.t.Helper()
	err := e.store.DB().QueryRow(e.ctx, `SELECT coalesce(sum(count), 0), coalesce(sum(amount), 0) FROM route_usage_daily
		WHERE bank_middleware = $1 AND rail = 'BIFAST' AND business_date = (now() AT TIME ZONE 'Asia/Jakarta')::date`, bmw).Scan(&count, &amount)
	if err != nil {
		e.t.Fatal(err)
	}
	return count, amount
}

// skippedQuota is the routes the transfer's first attempt skipped for a
// used-up quota, from its AttemptDispatching journal detail.
func (e *denv) skippedQuota(id string) string {
	e.t.Helper()
	for _, r := range e.outboxRows(id) {
		if r.topic != contract.TopicJournal || r.env.EventType != contract.EventAttemptDispatching {
			continue
		}
		var p contract.JournalPayload
		if err := r.env.DecodePayload(&p); err != nil {
			e.t.Fatal(err)
		}
		if strings.Contains(string(p.Detail), "skipped_quota") {
			return string(p.Detail)
		}
	}
	return ""
}

// Review Focus 6 (T§9.7, O5.6): two dispatchers race over 20 transfers
// whose first route is bmw-a, capped at 5 transfers a day. The router's
// filter can't see it (no route_quota in this file: as routing v1, or a
// stale snapshot), so the claim decides: exactly 5 go to bmw-a, every
// other one goes to the next route, bmw-c (skipped_quota in the journal);
// the counter is exactly the cap; transfer.quota is logged at most
// once per dispatcher (step claim), not once per transfer.
func TestQuotaClaimRace(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: quotaRoutes("{daily_count: 5}"), mode: service.RoutingActive, health: &liveHealth{}})
	second := service.NewDispatch(e.store, e.src, e.client, e.dcfg).WithMode(e.mode)
	const n = 20
	var ids []string
	for range n {
		ids = append(ids, e.receiveAt("022", "100000.00"))
	}
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if c := e.candidatesOf(id); len(c) == 0 || c[0] != "bmw-a" {
			t.Fatalf("routed to %v, want bmw-a first", c)
		}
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
			if e.stateOf(id) == transfer.Succeeded {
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
	onA, skipped := 0, 0
	for _, id := range ids {
		as := e.attempts(id)
		if len(as) != 1 {
			t.Fatalf("%s: %d attempts", id, len(as))
		}
		switch as[0].BankMiddleware {
		case "bmw-a":
			onA++
		case "bmw-c":
			if strings.Contains(e.skippedQuota(id), `"skipped_quota": ["bmw-a/BIFAST"]`) {
				skipped++
			}
		default:
			t.Fatalf("%s went to %s", id, as[0].BankMiddleware)
		}
	}
	// A transfer that also found bmw-c's pool full in that run waits for
	// the next one, which starts at bmw-c: its attempt's journal doesn't
	// repeat the skip.
	if skipped == 0 {
		t.Fatal("no transfer's journal has skipped_quota")
	}
	t.Logf("bmw-a %d, bmw-c %d (%d with skipped_quota in their attempt's journal)", onA, n-onA, skipped)
	if count, amount := e.usageToday("bmw-a"); onA != 5 || count != 5 || amount != 500_000 {
		t.Fatalf("bmw-a carried %d, counted %d (%d), want 5 = the quota", onA, count, amount)
	}
	if count, _ := e.usageToday("bmw-c"); count != n-5 {
		t.Fatalf("bmw-c counted %d, want %d", count, n-5)
	}
	logged := e.events("transfer.quota")
	if len(logged) == 0 || len(logged) > 2 {
		t.Fatalf("transfer.quota logged %d times, want once per dispatcher: %v", len(logged), logged)
	}
	for _, l := range logged {
		if l["level"] != "warn" || l["outcome"] != "failure" || l["reason"] != "quota_exhausted" || l["step"] != "claim" ||
			l["bank_middleware"] != "bmw-a" || l["rail"] != "BIFAST" || l["daily_count"] != float64(5) {
			t.Fatalf("transfer.quota: %v", l)
		}
	}
}

// T§9.7: the amount cap: three transfers of 100,000 under a 250,000 cap,
// one after another: two fit, the third goes to the next route. A claim
// whose breaker then refuses gives its count back in the same transaction.
func TestQuotaAmountCapAndBreakerGivesBack(t *testing.T) {
	e := newDispatchEnv(t, dopts{routes: quotaRoutes("{daily_amount: 250000}"),
		mode: service.RoutingActive, health: &liveHealth{}, breaker: breakerCfg()})
	var got []string
	for range 3 {
		id := e.receiveAt("022", "100000.00")
		e.drive(id, transfer.Succeeded)
		got = append(got, e.attempts(id)[0].BankMiddleware)
	}
	if strings.Join(got, " ") != "bmw-a bmw-a bmw-c" {
		t.Fatalf("went to %v, want bmw-a bmw-a bmw-c", got)
	}
	if count, amount := e.usageToday("bmw-a"); count != 2 || amount != 200_000 {
		t.Fatalf("bmw-a counted %d (%d), want 2 (200000)", count, amount)
	}
	if _, err := e.breakers.Force(e.ctx, "bmw-c", "BIFAST", breaker.Open, "ops-test"); err != nil {
		t.Fatal(err)
	}
	id := e.receiveAt("022", "50000.00")
	e.drive(id, transfer.Succeeded)
	if as := e.attempts(id); as[0].BankMiddleware != "bmw-a" {
		t.Fatalf("50,000 still fits bmw-a's quota: went to %s", as[0].BankMiddleware)
	}
	id = e.receiveAt("022", "100000.00") // bmw-a used up, bmw-c's breaker open: bmw-d
	e.drive(id, transfer.Succeeded)
	if as := e.attempts(id); as[0].BankMiddleware != "bmw-d" {
		t.Fatalf("went to %s, want bmw-d", as[0].BankMiddleware)
	}
	if count, _ := e.usageToday("bmw-c"); count != 1 {
		t.Fatalf("bmw-c counted %d, want 1: a claim its breaker refused must be given back", count)
	}
}

// fixedUsage is a usage view with today's count and amount per route.
type fixedUsage map[string][2]int64

func (fixedUsage) MonthCount(string, string, time.Time) int64 { return 0 }
func (u fixedUsage) DayUsage(b, r string, _ time.Time) (int64, int64) {
	x := u[b+"/"+r]
	return x[0], x[1]
}

// The router's side (O5.6): route_quota drops a used-up route and
// transfer.quota (step route) is logged once for it, not per transfer; a
// first route the distribution step changed is on transfer.route as
// distribution, with the decision's rule distribution.
func TestRouterQuotaAndDistributionLogged(t *testing.T) {
	routes := strings.Replace(quotaRoutes("{daily_count: 5}"), "route_drained]", "route_drained, route_quota]", 1)
	routes = strings.Replace(routes, "filters:", "distribution: {exploration: 0.5}\nfilters:", 1)
	e := newDispatchEnv(t, dopts{routes: routes, mode: service.RoutingActive, health: &liveHealth{},
		usage: fixedUsage{"bmw-a/BIFAST": {5, 500_000}}})
	var ids []string
	for range 20 {
		ids = append(ids, e.receiveAt("022", "100000.00"))
	}
	if err := e.router.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	explored := 0
	for _, id := range ids {
		c := e.candidatesOf(id)
		if slices.Contains(c, "bmw-a") {
			t.Fatalf("%s routed to %v: bmw-a's quota is used up", id, c)
		}
		lines := e.eventsFor("transfer.route", id)
		if len(lines) != 1 {
			t.Fatalf("%s: transfer.route %v", id, lines)
		}
		switch lines[0]["distribution"] {
		case nil:
			if c[0] != "bmw-c" {
				t.Fatalf("%s first %v without distribution", id, c)
			}
		case "exploration":
			explored++
			if c[0] != "bmw-d" {
				t.Fatalf("%s explored to %v, want bmw-d first", id, c)
			}
		default:
			t.Fatalf("%s: distribution %v", id, lines[0]["distribution"])
		}
	}
	if explored == 0 || explored == len(ids) {
		t.Fatalf("explored %d of %d with exploration 0.5", explored, len(ids))
	}
	logged := e.events("transfer.quota")
	if len(logged) != 1 || logged[0]["step"] != "route" || logged[0]["bank_middleware"] != "bmw-a" || logged[0]["reason"] != "quota_exhausted" ||
		logged[0]["level"] != "warn" || logged[0]["business_date"] != time.Now().In(service.WIB).Format(time.DateOnly) {
		t.Fatalf("transfer.quota: %v, want one line, step route", logged)
	}
}
