package routing_test

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/routing"
)

const v2 = `
version: 2
currency: IDR
rail_order: [INTRABANK, BIFAST, RTOL, SKNBI, RTGS]
bank_middlewares:
  - {name: bmw-a, rails: [BIFAST, RTOL], declared_sla: {availability: 99.5, p95_final: 10s},
     maintenance: [{weekday: SUN, open: "23:00", close: "01:00"}]}
  - {name: bmw-b, rails: [INTRABANK], home_bank: "014"}
  - {name: bmw-c, rails: [BIFAST], declared_sla: {availability: 99.0, p95_final: 45s}}
  - {name: bmw-d, rails: [BIFAST, SKNBI, RTGS]}
limits:
  BIFAST: {max: 250000000}
  RTOL: {max: 50000000}
  RTGS: {min: 100000000}
service_classes:
  instant: {match: {max: 250000000}, rails: [INTRABANK, BIFAST, RTOL], target_p95: 60s, deadline: 15m, max_risk: 0.05,
            inquiry: [2s, 5s], weights: {risk: 0.5, speed: 0.3, preference: 0.2}}
  high_value: {match: {min: 250000001}, rails: [RTGS], target_p95: 30m, deadline: 30m, deferrable: true,
               weights: {risk: 1}}
health: {window: 5m, min_calls: 20, prior_weight: 50, degraded: {success_below: 0.97, unknown_above: 0.01, latency_above: 8s}, recover_margin: 0.01}
filters: [bmw_enabled, rail_capability, amount_rail_limits, rail_window, maintenance_window, route_drained, breaker_open]
scorers: [risk, speed, preference]
`

