package routing_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/routing"
)

// The rules list routing.yaml had as version 1 (before Dandi's decision of
// 2026-12-11 made the shipped file version 2): routing v1 is this chain.
var shippedV1Rules = []string{"bmw_enabled", "rail_capability", "amount_rail_limits", "rail_window",
	"intrabank_preference", "route_drained", "breaker_open"}

// The shipped files are version 2 (orchestrator O2.2, decided 2026-12-11:
// one file, no separate routing-v2.yaml), and in routing v1 mode, MOM's
// only mode until O2.3, they build routing v1's chain: the golden matrix
// (TestV1ConfigSameDecisions) reads these same files.
func TestShippedConfigIsV2AndBuildsV1Chain(t *testing.T) {
	for _, p := range []string{"../../../config/money-out/routing.yaml", "../../../deploy/e2e/money-out/routing.yaml"} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		c, err := routing.ParseWith(b, routing.Deps{})
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if c.Config().Version != 2 {
			t.Fatalf("%s: version %d, want 2", p, c.Config().Version)
		}
		if got := c.Rules(); !slices.Equal(got, shippedV1Rules) {
			t.Fatalf("%s: v1 mode built %v, want routing v1's %v", p, got, shippedV1Rules)
		}
		r := c.Route(context.Background(), routing.Request{TransferID: "t", Amount: 1_000_000, Currency: "IDR", BankCode: "022", Now: midweek})
		if r.Version != 0 || r.Scores != nil {
			t.Fatalf("%s: v1 mode made a decision v2: %+v", p, r)
		}
		v2c, err := routing.ParseMode(b, routing.Deps{}, routing.ModeV2)
		if err != nil {
			t.Fatalf("%s v2 mode: %v", p, err)
		}
		if r := v2c.Route(context.Background(), routing.Request{TransferID: "t", Amount: 1_000_000, Currency: "IDR", BankCode: "022", Now: midweek}); r.Version != 2 {
			t.Fatalf("%s: v2 mode made a decision v%d", p, r.Version)
		}
	}
	if _, err := os.Stat("../../../config/money-out/routing-v2.yaml"); !os.IsNotExist(err) {
		t.Fatalf("routing-v2.yaml should be gone (one file): %v", err)
	}
}

