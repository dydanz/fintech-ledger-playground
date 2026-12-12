package routing_test

import (
	"context"
	"sort"
	"strings"
	"testing"

	"fintech-ledger-playground/internal/moneyout/routing"
)

// v2g is the engine v2 test file with health_gate last among its filters,
// as the shipped file has it (O5.1).
var v2g = strings.Replace(v2p, "client_policy, breaker_open]", "client_policy, breaker_open, health_gate]", 1)

func gateChain(t *testing.T, h fakeHealth) *routing.Chain {
	t.Helper()
	c, err := routing.ParseMode([]byte(v2g), routing.Deps{Health: h}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// gated is each route health_gate dropped, with its reason, sorted.
func gated(r routing.Result) string {
	var out []string
	for _, d := range r.Decisions {
		if d.Rule == routing.RuleHealthGate && !d.Kept {
			out = append(out, d.BankMiddleware+"/"+d.Rail+":"+d.Reason)
		}
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

// O5.1, T§5.3, §6.2, §8.2: health_gate drops a degraded route while a
// healthy one remains, a down one (the bank's signal) while one that isn't
// down remains, and a route over the class's max_risk while one under it
// remains. It never drops the last routes: being late on a degraded route
// beats failing on none.
func TestGateKeepsLastRoute(t *testing.T) {
	ctx := context.Background()
	degraded := routing.RouteHealth{State: "degraded"}
	down := routing.RouteHealth{State: "down"}
	risky := routing.RouteHealth{State: "healthy", Calls: 100, Bad: 20} // risk ≈ 0.13 > instant's 0.05
	for name, tc := range map[string]struct {
		h          fakeHealth
		kept, gone string
	}{
		"all healthy":      {h: fakeHealth{}, kept: "bmw-a/BIFAST bmw-a/RTOL bmw-c/BIFAST bmw-d/BIFAST"},
		"one degraded":     {h: fakeHealth{"bmw-a/BIFAST": degraded}, gone: "bmw-a/BIFAST:degraded"},
		"one healthy left": {h: fakeHealth{"bmw-a/BIFAST": degraded, "bmw-a/RTOL": degraded, "bmw-c/BIFAST": degraded}, kept: "bmw-d/BIFAST"},
		"all degraded":     {h: fakeHealth{"bmw-a/BIFAST": degraded, "bmw-a/RTOL": degraded, "bmw-c/BIFAST": degraded, "bmw-d/BIFAST": degraded}},
		"down before degraded": {h: fakeHealth{"bmw-a/BIFAST": degraded, "bmw-a/RTOL": degraded, "bmw-c/BIFAST": down, "bmw-d/BIFAST": degraded},
			gone: "bmw-c/BIFAST:down"},
		"all down":    {h: fakeHealth{"bmw-a/BIFAST": down, "bmw-a/RTOL": down, "bmw-c/BIFAST": down, "bmw-d/BIFAST": down}},
		"one risky":   {h: fakeHealth{"bmw-c/BIFAST": risky}, gone: "bmw-c/BIFAST:above_max_risk"},
		"all risky":   {h: fakeHealth{"bmw-a/BIFAST": risky, "bmw-a/RTOL": risky, "bmw-c/BIFAST": risky, "bmw-d/BIFAST": risky}},
		"state first": {h: fakeHealth{"bmw-a/BIFAST": degraded, "bmw-a/RTOL": degraded, "bmw-c/BIFAST": degraded, "bmw-d/BIFAST": risky}, kept: "bmw-d/BIFAST"},
	} {
		res := gateChain(t, tc.h).Route(ctx, preq(750_965, midweek))
		if len(res.Candidates) == 0 {
			t.Fatalf("%s: no route left: %+v", name, res.Decisions)
		}
		got := names(res.Candidates)
		if tc.kept != "" && sortedNames(got) != tc.kept {
			t.Errorf("%s: kept %s, want %s", name, got, tc.kept)
		}
		if tc.kept == "" && len(res.Candidates) < 3 {
			t.Errorf("%s: kept only %s", name, got)
		}
		if g := gated(res); tc.gone != "" && g != tc.gone {
			t.Errorf("%s: health_gate dropped %q, want %q", name, g, tc.gone)
		}
		if strings.HasPrefix(name, "all ") && gated(res) != "" {
			t.Errorf("%s: health_gate dropped %q, want nothing (the last routes stay)", name, gated(res))
		}
	}
}

func sortedNames(s string) string {
	f := strings.Fields(s)
	sort.Strings(f)
	return strings.Join(f, " ")
}
