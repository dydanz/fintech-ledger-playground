package routing_test

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// v2dist is the engine v2 test file with a distribution section (O5.6,
// T§9.6) and client policies.
func v2dist(dist string) string {
	return strings.Replace(v2p, "filters:", "distribution: "+dist+"\nfilters:", 1)
}

func distChain(t *testing.T, dist string, h routing.HealthView, ps fakePolicies) *routing.Chain {
	t.Helper()
	c, err := routing.ParseMode([]byte(v2dist(dist)), routing.Deps{Health: h, Policies: ps}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// slidingHealth is a health view whose calls are the first routes of the
// last n decisions: what the snapshot's window shows of the traffic the
// chain itself sent.
type slidingHealth struct {
	n    int
	last []string
	fakeHealth
}

func (s *slidingHealth) RouteHealth(b, r string, target time.Duration) routing.RouteHealth {
	h := s.fakeHealth.RouteHealth(b, r, target)
	for _, k := range s.last {
		if k == b+"/"+r {
			h.Calls++
		}
	}
	return h
}

func (s *slidingHealth) sent(route string) {
	s.last = append(s.last, route)
	if len(s.last) > s.n {
		s.last = s.last[1:]
	}
}

func distReq(i int) routing.Request {
	r := preq(1_000_000, midweek)
	r.TransferID = fmt.Sprintf("0193b0c4-%04x-7a00-8000-%012x", i%65536, i)
	r.ClientID = ""
	return r
}

// Review Focus 4 (herding): all routes healthy and one clearly best. Over
// 1,000 transfers, routed one after another against a window of the last
// 200, the best settles at max_share of the window's transfers once
// min_calls is reached (within 2 points: the share it reads lags the
// share it makes; no window over 0.76), and the others keep getting some.
func TestMaxShareHolds(t *testing.T) {
	ctx := context.Background()
	h := &slidingHealth{n: 200}
	c := distChain(t, "{max_share: 0.7, exploration: 0.02}", h, nil)
	got := map[string]int{}
	peak := 0.0
	for i := range 1000 {
		res := c.Route(ctx, distReq(i))
		first := res.Candidates[0].BankMiddleware + "/" + res.Candidates[0].Rail
		if i < 20 && distributed(res) == routing.ReasonMaxShare { // under health.min_calls: too few calls to judge a share
			t.Fatalf("transfer %d moved by max_share with %d calls in the window, under min_calls 20", i, len(h.last))
		}
		h.sent(first)
		if i >= 200 {
			got[first]++
			share := 0
			for _, k := range h.last {
				if k == "bmw-a/BIFAST" {
					share++
				}
			}
			f := float64(share) / float64(len(h.last))
			peak = max(peak, f)
			if f > 0.76 {
				t.Fatalf("transfer %d: bmw-a/BIFAST has %.2f of the window, over max_share 0.7", i, f)
			}
		}
	}
	t.Logf("first routes of transfers 200-999: %v; bmw-a/BIFAST's highest window share %.3f", got, peak)
	if f := float64(got["bmw-a/BIFAST"]) / 800; f > 0.72 || f < 0.6 {
		t.Fatalf("bmw-a/BIFAST took %.3f of the last 800, want about max_share 0.7: %v", f, got)
	}
	for _, r := range []string{"bmw-a/RTOL", "bmw-c/BIFAST", "bmw-d/BIFAST"} {
		if got[r] == 0 {
			t.Fatalf("%s got no transfer: %v", r, got)
		}
	}
	// Without the section, the best takes them all (the order alone).
	plain := policyChain(t, nil, nil, fakeHealth{})
	for i := range 200 {
		if first := names(plain.Route(ctx, distReq(i)).Candidates[:1]); first != "bmw-a/BIFAST" {
			t.Fatalf("no distribution: transfer %d went to %s", i, first)
		}
	}
}

// T§9.6: exploration sends a share of transfers to a healthy route that
// isn't first, never to a degraded or down one, and never when a client
// policy or a routing hint applies to the transfer.
func TestExplorationNeverToDegradedOrAgainstPolicy(t *testing.T) {
	ctx := context.Background()
	h := fakeHealth{"bmw-c/BIFAST": {State: "degraded"}, "bmw-d/BIFAST": {State: "down"}}
	c := distChain(t, "{exploration: 0.5}", h, nil)
	got := map[string]int{}
	for i := range 1000 {
		res := c.Route(ctx, distReq(i))
		first := names(res.Candidates[:1])
		got[first]++
		if first != "bmw-a/BIFAST" && !hasDecision(res, "bmw-a", "RTOL", routing.RuleDistribution, true, routing.ReasonExploration) {
			t.Fatalf("transfer %d: %s first without an exploration decision: %+v", i, first, res.Decisions)
		}
	}
	if got["bmw-c/BIFAST"] > 0 || got["bmw-d/BIFAST"] > 0 {
		t.Fatalf("explored to a degraded or down route: %v", got)
	}
	t.Logf("first routes with exploration 0.5: %v", got)
	if f := float64(got["bmw-a/RTOL"]) / 1000; math.Abs(f-0.5) > 0.05 {
		t.Fatalf("explored %.3f of transfers, want about 0.5: %v", f, got)
	}

	// A client's soft pin, prefer or exclude: no exploration, no share limit.
	for _, p := range []policy.Policy{
		pol("soft", policy.Pin, policy.Soft, []string{"bmw-a"}, []string{"BIFAST"}),
		pol("prefer", policy.Prefer, "", []string{"bmw-a"}, nil),
		pol("exclude", policy.Exclude, "", []string{"bmw-d"}, nil),
	} {
		c := distChain(t, "{exploration: 0.5, max_share: 0.1}", &slidingHealth{n: 100}, fakePolicies{p})
		for i := range 300 {
			req := distReq(i)
			req.ClientID = "payments"
			res := c.Route(ctx, req)
			if first := names(res.Candidates[:1]); first != "bmw-a/BIFAST" {
				t.Fatalf("policy %s: transfer %d went to %s: %+v", p.ID, i, first, res.Decisions)
			}
		}
	}
	// A routing hint, and a failover: the same.
	c = distChain(t, "{exploration: 0.5}", fakeHealth{}, nil)
	for i := range 300 {
		req := distReq(i)
		req.Hint = "bmw-a"
		if first := names(c.Route(ctx, req).Candidates[:1]); first != "bmw-a/BIFAST" {
			t.Fatalf("hint: transfer %d went to %s", i, first)
		}
		req = distReq(i)
		req.Exclude = []routing.Candidate{{BankMiddleware: "bmw-d", Rail: "BIFAST"}}
		if first := names(c.Route(ctx, req).Candidates[:1]); first != "bmw-a/BIFAST" {
			t.Fatalf("failover: transfer %d went to %s", i, first)
		}
	}
	// The same transfer always draws the same (replayable).
	a, b := c.Route(ctx, distReq(7)), c.Route(ctx, distReq(7))
	if names(a.Candidates) != names(b.Candidates) {
		t.Fatalf("not replayable: %s then %s", names(a.Candidates), names(b.Candidates))
	}
}

// T§9.6: a route back from degraded or down keeps a rising share of the
// transfers it would be first for, one step per health window (5 %, 25 %,
// 50 %, then all); a route that never left healthy isn't ramped.
func TestRecoveryRamp(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		h         routing.RouteHealth
		want      float64
		recovered bool
	}{
		{"just recovered", routing.RouteHealth{State: "healthy", Recovered: true, Since: midweek.Add(-time.Minute)}, 0.05, true},
		{"one window", routing.RouteHealth{State: "healthy", Recovered: true, Since: midweek.Add(-6 * time.Minute)}, 0.25, true},
		{"two windows", routing.RouteHealth{State: "healthy", Recovered: true, Since: midweek.Add(-11 * time.Minute)}, 0.5, true},
		{"ramp over", routing.RouteHealth{State: "healthy", Recovered: true, Since: midweek.Add(-16 * time.Minute)}, 1, false},
		{"never left", routing.RouteHealth{State: "healthy", Since: midweek.Add(-time.Minute)}, 1, false},
	} {
		c := distChain(t, "{recovery_ramp: [0.05, 0.25, 0.5]}", fakeHealth{"bmw-a/BIFAST": tc.h}, nil)
		kept := 0
		const n = 2000
		for i := range n {
			res := c.Route(ctx, distReq(i))
			if first := names(res.Candidates[:1]); first == "bmw-a/BIFAST" {
				kept++
			} else if !hasDecision(res, "bmw-a", "BIFAST", routing.RuleDistribution, true, routing.ReasonRecoveryRamp) || first != "bmw-a/RTOL" {
				t.Fatalf("%s: transfer %d went to %s without a ramp decision on bmw-a/BIFAST: %+v", tc.name, i, first, res.Decisions)
			} else if names(res.Candidates[1:2]) != "bmw-a/BIFAST" {
				t.Fatalf("%s: the ramped route isn't second: %s", tc.name, names(res.Candidates))
			}
		}
		t.Logf("%s: bmw-a/BIFAST first for %d of %d", tc.name, kept, n)
		if f := float64(kept) / n; math.Abs(f-tc.want) > 0.03 {
			t.Errorf("%s: bmw-a/BIFAST stayed first for %.3f, want %.2f", tc.name, f, tc.want)
		}
	}
}

// T§9.6 (O5.6): the distribution section is validated with the file.
func TestDistributionValidation(t *testing.T) {
	for name, tc := range map[string]struct{ dist, want string }{
		"max_share":   {"{max_share: 1.5}", "max_share must be in [0, 1]"},
		"exploration": {"{exploration: 0.6}", "exploration must be in [0, 0.5]"},
		"ramp order":  {"{recovery_ramp: [0.5, 0.25]}", "recovery_ramp steps must be in (0, 1) and increasing"},
		"ramp one":    {"{recovery_ramp: [0.5, 1]}", "recovery_ramp steps must be in (0, 1) and increasing"},
		"unknown key": {"{share: 0.7}", "field share not found"},
	} {
		if _, err := routing.Parse([]byte(v2dist(tc.dist))); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	if _, err := routing.Parse([]byte(v2dist("{max_share: 0.7, exploration: 0.02, recovery_ramp: [0.05, 0.25, 0.5]}"))); err != nil {
		t.Fatalf("valid: %v", err)
	}
}

// distributed is the reason the distribution step gave on the decision, or "".
func distributed(r routing.Result) string {
	for _, d := range r.Decisions {
		if d.Rule == routing.RuleDistribution {
			return d.Reason
		}
	}
	return ""
}
