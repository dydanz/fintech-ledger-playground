package routing_test

import (
	"context"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/policy"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// v2p is the engine v2 test file with client_policy among its filters,
// after route_drained and before breaker_open (T§8.2), and RTGS's window.
var v2p = strings.Replace(strings.Replace(v2,
	"route_drained, breaker_open]", "route_drained, client_policy, breaker_open]", 1),
	"service_classes:", "windows:\n  RTGS: {open: \"06:30\", close: \"15:00\", weekdays_only: true}\nservice_classes:", 1)

type fakePolicies []policy.Policy

func (f fakePolicies) Match(r policy.Request, at time.Time) []policy.Policy {
	return policy.Match(f, r, at)
}

func policyChain(t *testing.T, ps fakePolicies, br openBreakers, h fakeHealth) *routing.Chain {
	t.Helper()
	c, err := routing.ParseMode([]byte(v2p), routing.Deps{Breakers: br, Health: h, Policies: ps}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func pol(id string, k policy.Kind, mode policy.Mode, bmws, rails []string) policy.Policy {
	p := policy.Policy{ID: id, ClientID: "payments", Kind: k, Mode: mode, BankMiddlewares: bmws, Rails: rails,
		ValidFrom: midweek.Add(-24 * time.Hour), ValidUntil: midweek.Add(24 * time.Hour), CreatedAt: midweek.Add(-24 * time.Hour)}
	if k == policy.Pin && mode == policy.Hard {
		p.OnUnavailable = policy.Defer
	}
	return p
}

func preq(amount int64, at time.Time) routing.Request {
	return routing.Request{TransferID: "01a2692c-2faa-75b7-918d-0777aa2db48a", Amount: amount, Currency: "IDR", BankCode: "022",
		Now: at, ClientID: "payments"}
}

// dropped is the reason client_policy gave for dropping the route, and the
// policies it recorded, or "" when it didn't drop it.
func dropped(r routing.Result, route string) (string, []string) {
	for _, d := range r.Decisions {
		if d.Rule == "client_policy" && !d.Kept && d.BankMiddleware+"/"+d.Rail == route {
			return d.Reason, d.Policies
		}
	}
	return "", nil
}

func routeScore(r routing.Result, route string) routing.CandidateScore {
	for _, s := range r.Scores {
		if s.BankMiddleware+"/"+s.Rail == route {
			return s
		}
	}
	return routing.CandidateScore{}
}

var allRoutes = []routing.Candidate{{BankMiddleware: "bmw-a", Rail: "BIFAST"}, {BankMiddleware: "bmw-a", Rail: "RTOL"},
	{BankMiddleware: "bmw-b", Rail: "INTRABANK"}, {BankMiddleware: "bmw-c", Rail: "BIFAST"}, {BankMiddleware: "bmw-d", Rail: "BIFAST"},
	{BankMiddleware: "bmw-d", Rail: "SKNBI"}, {BankMiddleware: "bmw-d", Rail: "RTGS"}}

// Review Focus 3, O4.2 Step 1: a hard pin is never violated. Over 10,000
// random transfers (amount, beneficiary bank, time, routes already tried)
// and route states (breakers, health, drains), with a random hard pin and
// sometimes an exclude, every route the chain returns is one the pin names
// and the exclude doesn't; the decision records the pin on each.
func TestHardPinNeverViolated(t *testing.T) {
	rng := rand.New(rand.NewPCG(4, 2))
	bmws := []string{"bmw-a", "bmw-b", "bmw-c", "bmw-d"}
	rails := []string{"INTRABANK", "BIFAST", "RTOL", "SKNBI", "RTGS"}
	states := []string{"healthy", "healthy", "degraded", "down"}
	subset := func(from []string) []string {
		var out []string
		for _, s := range from {
			if rng.IntN(3) == 0 {
				out = append(out, s)
			}
		}
		return out
	}
	var nonEmpty, empty int
	for i := range 10_000 {
		pin := pol("pin", policy.Pin, policy.Hard, subset(bmws), subset(rails))
		pin.ValidUntil = midweek.Add(8 * 24 * time.Hour) // live over the whole week of random times
		if len(pin.BankMiddlewares)+len(pin.Rails) == 0 {
			pin.BankMiddlewares = []string{bmws[rng.IntN(len(bmws))]}
		}
		ps := fakePolicies{pin}
		var exclude policy.Policy
		if rng.IntN(4) == 0 {
			exclude = pol("exclude", policy.Exclude, "", []string{bmws[rng.IntN(len(bmws))]}, nil)
			exclude.ValidUntil = pin.ValidUntil
			ps = append(ps, exclude)
		}
		br, h := openBreakers{}, fakeHealth{}
		for _, r := range allRoutes {
			key := r.BankMiddleware + "/" + r.Rail
			br[key] = rng.IntN(5) == 0
			h[key] = routing.RouteHealth{State: states[rng.IntN(len(states))], Drained: rng.IntN(8) == 0}
		}
		req := preq([]int64{1, 750_965, 49_999_999, 250_000_000, 250_000_001, 900_000_000}[rng.IntN(6)],
			midweek.Add(time.Duration(rng.IntN(7*24*60))*time.Minute))
		req.BankCode = []string{"014", "022", "008"}[rng.IntN(3)]
		if rng.IntN(3) == 0 {
			req.Exclude = []routing.Candidate{allRoutes[rng.IntN(len(allRoutes))]}
		}
		res := policyChain(t, ps, br, h).Route(context.Background(), req)
		if len(res.Candidates) == 0 {
			empty++
		} else {
			nonEmpty++
		}
		for _, c := range res.Candidates {
			if !pin.Names(c.BankMiddleware, c.Rail) || (exclude.ID != "" && exclude.Names(c.BankMiddleware, c.Rail)) {
				t.Fatalf("case %d: %s/%s returned; pin %v/%v, exclude %v; candidates %s", i, c.BankMiddleware, c.Rail,
					pin.BankMiddlewares, pin.Rails, exclude.BankMiddlewares, names(res.Candidates))
			}
			if s := routeScore(res, c.BankMiddleware+"/"+c.Rail); !slices.Contains(s.Policies, "pin") {
				t.Fatalf("case %d: %s/%s's score doesn't record the pin: %+v", i, c.BankMiddleware, c.Rail, s)
			}
		}
	}
	if nonEmpty < 1000 || empty < 1000 {
		t.Fatalf("the cases don't cover both outcomes: %d routed, %d without a route", nonEmpty, empty)
	}
	t.Logf("10,000 cases: %d routed, %d without a route", nonEmpty, empty)
}

// T§7.1: a soft pin uses other routes only when every pinned route is
// down: dropped by an earlier filter (drained, maintenance, window), its
// breaker open, or its health down. Degraded is not down.
func TestSoftPinFallsBackOnlyWhenDown(t *testing.T) {
	soft := fakePolicies{pol("soft", policy.Pin, policy.Soft, []string{"bmw-c"}, []string{"BIFAST"})}
	for _, tc := range []struct {
		name string
		br   openBreakers
		h    fakeHealth
		want string // the candidates, in order
	}{
		{"healthy", nil, nil, "bmw-c/BIFAST"},
		{"degraded is not down", nil, fakeHealth{"bmw-c/BIFAST": {State: "degraded"}}, "bmw-c/BIFAST"},
		{"breaker open", openBreakers{"bmw-c/BIFAST": true}, nil, "*"},
		{"health down", nil, fakeHealth{"bmw-c/BIFAST": {State: "down"}}, "*"},
		{"drained", nil, fakeHealth{"bmw-c/BIFAST": {State: "down", Drained: true}}, "*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := policyChain(t, soft, tc.br, tc.h).Route(context.Background(), preq(750_965, midweek))
			got := names(res.Candidates)
			if tc.want != "*" {
				if got != tc.want {
					t.Fatalf("candidates %s, want %s", got, tc.want)
				}
				if why, ids := dropped(res, "bmw-a/BIFAST"); why != "soft_pinned_elsewhere" || !slices.Equal(ids, []string{"soft"}) {
					t.Fatalf("bmw-a/BIFAST dropped %q by %v, want soft_pinned_elsewhere by soft", why, ids)
				}
				if s := routeScore(res, "bmw-c/BIFAST"); s.Components["preference"] != 1 || s.Reasons["preference"] != "soft_pin" ||
					!slices.Equal(s.Policies, []string{"soft"}) {
					t.Fatalf("bmw-c/BIFAST score %+v", s)
				}
				return
			}
			if !strings.Contains(got, "bmw-a/BIFAST") || !strings.Contains(got, "bmw-d/BIFAST") {
				t.Fatalf("candidates %s, want the other routes too", got)
			}
			if why, _ := dropped(res, "bmw-a/BIFAST"); why != "" {
				t.Fatalf("bmw-a/BIFAST dropped by client_policy (%s) though the pinned route is down", why)
			}
		})
	}
}

// T§7.1: policies never override the safety filters. A hard pin to a rail
// outside its window, to a route whose breaker is open, or to a drained
// route leaves no candidate: it's never used, and nothing else is.
func TestPinNeverBeatsSafetyFilters(t *testing.T) {
	sat := time.Date(2026, 11, 28, 10, 0, 0, 0, wib)
	satPin := pol("p", policy.Pin, policy.Hard, []string{"bmw-d"}, []string{"RTGS"}) // live on that Saturday
	satPin.ValidFrom, satPin.CreatedAt, satPin.ValidUntil = sat.Add(-time.Hour), sat.Add(-time.Hour), sat.Add(time.Hour)
	for _, tc := range []struct {
		name   string
		pin    policy.Policy
		amount int64
		at     time.Time
		br     openBreakers
		h      fakeHealth
		rule   string // the filter that drops the pinned route
	}{
		{"rail out of its window", satPin, 300_000_000, sat, nil, nil, "rail_window"},
		{"breaker open", pol("p", policy.Pin, policy.Hard, []string{"bmw-a"}, []string{"BIFAST"}), 750_965, midweek,
			openBreakers{"bmw-a/BIFAST": true}, nil, "breaker_open"},
		{"drained", pol("p", policy.Pin, policy.Hard, []string{"bmw-a"}, []string{"BIFAST"}), 750_965, midweek, nil,
			fakeHealth{"bmw-a/BIFAST": {State: "down", Drained: true}}, "route_drained"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := policyChain(t, fakePolicies{tc.pin}, tc.br, tc.h).Route(context.Background(), preq(tc.amount, tc.at))
			if len(res.Candidates) != 0 {
				t.Fatalf("candidates %s, want none", names(res.Candidates))
			}
			var by string
			for _, d := range res.Decisions {
				if d.BankMiddleware+"/"+d.Rail == tc.pin.BankMiddlewares[0]+"/"+tc.pin.Rails[0] && !d.Kept {
					by = d.Rule
				}
			}
			if by != tc.rule {
				t.Fatalf("the pinned route was dropped by %q, want %q", by, tc.rule)
			}
			if res.Pin == nil || res.Pin.Policy != tc.pin.ID {
				t.Fatalf("the pin wasn't applied: %+v", res.Pin)
			}
		})
	}
}

// An expired or not-yet-valid policy, another client's, a retired one, or
// one whose scope doesn't match the transfer changes nothing; a transfer
// without a client gets no policy.
func TestExpiredPolicyIgnored(t *testing.T) {
	base := policyChain(t, nil, nil, nil).Route(context.Background(), preq(750_965, midweek))
	for _, tc := range []struct {
		name   string
		change func(*policy.Policy, *routing.Request)
	}{
		{"expired", func(p *policy.Policy, _ *routing.Request) { p.ValidUntil = midweek }},
		{"not valid yet", func(p *policy.Policy, _ *routing.Request) { p.ValidFrom = midweek.Add(time.Minute) }},
		{"retired", func(p *policy.Policy, _ *routing.Request) { p.RetiredAt = midweek.Add(-time.Minute) }},
		{"another client", func(p *policy.Policy, _ *routing.Request) { p.ClientID = "refunds" }},
		{"no client on the transfer", func(_ *policy.Policy, r *routing.Request) { r.ClientID = "" }},
		{"another service class", func(p *policy.Policy, _ *routing.Request) { p.Match.ServiceClass = "high_value" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, req := pol("p", policy.Pin, policy.Hard, []string{"bmw-c"}, nil), preq(750_965, midweek)
			tc.change(&p, &req)
			res := policyChain(t, fakePolicies{p}, nil, nil).Route(context.Background(), req)
			if names(res.Candidates) != names(base.Candidates) {
				t.Fatalf("candidates %s, want %s as without a policy", names(res.Candidates), names(base.Candidates))
			}
			for _, d := range res.Decisions {
				if d.Rule == "client_policy" {
					t.Fatalf("client_policy decided %+v", d)
				}
			}
		})
	}
}

// T§7.1: exclude beats everything. An excluded route is dropped even when
// a pin or a prefer names it, with the exclude's id; a prefer puts its
// routes first by the preference component, and the decision records it.
func TestExcludeBeatsPinAndPreferOrders(t *testing.T) {
	ps := fakePolicies{
		pol("ex", policy.Exclude, "", []string{"bmw-a"}, nil),
		pol("soft", policy.Pin, policy.Soft, []string{"bmw-a", "bmw-d"}, []string{"BIFAST"}),
		pol("pref", policy.Prefer, "", []string{"bmw-d"}, nil),
	}
	res := policyChain(t, ps, nil, nil).Route(context.Background(), preq(750_965, midweek))
	if why, ids := dropped(res, "bmw-a/BIFAST"); why != "excluded" || !slices.Equal(ids, []string{"ex"}) {
		t.Fatalf("bmw-a/BIFAST dropped %q by %v, want excluded by ex", why, ids)
	}
	if names(res.Candidates) != "bmw-d/BIFAST" {
		t.Fatalf("candidates %s, want bmw-d/BIFAST (the soft pin's only route left)", names(res.Candidates))
	}
	if s := routeScore(res, "bmw-d/BIFAST"); !slices.Equal(s.Policies, []string{"soft", "pref"}) || s.Components["preference"] != 1 {
		t.Fatalf("bmw-d/BIFAST score %+v", s)
	}

	// A prefer alone orders by its weight (T§8.3): without it bmw-a/BIFAST
	// leads (declared p95 10 s against bmw-c's 45 s); with a prefer of
	// bmw-c, bmw-c leads and the others stay as fallbacks.
	if res := policyChain(t, nil, nil, nil).Route(context.Background(), preq(750_965, midweek)); names(res.Candidates[:1]) != "bmw-a/BIFAST" {
		t.Fatalf("without a policy: %s", names(res.Candidates))
	}
	res = policyChain(t, fakePolicies{pol("pref", policy.Prefer, "", []string{"bmw-c"}, nil)}, nil, nil).
		Route(context.Background(), preq(750_965, midweek))
	if len(res.Candidates) < 2 || res.Candidates[0] != (routing.Candidate{BankMiddleware: "bmw-c", Rail: "BIFAST"}) {
		t.Fatalf("candidates %s, want bmw-c/BIFAST first", names(res.Candidates))
	}
	if s := routeScore(res, "bmw-c/BIFAST"); s.Reasons["preference"] != "client_prefer" || !slices.Equal(s.Policies, []string{"pref"}) {
		t.Fatalf("bmw-c/BIFAST score %+v", s)
	}
	if s := routeScore(res, "bmw-a/BIFAST"); s.Components["preference"] != 0 || len(s.Policies) != 0 {
		t.Fatalf("bmw-a/BIFAST score %+v", s)
	}
}

// Policies are the engine v2's: routing v1 (MOM_ROUTING_MODE v1, and the
// acting engine in shadow mode) never runs client_policy, so its decisions
// stay those of the golden matrix.
func TestRoutingV1IgnoresPolicies(t *testing.T) {
	ps := fakePolicies{pol("p", policy.Pin, policy.Hard, []string{"bmw-c"}, nil)}
	v1, err := routing.ParseMode([]byte(v2p), routing.Deps{Policies: ps}, routing.ModeV1)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(v1.Rules(), "client_policy") {
		t.Fatalf("routing v1 runs %v", v1.Rules())
	}
	if res := v1.Route(context.Background(), preq(750_965, midweek)); names(res.Candidates) == "bmw-c/BIFAST" {
		t.Fatal("routing v1 applied the pin")
	}
}

// O4.3: a decision v2 under a hard pin records it, and with no route left
// says whether the transfer may wait (a pinned route was dropped by a filter
// that can change) and what it fails with otherwise.
func TestHardPinSaysWhetherToWait(t *testing.T) {
	sat := time.Date(2026, 11, 28, 10, 0, 0, 0, wib)
	failPin := pol("p", policy.Pin, policy.Hard, []string{"bmw-a"}, []string{"BIFAST"})
	failPin.OnUnavailable = policy.Fail
	satPin := pol("p", policy.Pin, policy.Hard, []string{"bmw-d"}, []string{"RTGS"})
	satPin.ValidFrom, satPin.CreatedAt, satPin.ValidUntil = sat.Add(-time.Hour), sat.Add(-time.Hour), sat.Add(time.Hour)
	for _, tc := range []struct {
		name   string
		pin    policy.Policy
		amount int64
		at     time.Time
		br     openBreakers
		h      fakeHealth
		want   *routing.Pin // nil: no pin recorded
		defers bool
	}{
		{"routes left: recorded, nothing to wait for", pol("p", policy.Pin, policy.Hard, []string{"bmw-a"}, nil), 750_965, midweek, nil, nil,
			&routing.Pin{Policy: "p", OnUnavailable: "defer"}, false},
		{"drained: may wait", pol("p", policy.Pin, policy.Hard, []string{"bmw-a"}, []string{"BIFAST"}), 750_965, midweek, nil,
			fakeHealth{"bmw-a/BIFAST": {State: "down", Drained: true}}, &routing.Pin{Policy: "p", OnUnavailable: "defer", Wait: true, Reason: "RAIL_UNAVAILABLE"}, true},
		{"breaker open: may wait", pol("p", policy.Pin, policy.Hard, []string{"bmw-a"}, []string{"BIFAST"}), 750_965, midweek,
			openBreakers{"bmw-a/BIFAST": true}, nil, &routing.Pin{Policy: "p", OnUnavailable: "defer", Wait: true, Reason: "RAIL_UNAVAILABLE"}, true},
		{"out of its window: may wait, a cut-off", satPin, 300_000_000, sat, nil, nil,
			&routing.Pin{Policy: "p", OnUnavailable: "defer", Wait: true, Reason: "CUTOFF"}, true},
		{"amount no pinned route takes: nothing to wait for", pol("p", policy.Pin, policy.Hard, []string{"bmw-c"}, nil), 300_000_000, midweek, nil, nil,
			&routing.Pin{Policy: "p", OnUnavailable: "defer", Reason: "RAIL_UNAVAILABLE"}, false},
		{"on_unavailable fail never defers", failPin, 750_965, midweek, openBreakers{"bmw-a/BIFAST": true}, nil,
			&routing.Pin{Policy: "p", OnUnavailable: "fail", Wait: true, Reason: "RAIL_UNAVAILABLE"}, false},
		{"a soft pin isn't one", pol("p", policy.Pin, policy.Soft, []string{"bmw-a"}, []string{"BIFAST"}), 750_965, midweek,
			openBreakers{"bmw-a/BIFAST": true}, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := policyChain(t, fakePolicies{tc.pin}, tc.br, tc.h).Route(context.Background(), preq(tc.amount, tc.at))
			switch {
			case (res.Pin == nil) != (tc.want == nil):
				t.Fatalf("pin %+v, want %+v", res.Pin, tc.want)
			case res.Pin != nil && *res.Pin != *tc.want:
				t.Fatalf("pin %+v, want %+v", *res.Pin, *tc.want)
			case res.Defers() != tc.defers:
				t.Fatalf("Defers() = %v, want %v (candidates %s)", res.Defers(), tc.defers, names(res.Candidates))
			}
		})
	}
	v1, err := routing.ParseMode([]byte(v2p), routing.Deps{Policies: fakePolicies{pol("p", policy.Pin, policy.Hard, []string{"bmw-a"}, nil)}}, routing.ModeV1)
	if err != nil {
		t.Fatal(err)
	}
	if res := v1.Route(context.Background(), preq(750_965, midweek)); res.Pin != nil {
		t.Fatalf("routing v1 recorded a pin: %+v", res.Pin)
	}
}

