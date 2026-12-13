package routing_test

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/routing"
)

// Three BIFAST routes that promise the same, priced differently (T§6.1).
// The class weighs cost heavily, as T§8.3 suggests for standard.
const priced = `
version: 2
currency: IDR
rail_order: [BIFAST, RTGS]
bank_middlewares:
  - {name: bmw-x, rails: [BIFAST], declared_sla: {availability: 99.5, p95_final: 10s}}
  - {name: bmw-y, rails: [BIFAST], declared_sla: {availability: 99.5, p95_final: 10s}}
  - {name: bmw-z, rails: [BIFAST, RTGS], declared_sla: {availability: 99.5, p95_final: 10s}}
service_classes:
  standard: {match: {max: 250000000}, rails: [BIFAST], target_p95: 4h, deadline: 4h, max_risk: 0.05,
             weights: {risk: 0.35, speed: 0.05, cost: 0.5, preference: 0.1}}
  high_value: {match: {min: 250000001}, rails: [RTGS], target_p95: 30m, deadline: 30m,
               weights: {risk: 0.6, speed: 0.2, cost: 0.1, preference: 0.1}}
pricing:
  bmw-x: {BIFAST: {flat: 2500, tiers: [{from_month_count: 100, flat: 1000}]}}
  bmw-y: {BIFAST: {flat: 1500}}
  bmw-z: {BIFAST: {flat: 4000}, RTGS: {percent_bp: 1, min: 25000, max: 100000}}
filters: [bmw_enabled, rail_capability, amount_rail_limits, breaker_open]
scorers: [risk, speed, cost, preference]
`

type fakeUsage map[string]int64

func (f fakeUsage) MonthCount(b, r string, _ time.Time) int64         { return f[b+"/"+r] }
func (f fakeUsage) DayUsage(string, string, time.Time) (int64, int64) { return 0, 0 }

