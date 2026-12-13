package routing_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// v2c has SKNBI and RTGS behind T§6.4's windows; instant uses only SKNBI
// here, so all three classes can be cut off.
const v2c = `
version: 2
currency: IDR
rail_order: [SKNBI, RTGS]
bank_middlewares:
  - {name: bmw-d, rails: [SKNBI, RTGS], declared_sla: {availability: 99.5, p95_final: 1h},
     maintenance: [{weekday: THU, open: "07:00", close: "09:00"}]}
limits:
  RTGS: {min: 100000000}
windows:
  SKNBI: {open: "08:00", close: "15:00", weekdays_only: true}
  RTGS:  {open: "06:30", close: "15:00", weekdays_only: true}
service_classes:
  instant:    {match: {max: 250000000}, rails: [SKNBI], target_p95: 60s, deadline: 15m, weights: {risk: 1}}
  standard:   {rails: [SKNBI, RTGS], target_p95: 4h, deadline: 24h, deferrable: true, weights: {risk: 1}}
  high_value: {match: {min: 250000001}, rails: [RTGS], target_p95: 30m, deadline: 30m, deferrable: true, weights: {risk: 1}}
filters: [service_class_placeholder]
scorers: [risk]
`

// O5.5 (Q7, T§9.4): a deferrable class's transfer whose routes are closed
// by a window or maintenance waits when one opens again in time to finish
// by its deadline (Defers, Cutoff.OpensAt the earliest); when none can, it
// fails now (Cutoff.NoTime). instant is never deferrable, and a hard pin
// decides alone (O4.3).
func TestCutoffWaitsForDeferrableClass(t *testing.T) {
	file := strings.Replace(v2c, "[service_class_placeholder]", "[bmw_enabled, rail_capability, amount_rail_limits, rail_window, maintenance_window, route_drained]", 1)
	chain := func(ps fakePolicies) *routing.Chain {
		c, err := routing.ParseMode([]byte(file), routing.Deps{Policies: ps}, routing.ModeV2)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	wed16 := midweek.Add(6 * time.Hour)  // Wed 16:00 WIB: SKNBI and RTGS closed
	thu08 := midweek.Add(22 * time.Hour) // Thu 08:00: SKNBI opens, but bmw-d is in maintenance until 09:00
	thu09 := midweek.Add(23 * time.Hour) // both open
	fri16 := midweek.Add(54 * time.Hour) // Fri 16:00: next open Mon 08:00
	req := func(class string, amount int64, at time.Time, deadline time.Duration) routing.Request {
		r := preq(amount, at)
		r.ServiceClass, r.Deadline = class, at.Add(deadline)
		return r
	}
	for _, tc := range []struct {
		name   string
		req    routing.Request
		pins   fakePolicies
		defers bool
		opens  time.Time // zero: no Cutoff.OpensAt
		noTime bool
		cutoff bool // a Cutoff on the result
	}{
		{"standard after the cut-off: opens tomorrow", req("standard", 750_965, wed16, 24*time.Hour), nil, true, thu09, false, true},
		{"standard, maintenance after the window opens", req("standard", 750_965, thu08, 24*time.Hour), nil, true, thu09, false, true},
		{"standard over two rails: the earliest opening", req("standard", 150_000_000, wed16, 24*time.Hour), nil, true, midweek.Add(20*time.Hour + 30*time.Minute), false, true},
		{"standard on Friday: Monday is past its deadline", req("standard", 750_965, fri16, 24*time.Hour), nil, false, time.Time{}, true, true},
		{"high_value: 30m deadline", req("high_value", 300_000_000, wed16, 30*time.Minute), nil, false, time.Time{}, true, true},
		{"instant fails fast", req("instant", 750_965, wed16, 15*time.Minute), nil, false, time.Time{}, false, false},
		{"a hard pin decides alone", req("standard", 750_965, wed16, 24*time.Hour),
			fakePolicies{pol("p", policy.Pin, policy.Hard, []string{"bmw-d"}, []string{"SKNBI"})}, true, time.Time{}, false, false},
	} {
		res := chain(tc.pins).Route(context.Background(), tc.req)
		if len(res.Candidates) != 0 {
			t.Fatalf("%s: candidates %v, want none", tc.name, res.Candidates)
		}
		if res.Defers() != tc.defers || (res.Cutoff != nil) != tc.cutoff {
			t.Errorf("%s: Defers %v, Cutoff %+v; want Defers %v, a Cutoff %v", tc.name, res.Defers(), res.Cutoff, tc.defers, tc.cutoff)
			continue
		}
		if res.Cutoff == nil {
			continue
		}
		if res.Cutoff.NoTime != tc.noTime || (res.Cutoff.OpensAt == nil) != tc.opens.IsZero() ||
			(res.Cutoff.OpensAt != nil && !res.Cutoff.OpensAt.Equal(tc.opens)) {
			t.Errorf("%s: Cutoff %+v (opens %v), want opens %v, NoTime %v", tc.name, *res.Cutoff, res.Cutoff.OpensAt, tc.opens, tc.noTime)
		}
		want := "CUTOFF" // a window closed it
		if tc.req.Now.Equal(thu08) {
			want = "RAIL_UNAVAILABLE" // only maintenance did
		}
		if res.NoCandidateReason() != want {
			t.Errorf("%s: reason %s, want %s", tc.name, res.NoCandidateReason(), want)
		}
	}
}

// O5.5: Reopens is the first minute a route is out of both its rail's
// window and its bank's maintenance; now when it's open; zero beyond a week.
func TestReopens(t *testing.T) {
	c, err := routing.ParseMode([]byte(strings.Replace(v2c, "[service_class_placeholder]", "[rail_window]", 1)), routing.Deps{}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	cfg := c.Config()
	d := routing.Candidate{BankMiddleware: "bmw-d", Rail: "SKNBI"}
	for _, tc := range []struct{ at, want time.Time }{
		{midweek, midweek}, // Wed 10:00, open
		{midweek.Add(6*time.Hour + 30*time.Second), midweek.Add(23 * time.Hour)}, // Wed 16:00:30 → Thu 09:00 (maintenance till then)
		{midweek.Add(54 * time.Hour), midweek.Add(5*24*time.Hour - 2*time.Hour)}, // Fri 16:00 → Mon 08:00
	} {
		if got := cfg.Reopens(d, tc.at); !got.Equal(tc.want) {
			t.Errorf("at %s: reopens %s, want %s", tc.at, got, tc.want)
		}
	}
	never := strings.Replace(v2c, "[service_class_placeholder]", "[rail_window]", 1)
	never = strings.Replace(never, `maintenance: [{weekday: THU, open: "07:00", close: "09:00"}]`, `maintenance: [{open: "00:00", close: "23:59"}, {open: "23:59", close: "00:00"}]`, 1)
	c2, err := routing.ParseMode([]byte(never), routing.Deps{}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	if got := c2.Config().Reopens(d, midweek); !got.IsZero() {
		t.Errorf("always in maintenance: reopens %s, want never", got)
	}
}