// T§10.3: the whole file is validated before it's used; every problem is
// reported, and the live chain stays.
func TestConfigV2Validation(t *testing.T) {
	if _, err := routing.Parse([]byte(v2)); err != nil {
		t.Fatalf("valid v2: %v", err)
	}
	for name, c := range map[string]struct{ from, to, want string }{
		"version 3":           {"version: 2", "version: 3", "version must be 1 or 2"},
		"rules in v2":         {"scorers: [risk, speed, preference]", "scorers: [risk, speed, preference]\nrules: [bmw_enabled]", "not rules"},
		"no filters":          {"filters: [bmw_enabled, rail_capability, amount_rail_limits, rail_window, maintenance_window, route_drained, breaker_open]", "", "no filters"},
		"unknown filter":      {"breaker_open]", "breaker_open, route_quotas]", `unknown filter "route_quotas"`},
		"unknown scorer":      {"scorers: [risk, speed, preference]", "scorers: [risk, speed, preference, fee]", `unknown scorer "fee"`},
		"scorer twice":        {"scorers: [risk, speed, preference]", "scorers: [risk, speed, risk]", `scorer "risk" listed twice`},
		"weights not 1":       {"weights: {risk: 0.5, speed: 0.3, preference: 0.2}", "weights: {risk: 0.5, speed: 0.3, preference: 0.3}", "weights sum to 1.1000"},
		"weight not a scorer": {"weights: {risk: 1}", "weights: {risk: 0.5, cost: 0.5}", `weight for "cost"`},
		"negative weight":     {"weights: {risk: 1}", "weights: {risk: 1.5, speed: -0.5}", "weight speed is negative"},
		"class rail":          {"rails: [RTGS]", "rails: [RTGS, SWIFT]", `rail "SWIFT" isn't in rail_order`},
		"max_risk":            {"max_risk: 0.05", "max_risk: 1.5", "max_risk must be in [0, 1]"},
		"inquiry order":       {"inquiry: [2s, 5s]", "inquiry: [5s, 2s]", "inquiry delays must be positive and increasing"},
		"no classes":          {"service_classes:", "old_classes:", "field old_classes not found"},
		"maintenance weekday": {"weekday: SUN", "weekday: SUNDAY", "weekday must be one of"},
		"maintenance clock":   {`close: "01:00"`, `close: "25:00"`, "open and close must be HH:MM"},
		"maintenance empty":   {`close: "01:00"`, `close: "23:00"`, "open and close are the same minute"},
		"declared sla":        {"availability: 99.5", "availability: 120", "declared_sla needs availability in (0, 100]"},
		"health window":       {"window: 5m", "window: 30s", "window must be at least 1m"},
		"health margin":       {"recover_margin: 0.01", "recover_margin: 0.7", "recover_margin must be in [0, 0.5)"},
		"negative limits":     {"{name: bmw-c, rails: [BIFAST], declared_sla: {availability: 99.0, p95_final: 45s}}", "{name: bmw-c, rails: [BIFAST], limits: {concurrency: -1}}", "bmw-c: limits can't be negative"},
		"quarantine":          {"recover_margin: 0.01", "recover_margin: 0.01, late_event_quarantine: -1m", "late_event_quarantine can't be negative"},
		"health success":      {"success_below: 0.97", "success_below: 1.2", "success_below must be in [0, 1)"},
	} {
		if !strings.Contains(v2, c.from) {
			t.Fatalf("%s: %q not in the base file", name, c.from)
		}
		_, err := routing.Parse([]byte(strings.Replace(v2, c.from, c.to, 1)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// Two problems, both reported.
	_, err := routing.Parse([]byte(strings.Replace(strings.Replace(v2, "max_risk: 0.05", "max_risk: 2", 1), "window: 5m", "window: 1s", 1)))
	if err == nil || !strings.Contains(err.Error(), "max_risk") || !strings.Contains(err.Error(), "window must be") {
		t.Fatalf("every problem: %v", err)
	}
}

// A version 1 file still loads (O2.2; the shipped files are version 2
// since 2026-12-11, TestShippedConfigIsV2AndBuildsV1Chain), and what version
// 2 adds is refused in it: a typo must not silently change routing.
// declared_sla and maintenance are allowed in either version.
func TestConfigV1StillLoads(t *testing.T) {
	for _, mode := range []routing.Mode{routing.ModeV1, routing.ModeV2} {
		c, err := routing.ParseMode([]byte(sample), routing.Deps{}, mode)
		if err != nil || c.Config().Version != 1 {
			t.Fatalf("mode %v: %v", mode, err)
		}
		if r := c.Route(context.Background(), routing.Request{TransferID: "t", Amount: 1_000_000, Currency: "IDR", BankCode: "022", Now: midweek}); r.Version != 0 || r.Scores != nil {
			t.Fatalf("mode %v: a v1 file made a v2 decision: %+v", mode, r)
		}
	}
	for name, add := range map[string]string{
		"filters":      "filters: [bmw_enabled]",
		"scorers":      "scorers: [risk]",
		"health":       "health: {window: 5m}",
		"distribution": "distribution: {max_share: 0.7}",
	} {
		if _, err := routing.Parse([]byte(sample + add + "\n")); err == nil || !strings.Contains(err.Error(), "need version 2") {
			t.Errorf("v1 with %s: %v", name, err)
		}
	}
	withWeights := sample + "service_classes:\n  instant: {match: {max: 0}, deadline: 15m, target_p95: 60s, weights: {risk: 1}}\n"
	if _, err := routing.Parse([]byte(withWeights)); err == nil || !strings.Contains(err.Error(), "need version 2") {
		t.Errorf("v1 with class weights: %v", err)
	}
	withSLA := strings.Replace(sample, "{name: bmw-c, rails: [BIFAST]}", `{name: bmw-c, rails: [BIFAST], declared_sla: {availability: 99, p95_final: 45s}, maintenance: [{open: "01:00", close: "02:00"}]}`, 1)
	if _, err := routing.Parse([]byte(withSLA)); err != nil {
		t.Fatalf("v1 with declared_sla and maintenance: %v", err)
	}
}

// T§5.2: a window that closes before it opens runs past midnight into the
// next day; a window with a weekday holds only from that day's evening.
func TestMaintenanceOvernightWindow(t *testing.T) {
	c := chain(t, v2).Config()
	sun := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, wib) } // 29 Nov 2026 is a Sunday
	for _, w := range []struct {
		at   time.Time
		want bool
	}{
		{sun(29, 22, 59), false},
		{sun(29, 23, 0), true},
		{sun(29, 23, 59), true},
		{sun(30, 0, 30), true}, // Monday morning
		{sun(30, 1, 0), false}, // close is exclusive
		{sun(28, 23, 30), false},
		{sun(29, 0, 30), false}, // Sunday morning: Saturday opened no window
		{sun(30, 23, 30), false},
		{time.Date(2026, 11, 29, 16, 30, 0, 0, time.UTC), true}, // 23:30 WIB, whatever the location
	} {
		if got := c.InMaintenance("bmw-a", w.at); got != w.want {
			t.Errorf("%s: %v, want %v", w.at.Format(time.RFC3339), got, w.want)
		}
	}
	if c.InMaintenance("bmw-c", sun(29, 23, 30)) {
		t.Fatal("bmw-c declares no window")
	}
	every := chain(t, strings.Replace(v2, "weekday: SUN, ", "", 1)).Config()
	if !every.InMaintenance("bmw-a", sun(25, 0, 15)) || !every.InMaintenance("bmw-a", sun(26, 23, 15)) {
		t.Fatal("a window without a weekday holds every night")
	}
	r := chainV2(t, v2).Route(context.Background(), routing.Request{TransferID: "t", Amount: 1_000_000, Currency: "IDR", BankCode: "022", Now: sun(29, 23, 30)})
	if !hasDecision(r, "bmw-a", "BIFAST", "maintenance_window", false, "maintenance") || strings.Contains(names(r.Candidates), "bmw-a") {
		t.Fatalf("in maintenance: %s %+v", names(r.Candidates), r.Decisions)
	}
}

type fakeHealth map[string]routing.RouteHealth

func (f fakeHealth) RouteHealth(b, r string, _ time.Duration) routing.RouteHealth {
	if h, ok := f[b+"/"+r]; ok {
		return h
	}
	return routing.RouteHealth{State: "healthy"}
}
func (fakeHealth) SnapshotAt() time.Time { return midweek.Add(-10 * time.Second) }

// T§5.4: risk is a Beta estimate whose prior is worth prior_weight (50)
// calls: with no calls it is the declared unavailability; a few bad calls
// move it a little; 500 calls are mostly the measurement.
func TestRiskPrior(t *testing.T) {
	c := chain(t, v2).Config()
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-9 }
	for _, w := range []struct {
		name      string
		bmw       string
		calls     int64
		bad       int64
		want      float64
		wantAbout float64
	}{
		{name: "no calls, declared 99.5", bmw: "bmw-a", want: 0.005},
		{name: "no calls, declared 99.0", bmw: "bmw-c", want: 0.01},
		{name: "no calls, nothing declared", bmw: "bmw-d", want: 1 - routing.DefaultAvailability/100},
		{name: "5 calls, 1 bad", bmw: "bmw-a", calls: 5, bad: 1, want: (1 + 0.25) / 55},
		{name: "5 calls, all good", bmw: "bmw-a", calls: 5, want: 0.25 / 55},
		{name: "500 calls, 50 bad", bmw: "bmw-a", calls: 500, bad: 50, want: (50 + 0.25) / 550, wantAbout: 0.0914},
	} {
		got := c.Risk(w.bmw, routing.RouteHealth{Calls: w.calls, Bad: w.bad})
		if !near(got, w.want) || (w.wantAbout > 0 && math.Abs(got-w.wantAbout) > 0.0001) {
			t.Errorf("%s: risk %.6f, want %.6f", w.name, got, w.want)
		}
	}
	// 5 calls, 1 bad hardly moves the risk; 500 calls, 50 bad (10 %) nearly does.
	if r := c.Risk("bmw-a", routing.RouteHealth{Calls: 5, Bad: 1}); r > 0.03 {
		t.Fatalf("5 calls condemned the route: %.4f", r)
	}
}