func costChain(t *testing.T, h routing.HealthView, u routing.UsageView) *routing.Chain {
	t.Helper()
	c, err := routing.ParseMode([]byte(priced), routing.Deps{Health: h, Usage: u}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func routeAt(c *routing.Chain, amount int64) routing.Result {
	return c.Route(context.Background(), routing.Request{TransferID: "t-cost", Amount: amount, Currency: "IDR", BankCode: "022", Now: midweek})
}

func scoreOf(r routing.Result, bmw string) routing.CandidateScore {
	for _, s := range r.Scores {
		if s.BankMiddleware == bmw {
			return s
		}
	}
	return routing.CandidateScore{}
}

// T§6.2, O3 exit: with routes equally healthy, the cheaper one gets the
// transfer. The cost component is 1 − (cost − min) / (max − min), the
// decision records each route's expected cost, and a volume tier (this
// month's count, T§6.1) changes the price and so the order.
func TestCheaperWinsWhenEquallyHealthy(t *testing.T) {
	r := routeAt(costChain(t, fakeHealth{}, fakeUsage{}), 1_000_000)
	if got := names(r.Candidates); got != "bmw-y/BIFAST bmw-x/BIFAST bmw-z/BIFAST" {
		t.Fatalf("candidates = %s, want the cheapest first", got)
	}
	for bmw, want := range map[string]struct {
		cost int64
		comp float64
	}{"bmw-y": {1500, 1}, "bmw-x": {2500, 0.6}, "bmw-z": {4000, 0}} {
		s := scoreOf(r, bmw)
		if s.ExpectedCost == nil || *s.ExpectedCost != want.cost || math.Abs(s.Components["cost"]-want.comp) > 1e-9 || s.Weights["cost"] != 0.5 {
			t.Errorf("%s: expected cost %v, cost component %v (weight %v), want %d %v", bmw, s.ExpectedCost, s.Components["cost"], s.Weights["cost"], want.cost, want.comp)
		}
	}
	// bmw-x has carried 100 transfers this month: its tier is 1,000.
	tiered := routeAt(costChain(t, fakeHealth{}, fakeUsage{"bmw-x/BIFAST": 100}), 1_000_000)
	if got := names(tiered.Candidates); got != "bmw-x/BIFAST bmw-y/BIFAST bmw-z/BIFAST" || *scoreOf(tiered, "bmw-x").ExpectedCost != 1000 {
		t.Fatalf("with bmw-x's volume tier: %s, %+v", got, scoreOf(tiered, "bmw-x"))
	}
	// A percentage fee is priced on the amount: RTGS 1 bp, min 25,000.
	hv := routeAt(costChain(t, fakeHealth{}, fakeUsage{}), 300_000_000)
	if s := scoreOf(hv, "bmw-z"); s.ExpectedCost == nil || *s.ExpectedCost != 30_000 || s.Components["cost"] != 1 {
		t.Fatalf("RTGS: %+v", s)
	}
}

// T§6.2: quality first, then cost. A route whose risk is above the class's
// max_risk gets no credit for being cheap (component 0, reason
// above_max_risk) and doesn't set the range the others are measured on, so
// a dearer, healthy route wins. If every route is above max_risk, cost
// still orders them: the gate never empties the field.
func TestCheapButRiskyLoses(t *testing.T) {
	risky := routing.RouteHealth{State: "degraded", Calls: 200, Bad: 40, Finals: 200, FinalP95: 5 * time.Second}
	ok := routing.RouteHealth{State: "healthy", Calls: 200, Bad: 0, Finals: 200, FinalP95: 5 * time.Second}
	r := routeAt(costChain(t, fakeHealth{"bmw-y/BIFAST": risky, "bmw-x/BIFAST": ok, "bmw-z/BIFAST": ok}, nil), 1_000_000)
	if r.Candidates[0].BankMiddleware != "bmw-x" {
		t.Fatalf("candidates = %s, want bmw-x (the cheapest under max_risk) first", names(r.Candidates))
	}
	y := scoreOf(r, "bmw-y")
	if y.Components["cost"] != 0 || y.Reasons["cost"] != "above_max_risk" || y.ExpectedCost == nil || *y.ExpectedCost != 1500 {
		t.Fatalf("bmw-y (risk %v): %+v", y.Risk, y)
	}
	if x := scoreOf(r, "bmw-x"); x.Components["cost"] != 1 {
		t.Fatalf("bmw-x is the cheapest route under max_risk: %+v", x)
	}
	all := routeAt(costChain(t, fakeHealth{"bmw-y/BIFAST": risky, "bmw-x/BIFAST": risky, "bmw-z/BIFAST": risky}, nil), 1_000_000)
	if names(all.Candidates) != "bmw-y/BIFAST bmw-x/BIFAST bmw-z/BIFAST" || scoreOf(all, "bmw-y").Components["cost"] != 1 {
		t.Fatalf("every route risky: %s %+v", names(all.Candidates), all.Scores)
	}
}

// Every candidate costing the same: cost doesn't separate them (1 each).
// A route without pricing has no expected cost and scores 0.
func TestCostEqualAndUnpriced(t *testing.T) {
	cfg := []byte(`
version: 2
currency: IDR
rail_order: [BIFAST]
bank_middlewares:
  - {name: bmw-x, rails: [BIFAST]}
  - {name: bmw-y, rails: [BIFAST]}
  - {name: bmw-z, rails: [BIFAST]}
service_classes:
  instant: {match: {min: 1}, rails: [BIFAST], target_p95: 60s, deadline: 15m, weights: {risk: 0.5, cost: 0.5}}
pricing:
  bmw-x: {BIFAST: {flat: 2500}}
  bmw-y: {BIFAST: {flat: 2500}}
filters: [rail_capability]
scorers: [risk, cost]
`)
	c, err := routing.ParseMode(cfg, routing.Deps{}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	r := routeAt(c, 1_000_000)
	if scoreOf(r, "bmw-x").Components["cost"] != 1 || scoreOf(r, "bmw-y").Components["cost"] != 1 {
		t.Fatalf("equal costs: %+v", r.Scores)
	}
	if z := scoreOf(r, "bmw-z"); z.Components["cost"] != 0 || z.Reasons["cost"] != "unpriced" || z.ExpectedCost != nil {
		t.Fatalf("unpriced: %+v", z)
	}
	if r.Candidates[2].BankMiddleware != "bmw-z" {
		t.Fatalf("candidates = %s", names(r.Candidates))
	}
}

// T§10.3: every priced route exists and each schedule prices every
// transfer.
func TestPricingValidation(t *testing.T) {
	const y = "  bmw-y: {BIFAST: {flat: 1500}}\n"
	for _, c := range []struct{ with, want string }{
		{y + "  bmw-q: {BIFAST: {flat: 1}}\n", `pricing: no bank middleware "bmw-q"`},
		{"  bmw-y: {RTGS: {flat: 1}}\n", `pricing: bmw-y has no rail "RTGS"`},
		{"  bmw-y: {BIFAST: {flat: 1, percent_bp: 1}}\n", "pricing: bmw-y BIFAST: flat and percent_bp can't both be set"},
		{"  bmw-y: {BIFAST: {percent_bp: 1, min: 9, max: 8, tiers: [{from_month_count: 0, flat: 1}]}}\n",
			"pricing: bmw-y BIFAST: tiers[0]: from_month_count must be above 0"},
	} {
		_, err := routing.ParseMode([]byte(strings.Replace(priced, y, c.with, 1)), routing.Deps{}, routing.ModeV2)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: got %v, want %q", c.with, err, c.want)
		}
	}
	if _, err := routing.Parse([]byte(strings.Replace(equalV1, "rules:", "pricing: {bmw-x: {BIFAST: {flat: 1}}}\nrules:", 1))); err == nil ||
		!strings.Contains(err.Error(), "pricing and distribution need version 2") {
		t.Fatalf("pricing in a version 1 file: %v", err)
	}
}

const equalV1 = `
version: 1
currency: IDR
rail_order: [BIFAST]
bank_middlewares:
  - {name: bmw-x, rails: [BIFAST]}
rules: [bmw_enabled, rail_capability]
`