// hreq is preq with a one-off hint for bmw.
func hreq(amount int64, at time.Time, bmw string) routing.Request {
	r := preq(amount, at)
	r.Hint = bmw
	return r
}

// O4.4, T§7.3, Q8: a one-off hint is soft. It gives the hinted bank
// middleware's routes the preference component (reason hint), which moves
// them up by its weight; it never brings back a route a filter dropped (a
// drain, an open breaker, the client's exclude or hard pin), and the
// client's own policies come first. Routing v1 ignores it.
func TestHintIsSoft(t *testing.T) {
	ctx := context.Background()
	res := policyChain(t, nil, nil, nil).Route(ctx, hreq(750_965, midweek, "bmw-c"))
	if len(res.Candidates) < 2 || res.Candidates[0] != (routing.Candidate{BankMiddleware: "bmw-c", Rail: "BIFAST"}) {
		t.Fatalf("hinted: %s, want bmw-c/BIFAST first, the others kept", names(res.Candidates))
	}
	if s := routeScore(res, "bmw-c/BIFAST"); s.Components["preference"] != 1 || s.Reasons["preference"] != "hint" {
		t.Fatalf("bmw-c/BIFAST score %+v", s)
	}
	if s := routeScore(res, "bmw-a/BIFAST"); s.Components["preference"] != 0 {
		t.Fatalf("bmw-a/BIFAST score %+v", s)
	}
	for name, tc := range map[string]struct {
		ps fakePolicies
		br openBreakers
		h  fakeHealth
	}{
		"drained":            {h: fakeHealth{"bmw-c/BIFAST": {State: "down", Drained: true}}},
		"breaker open":       {br: openBreakers{"bmw-c/BIFAST": true}},
		"excluded":           {ps: fakePolicies{pol("ex", policy.Exclude, "", []string{"bmw-c"}, nil)}},
		"hard pin elsewhere": {ps: fakePolicies{pol("pin", policy.Pin, policy.Hard, []string{"bmw-d"}, nil)}},
	} {
		res := policyChain(t, tc.ps, tc.br, tc.h).Route(ctx, hreq(750_965, midweek, "bmw-c"))
		if len(res.Candidates) == 0 || strings.Contains(names(res.Candidates), "bmw-c/") {
			t.Fatalf("%s: candidates %s, want routes and never bmw-c", name, names(res.Candidates))
		}
	}
	// The client's prefer is its preference reason, before the hint.
	res = policyChain(t, fakePolicies{pol("pref", policy.Prefer, "", []string{"bmw-c"}, nil)}, nil, nil).Route(ctx, hreq(750_965, midweek, "bmw-c"))
	if s := routeScore(res, "bmw-c/BIFAST"); s.Reasons["preference"] != "client_prefer" {
		t.Fatalf("with a prefer: %+v", s)
	}
	v1, err := routing.ParseMode([]byte(v2p), routing.Deps{}, routing.ModeV1)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := v1.Route(ctx, preq(750_965, midweek)), v1.Route(ctx, hreq(750_965, midweek, "bmw-c")); names(a.Candidates) != names(b.Candidates) {
		t.Fatalf("routing v1 moved for a hint: %s, then %s", names(a.Candidates), names(b.Candidates))
	}
}