// How v1 mode derives routing v1's rules from a version 2 file: the filters
// routing v1 had, in the file's order; the v2-only ones (maintenance_window,
// and later health_gate, sla_feasible, …) left out; and the home-bank sort
// (intrabank_preference) where v1 ran it, after the static filters and
// before the first of route_drained and breaker_open, when the file scores
// preference or home_bank.
func TestV1RulesFromV2File(t *testing.T) {
	all := "filters: [bmw_enabled, rail_capability, amount_rail_limits, rail_window, maintenance_window, route_drained, breaker_open]"
	for name, c := range map[string]struct {
		filters, scorers string
		want             []string
	}{
		"shipped":              {all, "scorers: [risk, speed, preference]", shippedV1Rules},
		"home_bank scorer":     {all, "scorers: [risk, home_bank]", shippedV1Rules},
		"no preference":        {all, "scorers: [risk, speed]", []string{"bmw_enabled", "rail_capability", "amount_rail_limits", "rail_window", "route_drained", "breaker_open"}},
		"breaker before drain": {"filters: [bmw_enabled, breaker_open, route_drained]", "scorers: [preference]", []string{"bmw_enabled", "intrabank_preference", "breaker_open", "route_drained"}},
		"neither":              {"filters: [rail_capability, maintenance_window]", "scorers: [preference]", []string{"rail_capability", "intrabank_preference"}},
	} {
		y := strings.Replace(strings.Replace(v2,
			"filters: [bmw_enabled, rail_capability, amount_rail_limits, rail_window, maintenance_window, route_drained, breaker_open]", c.filters, 1),
			"scorers: [risk, speed, preference]", c.scorers, 1)
		y = strings.Replace(y, "weights: {risk: 0.5, speed: 0.3, preference: 0.2}", "weights: {"+firstScorer(c.scorers)+": 1}", 1)
		y = strings.Replace(y, "weights: {risk: 1}", "weights: {"+firstScorer(c.scorers)+": 1}", 1)
		ch, err := routing.ParseWith([]byte(y), routing.Deps{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := ch.Rules(); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func firstScorer(line string) string {
	s := strings.TrimSuffix(strings.TrimPrefix(line, "scorers: ["), "]")
	return strings.TrimSpace(strings.Split(s, ",")[0])
}

// In v1 mode a version 2 file's maintenance window doesn't drop a route
// (routing v1 had no such filter); in v2 mode it does. 29 Nov 2026 23:30 WIB
// is in bmw-a's Sunday window.
func TestV1ModeIgnoresV2OnlyFilters(t *testing.T) {
	at := sunNight()
	req := routing.Request{TransferID: "t", Amount: 1_000_000, Currency: "IDR", BankCode: "022", Now: at}
	v1, err := routing.ParseWith([]byte(v2), routing.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(v1.Route(context.Background(), req).Candidates); !strings.Contains(got, "bmw-a/BIFAST") {
		t.Fatalf("v1 mode dropped bmw-a in its maintenance window: %s", got)
	}
	v2c, err := routing.ParseMode([]byte(v2), routing.Deps{}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(v2c.Route(context.Background(), req).Candidates); strings.Contains(got, "bmw-a/") {
		t.Fatalf("v2 mode kept bmw-a in its maintenance window: %s", got)
	}
}

func sunNight() time.Time { return time.Date(2026, 11, 29, 23, 30, 0, 0, wib) }

// chainV2 is yaml's chain in v2 mode: what shadow mode (O2.3) will run.
func chainV2(t *testing.T, yaml string) *routing.Chain {
	t.Helper()
	c, err := routing.ParseMode([]byte(yaml), routing.Deps{}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// MOM's watcher runs routing v1 from a version 2 file, at start and on a
// reload from a version 1 file to the version 2 one (the deploy of O2.2):
// the chain changes version, not decisions.
func TestWatcherRunsV1FromV2File(t *testing.T) {
	shipped, err := os.ReadFile("../../../config/money-out/routing.yaml")
	if err != nil {
		t.Fatal(err)
	}
	e := newWatch(t, sample)
	before := route(e.w.Chain(), 1_000_000, "014", midweek)
	e.write(v2)
	e.w.Check(e.ctx)
	if !strings.Contains(e.logs.String(), `"reason":"reloaded"`) || e.w.Chain().Config().Version != 2 {
		t.Fatalf("v2 file not reloaded: %s", e.logs)
	}
	after := route(e.w.Chain(), 1_000_000, "014", midweek)
	if after.Version != 0 || names(after.Candidates) == "" || after.Candidates[0] != before.Candidates[0] {
		t.Fatalf("v1 file %s, v2 file in v1 mode %s (v%d)", names(before.Candidates), names(after.Candidates), after.Version)
	}
	e2 := newWatch(t, string(shipped))
	if got := e2.w.Chain().Rules(); !slices.Equal(got, shippedV1Rules) {
		t.Fatalf("watcher on the shipped file built %v", got)
	}
}

// Shadow mode (O2.3) reads both engines' chains of the same file from the
// watcher, and a reload replaces both together.
func TestWatcherChainForBothModes(t *testing.T) {
	e := newWatch(t, v2)
	if e.w.ChainFor(routing.ModeV1) != e.w.Chain() {
		t.Fatal("ChainFor(ModeV1) isn't Chain()")
	}
	req := routing.Request{TransferID: "t", Amount: 1_000_000, Currency: "IDR", BankCode: "022", Now: midweek}
	if v := e.w.ChainFor(routing.ModeV2).Route(context.Background(), req).Version; v != 2 {
		t.Fatalf("ChainFor(ModeV2) made a decision v%d", v)
	}
	before := e.w.ChainFor(routing.ModeV2).Version()
	e.write(strings.Replace(v2, "{name: bmw-c, rails: [BIFAST],", "{name: bmw-c, rails: [BIFAST], enabled: false,", 1))
	e.w.Check(e.ctx)
	v1c, v2c := e.w.ChainFor(routing.ModeV1), e.w.ChainFor(routing.ModeV2)
	if v2c.Version() == before || v1c.Version() != v2c.Version() {
		t.Fatalf("reload: v1 %s, v2 %s (was %s)", v1c.Version(), v2c.Version(), before)
	}
	if strings.Contains(names(v2c.Route(context.Background(), req).Candidates), "bmw-c") {
		t.Fatal("the reloaded v2 chain still routes to the disabled BMW")
	}
}

// Q5 in the engine v2: two routes with the same score are ordered by
// rail_order (BIFAST before RTOL) before the hash, which then only spreads
// equal routes on the same rail across bank middlewares. bmw-a's BIFAST and
// RTOL score the same (one bank, one declared SLA, no measurements).
func TestV2EqualScoresFollowRailOrder(t *testing.T) {
	y := strings.Replace(v2, "{name: bmw-c, rails: [BIFAST], declared_sla: {availability: 99.0, p95_final: 45s}}",
		"{name: bmw-c, rails: [BIFAST], enabled: false}", 1)
	y = strings.Replace(y, "{name: bmw-d, rails: [BIFAST, SKNBI, RTGS]}", "{name: bmw-d, rails: [BIFAST, SKNBI, RTGS], enabled: false}", 1)
	c := chainV2(t, y)
	for i := 0; i < 200; i++ {
		r := c.Route(context.Background(), routing.Request{TransferID: fmt.Sprintf("t-%d", i), Amount: 1_000_000, Currency: "IDR",
			BankCode: "022", Now: midweek})
		if got := names(r.Candidates); got != "bmw-a/BIFAST bmw-a/RTOL" {
			t.Fatalf("transfer %d: %s, want BIFAST before RTOL (rail_order)", i, got)
		}
	}
}

// O2.4: at a failover the chain runs again without the routes already
// tried; each is dropped first, as already_tried, and the rest are filtered
// and scored as at routing time.
func TestExcludeDropsTriedRoutes(t *testing.T) {
	c := chainV2(t, v2)
	req := routing.Request{TransferID: "t-1", Amount: 1_000_000, Currency: "IDR", BankCode: "022", Now: midweek}
	full := c.Route(context.Background(), req)
	req.Exclude = []routing.Candidate{full.Candidates[0]}
	got := c.Route(context.Background(), req)
	if want := names(full.Candidates[1:]); names(got.Candidates) != want {
		t.Fatalf("without the first route: %s, want %s", names(got.Candidates), want)
	}
	first := full.Candidates[0]
	if !slices.ContainsFunc(got.Decisions, func(d routing.Decision) bool {
		return d.BankMiddleware == first.BankMiddleware && d.Rail == first.Rail && d.Rule == "already_tried" && !d.Kept && d.Reason == "attempted"
	}) {
		t.Fatalf("no already_tried drop for %v in %+v", first, got.Decisions)
	}
	req.Exclude = full.Candidates
	if got := c.Route(context.Background(), req); len(got.Candidates) != 0 {
		t.Fatalf("every route tried, still %s", names(got.Candidates))
	}
}