// A version 2 chain: the class's rails, the filters, then the class's
// weights over risk, speed and preference; the decision v2 records each
// candidate's score, components, weights, health and risk, and the
// snapshot time. A drained route is dropped with its reason.
func TestV2ChainScoresAndDrains(t *testing.T) {
	view := fakeHealth{
		// bmw-a: 200 calls, 20 bad: risky. bmw-d: fast and clean.
		"bmw-a/BIFAST": {State: "degraded", Calls: 200, Bad: 20, Finals: 180, FinalP95: 40 * time.Second},
		"bmw-d/BIFAST": {State: "healthy", Calls: 200, Bad: 0, Finals: 200, FinalP95: 3 * time.Second},
		"bmw-c/BIFAST": {State: "down", Drained: true},
	}
	c, err := routing.ParseMode([]byte(v2), routing.Deps{Health: view}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	r := c.Route(context.Background(), routing.Request{TransferID: "t-1", Amount: 1_000_000, Currency: "IDR", BankCode: "022", Now: midweek,
		ServiceClass: "instant"})
	if r.Version != 2 || r.SnapshotAt == nil || !r.SnapshotAt.Equal(midweek.Add(-10*time.Second)) {
		t.Fatalf("decision v2: version %d, snapshot %v", r.Version, r.SnapshotAt)
	}
	if got := names(r.Candidates); !strings.HasPrefix(got, "bmw-d/BIFAST") || strings.Contains(got, "bmw-c") || strings.Contains(got, "SKNBI") {
		t.Fatalf("candidates = %s", got)
	}
	if !hasDecision(r, "bmw-c", "BIFAST", "route_drained", false, "drained") ||
		!hasDecision(r, "bmw-d", "SKNBI", "service_class", false, "rail_not_in_class") {
		t.Fatalf("decisions = %+v", r.Decisions)
	}
	if len(r.Scores) != len(r.Candidates) {
		t.Fatalf("%d scores for %d candidates", len(r.Scores), len(r.Candidates))
	}
	d := r.Scores[0]
	if d.Weights["risk"] != 0.5 || d.Weights["speed"] != 0.3 || d.Weights["preference"] != 0.2 || d.Health != "healthy" || d.Risk == nil {
		t.Fatalf("bmw-d score = %+v", d)
	}
	// risk 0.5 × (1 − 0.25/250) + speed 0.3 × (1 − 3/60) + preference 0 (no default declared: 99.0 → α 0.5)
	wantRisk := (0 + 50*(1-routing.DefaultAvailability/100)) / 250
	want := 0.5*(1-wantRisk) + 0.3*(1-3.0/60)
	if math.Abs(d.Score-want) > 1e-9 || math.Abs(*d.Risk-wantRisk) > 1e-9 {
		t.Fatalf("bmw-d score %.6f risk %.6f, want %.6f %.6f", d.Score, *d.Risk, want, wantRisk)
	}
	// Above the instant band: high_value, RTGS only, weighted on risk alone.
	hv := c.Route(context.Background(), routing.Request{TransferID: "t-2", Amount: 300_000_000, Currency: "IDR", BankCode: "022", Now: midweek})
	if names(hv.Candidates) != "bmw-d/RTGS" || hv.Scores[0].Weights["risk"] != 1 || hv.Scores[0].Weights["speed"] != 0 {
		t.Fatalf("high_value: %s %+v", names(hv.Candidates), hv.Scores)
	}
	// The home bank's preference: bmw-b's INTRABANK for a beneficiary at
	// 014 gets preference 1. It is one component among three: with no
	// measurements and no declared SLA, its speed is 0, and the measured
	// fast route still comes first.
	home := c.Route(context.Background(), routing.Request{TransferID: "t-3", Amount: 1_000_000, Currency: "IDR", BankCode: "014", Now: midweek})
	var b *routing.CandidateScore
	for i := range home.Scores {
		if home.Scores[i].BankMiddleware == "bmw-b" {
			b = &home.Scores[i]
		}
	}
	if b == nil || b.Components["preference"] != 1 || b.Reasons["preference"] != "home_bank_preferred" || b.Components["speed"] != 0 ||
		b.Reasons["speed"] != "no_data" || home.Scores[0].BankMiddleware != "bmw-d" {
		t.Fatalf("home bank: %+v", home.Scores)
	}
}

// T§8.3: speed is 1 − min(1, p95 / class target), measured once the window
// has min_calls finals, else the declared p95_final, else the target.
func TestSpeedScorer(t *testing.T) {
	view := fakeHealth{
		"bmw-a/BIFAST": {Finals: 19, FinalP95: time.Second},       // too few finals: declared 10s
		"bmw-c/BIFAST": {Finals: 50, FinalP95: 15 * time.Second},  // measured
		"bmw-d/BIFAST": {Finals: 50, FinalP95: 120 * time.Second}, // slower than the target: 0
	}
	c, err := routing.ParseMode([]byte(strings.Replace(v2, "weights: {risk: 0.5, speed: 0.3, preference: 0.2}", "weights: {speed: 1}", 1)),
		routing.Deps{Health: view}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	r := c.Route(context.Background(), routing.Request{TransferID: "t", Amount: 1_000_000, Currency: "IDR", BankCode: "022", Now: midweek})
	got := map[string]float64{}
	reason := map[string]string{}
	for _, s := range r.Scores {
		got[s.BankMiddleware+"/"+s.Rail], reason[s.BankMiddleware+"/"+s.Rail] = s.Components["speed"], s.Reasons["speed"]
	}
	for route, want := range map[string]float64{"bmw-a/BIFAST": 1 - 10.0/60, "bmw-c/BIFAST": 1 - 15.0/60, "bmw-d/BIFAST": 0, "bmw-a/RTOL": 1 - 10.0/60} {
		if math.Abs(got[route]-want) > 1e-9 {
			t.Errorf("%s: speed %.4f, want %.4f", route, got[route], want)
		}
	}
	if reason["bmw-a/BIFAST"] != "declared_sla" || reason["bmw-c/BIFAST"] != "" {
		t.Fatalf("reasons = %v", reason)
	}
	if names(r.Candidates)[:len("bmw-a/BIFAST")] != "bmw-a/BIFAST" && names(r.Candidates)[:len("bmw-a/RTOL")] != "bmw-a/RTOL" {
		t.Fatalf("fastest first: %s", names(r.Candidates))
	}
}
