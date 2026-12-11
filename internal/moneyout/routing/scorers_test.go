package routing

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"
)

// Three bank middlewares that differ in nothing: every scorer gives them
// the same components.
const equalRoutes = `
version: 1
currency: IDR
rail_order: [BIFAST]
bank_middlewares:
  - {name: bmw-x, rails: [BIFAST]}
  - {name: bmw-y, rails: [BIFAST]}
  - {name: bmw-z, rails: [BIFAST]}
rules: [bmw_enabled, rail_capability]
`

type fixedScorer struct {
	name  string
	comps map[string]Component // by bank middleware; missing: 0.5
}

func (f fixedScorer) Name() string { return f.name }
func (f fixedScorer) Score(_ context.Context, _ Request, c Candidate) (Component, string) {
	if v, ok := f.comps[c.BankMiddleware]; ok {
		return v, "fixed"
	}
	return 0.5, ""
}

// v2Chain is the chain of yaml making decisions v2 with the given scorers.
// routing.yaml version 2 arrives in O2.2; until then only tests build one.
func v2Chain(t *testing.T, yaml string, ws ...weighted) *Chain {
	t.Helper()
	c, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	c.v2, c.scorers = true, ws
	return c
}

func firstOf(c *Chain, id string) (Result, string) {
	r := c.Route(context.Background(), Request{TransferID: id, Amount: 1_000_000, Currency: "IDR", BankCode: "022",
		Now: time.Date(2026, 11, 25, 10, 0, 0, 0, wib)})
	if len(r.Candidates) == 0 {
		return r, ""
	}
	return r, r.Candidates[0].BankMiddleware
}

// T§8.3: equal routes are ordered by a hash of (transfer, route): the same
// transfer always orders the same way, and 10,000 transfers spread within
// ±3 % of an even share across three equal routes.
func TestTieBreakStableAndSpread(t *testing.T) {
	c := v2Chain(t, equalRoutes, weighted{fixedScorer{name: "flat"}, 1})
	const n = 10_000
	first := map[string]int{}
	for i := range n {
		id := fmt.Sprintf("0193b8c4-0000-7000-8000-%012d", i)
		r, got := firstOf(c, id)
		first[got]++
		for range 3 {
			if again := c.Route(context.Background(), Request{TransferID: id, Amount: 1_000_000, Currency: "IDR",
				BankCode: "022", Now: r.RoutedAt}); fmt.Sprint(again.Candidates) != fmt.Sprint(r.Candidates) {
				t.Fatalf("%s ordered %v, then %v", id, r.Candidates, again.Candidates)
			}
		}
	}
	want := float64(n) / 3
	for _, b := range []string{"bmw-x", "bmw-y", "bmw-z"} {
		if got := float64(first[b]); math.Abs(got-want) > 0.03*want {
			t.Errorf("%s first for %d of %d transfers, want %.0f ± 3 %%", b, first[b], n, want)
		}
	}
	t.Logf("first candidate: %v", first)

	r, _ := firstOf(c, "any")
	if r.Version != 2 || len(r.Scores) != 3 {
		t.Fatalf("decision v2: version %d, %d scores", r.Version, len(r.Scores))
	}
	for i, s := range r.Scores {
		if s.BankMiddleware != r.Candidates[i].BankMiddleware || s.Score != 0.5 || s.Components["flat"] != 0.5 || s.Weights["flat"] != 1 {
			t.Fatalf("score %d = %+v, candidates %v", i, s, r.Candidates)
		}
	}
}

// A component outside [0, 1], or NaN, counts as 0 with the reason
// score_out_of_range: a scorer's bug must not push a route to the front.
func TestScorerOutOfRangeRefused(t *testing.T) {
	c := v2Chain(t, equalRoutes, weighted{fixedScorer{name: "buggy", comps: map[string]Component{
		"bmw-x": 0.2, "bmw-y": 1.5, "bmw-z": Component(math.NaN()),
	}}, 1})
	r, got := firstOf(c, "t-1")
	if got != "bmw-x" {
		t.Fatalf("first = %s, want bmw-x (the only valid component): %+v", got, r.Scores)
	}
	for _, s := range r.Scores {
		switch s.BankMiddleware {
		case "bmw-x":
			if s.Score != 0.2 || s.Reasons["buggy"] != "fixed" {
				t.Fatalf("bmw-x: %+v", s)
			}
		default:
			if s.Score != 0 || s.Components["buggy"] != 0 || s.Reasons["buggy"] != ReasonScoreOutOfRange {
				t.Fatalf("%s: %+v", s.BankMiddleware, s)
			}
		}
	}
	neg := v2Chain(t, equalRoutes, weighted{fixedScorer{name: "neg", comps: map[string]Component{"bmw-x": -0.1}}, 1})
	if r, got := firstOf(neg, "t-2"); got == "bmw-x" || r.Scores[2].BankMiddleware != "bmw-x" || r.Scores[2].Reasons["neg"] != ReasonScoreOutOfRange {
		t.Fatalf("negative component: first %s, %+v", got, r.Scores)
	}
}

// Under a version 1 config the decision stays v1: no version, no scores,
// so stored decisions and their JSON don't change (plan O2.1).
func TestV1ConfigMakesV1Decision(t *testing.T) {
	c, err := Parse([]byte(equalRoutes))
	if err != nil {
		t.Fatal(err)
	}
	r, got := firstOf(c, "t-1")
	if r.Version != 0 || r.Scores != nil || r.SnapshotAt != nil || got != "bmw-x" {
		t.Fatalf("v1 decision: version %d, scores %v, first %s", r.Version, r.Scores, got)
	}
}

// A scorer and a filter can't share a name.
func TestScorerNameClash(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("no panic for a scorer named like a filter")
		}
	}()
	RegisterScorer("bmw_enabled", func(*Config, Deps) (Scorer, error) { return fixedScorer{name: "bmw_enabled"}, nil })
}
