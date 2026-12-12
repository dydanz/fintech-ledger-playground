package routing_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// dayUsage is a UsageView of today's count and amount per route.
type dayUsage map[string][2]int64

func (dayUsage) MonthCount(string, string, time.Time) int64 { return 0 }
func (u dayUsage) DayUsage(b, r string, _ time.Time) (int64, int64) {
	x := u[b+"/"+r]
	return x[0], x[1]
}

// v2q is the policy test file with bmw-a's BI-FAST capped at 10 transfers
// or 5,000,000 a day, and route_quota after client_policy (T§8.2).
var v2q = strings.Replace(strings.Replace(v2p,
	"rails: [BIFAST, RTOL], declared_sla", "rails: [BIFAST, RTOL], quota: {BIFAST: {daily_count: 10, daily_amount: 5000000}}, declared_sla", 1),
	"client_policy, breaker_open]", "client_policy, route_quota, breaker_open]", 1)

func quotaChain(t *testing.T, u routing.UsageView, ps fakePolicies, mode routing.Mode) *routing.Chain {
	t.Helper()
	c, err := routing.ParseMode([]byte(v2q), routing.Deps{Usage: u, Policies: ps}, mode)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// T§9.7 (O5.6): a route whose daily quota can't take the transfer is
// dropped by route_quota, and the next route takes it; one that can is
// kept. A hard pin to the capped route waits (the quota comes back),
// and routing v1 has no route_quota (the dispatcher's claim enforces the
// cap in every mode).
func TestQuotaExhaustedMovesTraffic(t *testing.T) {
	ctx := context.Background()
	req := preq(1_000_000, midweek)
	for name, tc := range map[string]struct {
		used    [2]int64
		dropped bool
	}{
		"room":             {used: [2]int64{9, 4_000_000}},
		"count used up":    {used: [2]int64{10, 1_000_000}, dropped: true},
		"amount used up":   {used: [2]int64{3, 4_000_001}, dropped: true},
		"amount just fits": {used: [2]int64{3, 4_000_000}},
		"nothing used yet": {},
		"other route used": {},
	} {
		u := dayUsage{"bmw-a/BIFAST": tc.used}
		if name == "other route used" {
			u = dayUsage{"bmw-c/BIFAST": {100, 1_000_000_000}}
		}
		res := quotaChain(t, u, nil, routing.ModeV2).Route(ctx, req)
		gone := hasDecision(res, "bmw-a", "BIFAST", routing.RuleQuota, false, routing.ReasonQuotaExhausted)
		if gone != tc.dropped || strings.Contains(names(res.Candidates), "bmw-a/BIFAST") == tc.dropped {
			t.Fatalf("%s: candidates %s, dropped %v: %+v", name, names(res.Candidates), gone, res.Decisions)
		}
		if tc.dropped && names(res.Candidates[:1]) != "bmw-a/RTOL" { // the next route
			t.Fatalf("%s: first %s, want bmw-a/RTOL", name, names(res.Candidates[:1]))
		}
	}
	full := dayUsage{"bmw-a/BIFAST": {10, 0}}
	pin := fakePolicies{pol("pin", policy.Pin, policy.Hard, []string{"bmw-a"}, []string{"BIFAST"})}
	res := quotaChain(t, full, pin, routing.ModeV2).Route(ctx, req)
	if len(res.Candidates) != 0 || res.Pin == nil || !res.Pin.Wait {
		t.Fatalf("hard pin to a used-up quota: %s %+v, want no route and a wait", names(res.Candidates), res.Pin)
	}
	if v1 := quotaChain(t, full, nil, routing.ModeV1).Route(ctx, req); names(v1.Candidates[:1]) != "bmw-a/BIFAST" {
		t.Fatalf("routing v1 has no route_quota: first %s", names(v1.Candidates[:1]))
	}
}

// T§9.7: quotas are validated with the file.
func TestQuotaValidation(t *testing.T) {
	for name, tc := range map[string]struct{ quota, want string }{
		"rail":     {"{SKNBI: {daily_count: 1}}", `quota for rail "SKNBI", which it doesn't offer`},
		"negative": {"{BIFAST: {daily_amount: -1}}", "quota BIFAST can't be negative"},
		"empty":    {"{BIFAST: {}}", "quota BIFAST needs daily_amount or daily_count"},
	} {
		y := strings.Replace(v2q, "quota: {BIFAST: {daily_count: 10, daily_amount: 5000000}}", "quota: "+tc.quota, 1)
		if _, err := routing.Parse([]byte(y)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	c, err := routing.Parse([]byte(v2q))
	if err != nil {
		t.Fatal(err)
	}
	if q, ok := c.Config().QuotaOf("bmw-a", "BIFAST"); !ok || q.DailyCount != 10 || q.DailyAmount != 5_000_000 {
		t.Fatalf("QuotaOf: %+v %v", q, ok)
	}
	if _, ok := c.Config().QuotaOf("bmw-a", "RTOL"); ok {
		t.Fatal("RTOL has no quota")
	}
}
