package routing_test

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// v2s is the engine v2 test file with health_gate and sla_feasible last
// among its filters, as the shipped file has them (O5.2).
var v2s = strings.Replace(v2p, "client_policy, breaker_open]", "client_policy, breaker_open, health_gate, sla_feasible]", 1)

func slaChain(t *testing.T, h fakeHealth, ps fakePolicies, br openBreakers) *routing.Chain {
	t.Helper()
	c, err := routing.ParseMode([]byte(v2s), routing.Deps{Health: h, Policies: ps, Breakers: br}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// late is each route sla_feasible dropped, with its reason, sorted.
func late(r routing.Result) string {
	var out []string
	for _, d := range r.Decisions {
		if d.Rule == routing.RuleSLAFeasible && !d.Kept {
			out = append(out, d.BankMiddleware+"/"+d.Rail+":"+d.Reason)
		}
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

// O5.2, T§8.2, §9.2: sla_feasible drops a route whose expected time to
// final (measured p95 once it has min_calls finals, else the bank's
// declared p95_final) ends after the transfer's deadline, while a route
// that fits remains. A route whose time isn't known fits; with no deadline,
// or when no route fits, it drops nothing: late beats no route.
//
// In the test file bmw-a declares 10 s, bmw-c 45 s, bmw-d nothing.
func TestSLAFeasibleKeepsLastRoute(t *testing.T) {
	ctx := context.Background()
	slow := routing.RouteHealth{State: "healthy", Calls: 40, Finals: 40, FinalP95: 2 * time.Minute}
	fast := routing.RouteHealth{State: "healthy", Calls: 40, Finals: 40, FinalP95: 5 * time.Second}
	few := routing.RouteHealth{State: "healthy", Calls: 5, Finals: 5, FinalP95: 2 * time.Minute} // under min_calls: declared
	for name, tc := range map[string]struct {
		left time.Duration // until the deadline; 0: none
		h    fakeHealth
		gone string
		all  bool // every route kept
	}{
		"no deadline":                     {h: fakeHealth{"bmw-a/BIFAST": slow}, all: true},
		"plenty of time":                  {left: time.Hour, all: true},
		"c's declared 45s is too slow":    {left: 30 * time.Second, gone: "bmw-c/BIFAST:past_deadline"},
		"measured beats declared":         {left: 30 * time.Second, h: fakeHealth{"bmw-c/BIFAST": fast, "bmw-a/BIFAST": slow}, gone: "bmw-a/BIFAST:past_deadline"},
		"too few finals: declared stands": {left: 30 * time.Second, h: fakeHealth{"bmw-a/BIFAST": few}, gone: "bmw-c/BIFAST:past_deadline"},
		"none fits: all stay": {left: 5 * time.Second, h: fakeHealth{"bmw-d/BIFAST": slow},
			all: true},
		"unknown time fits": {left: 5 * time.Second, gone: "bmw-a/BIFAST:past_deadline bmw-a/RTOL:past_deadline bmw-c/BIFAST:past_deadline"},
	} {
		req := preq(750_965, midweek)
		if tc.left > 0 {
			req.Deadline = midweek.Add(tc.left)
		}
		res := slaChain(t, tc.h, nil, nil).Route(ctx, req)
		if len(res.Candidates) == 0 {
			t.Fatalf("%s: no route left: %+v", name, res.Decisions)
		}
		if g := late(res); g != tc.gone {
			t.Errorf("%s: sla_feasible dropped %q, want %q (kept %s)", name, g, tc.gone, names(res.Candidates))
		}
		if tc.all && len(res.Candidates) != 4 {
			t.Errorf("%s: kept %s, want all four", name, names(res.Candidates))
		}
	}
	v1, err := routing.ParseMode([]byte(v2s), routing.Deps{}, routing.ModeV1)
	if err != nil {
		t.Fatal(err)
	}
	req := preq(750_965, midweek)
	req.Deadline = midweek.Add(30 * time.Second)
	if res := v1.Route(ctx, req); late(res) != "" {
		t.Fatalf("routing v1 ran sla_feasible: %s", late(res))
	}
}

// O5.2: a hard pin whose routes are unusable for now waits only while a
// pinned route could still finish by the deadline once back; otherwise the
// decision says NoTime and the transfer doesn't wait.
func TestHardPinDoesntWaitPastDeadline(t *testing.T) {
	pin := pol("p", policy.Pin, policy.Hard, []string{"bmw-c"}, []string{"BIFAST"}) // bmw-c declares 45s
	br := openBreakers{"bmw-c/BIFAST": true}
	for _, tc := range []struct {
		name   string
		left   time.Duration
		defers bool
	}{
		{"time enough", 10 * time.Minute, true},
		{"too late", 30 * time.Second, false},
		{"no deadline", 0, true},
	} {
		req := preq(750_965, midweek)
		if tc.left > 0 {
			req.Deadline = midweek.Add(tc.left)
		}
		res := slaChain(t, nil, fakePolicies{pin}, br).Route(context.Background(), req)
		if res.Pin == nil {
			t.Fatalf("%s: no pin", tc.name)
		}
		if res.Defers() != tc.defers || res.Pin.NoTime == tc.defers || res.Pin.Reason != "RAIL_UNAVAILABLE" {
			t.Errorf("%s: pin %+v, Defers %v; want Defers %v, NoTime %v", tc.name, *res.Pin, res.Defers(), tc.defers, !tc.defers)
		}
	}
}

// The dispatcher's time budget asks the chain whether a route fits (O5.2).
func TestChainFits(t *testing.T) {
	c := slaChain(t, nil, nil, nil)
	req := preq(750_965, midweek)
	req.Deadline = midweek.Add(30 * time.Second)
	for route, want := range map[routing.Candidate]bool{
		{BankMiddleware: "bmw-a", Rail: "BIFAST"}: true,  // declared 10s
		{BankMiddleware: "bmw-c", Rail: "BIFAST"}: false, // declared 45s
		{BankMiddleware: "bmw-d", Rail: "BIFAST"}: true,  // unknown
	} {
		if got := c.Fits(req, route); got != want {
			t.Errorf("Fits(%v) = %v, want %v", route, got, want)
		}
	}
	req.Deadline = time.Time{}
	if !c.Fits(req, routing.Candidate{BankMiddleware: "bmw-c", Rail: "BIFAST"}) {
		t.Error("no deadline: every route fits")
	}
}
