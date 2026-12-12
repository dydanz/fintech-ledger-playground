package service

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// ReplayInput is one `routing simulate --replay` run (orchestrator O2.5).
type ReplayInput struct {
	Live, Candidate []byte        // routing.yaml files
	Mode            routing.Mode  // which engine decides
	Day             time.Time     // the WIB business date whose routed transfers are replayed
	Window          time.Duration // MOM_HEALTH_WINDOW: the route health window
}

// ReplayReport counts how a candidate config would have changed a day's
// first routes.
type ReplayReport struct {
	Day              string         `json:"day"`
	Engine           string         `json:"engine"` // v1 or v2
	LiveVersion      string         `json:"live_version"`
	CandidateVersion string         `json:"candidate_version"`
	Transfers        int            `json:"transfers"`
	Changed          int            `json:"changed"`
	Changes          map[string]int `json:"changes"`         // "<live first> → <candidate first>"
	LiveFirst        map[string]int `json:"live_first"`      // first route → transfers
	CandidateFirst   map[string]int `json:"candidate_first"` // first route → transfers
	// Expected cost of the first routes (orchestrator O3.1), engine v2 only:
	// summed over the transfers whose first route is priced under both
	// configs (Priced of them), in routing.yaml's currency's minor units.
	Priced                int   `json:"priced"`
	LiveExpectedCost      int64 `json:"live_expected_cost"`
	CandidateExpectedCost int64 `json:"candidate_expected_cost"`
}

// noRoute names an empty decision in a report.
const noRoute = "none"

// pastHealth is the HealthView both chains read during a replay; it is
// switched to each transfer's moment before that transfer is routed.
type pastHealth struct{ v health.PastView }

func (p *pastHealth) RouteHealth(bmw, rail string, target time.Duration) routing.RouteHealth {
	return p.v.RouteHealth(bmw, rail, target)
}
func (p *pastHealth) SnapshotAt() time.Time { return p.v.SnapshotAt() }
func (p *pastHealth) MonthCount(bmw, rail string, at time.Time) int64 {
	return p.v.MonthCount(bmw, rail, at)
}
func (p *pastHealth) DayUsage(bmw, rail string, at time.Time) (int64, int64) {
	return p.v.DayUsage(bmw, rail, at)
}

// Replay routes a day's routed transfers again, through the live and the
// candidate config, each transfer at its own routing time, with the route
// health of that minute (route_stats) and the drains its stored decisions
// recorded, and counts the first routes that change. It reads only: nothing
// is routed or written. A config that doesn't parse or validate is an
// error with every problem.
func Replay(ctx context.Context, store *repository.Store, in ReplayInput) (ReplayReport, error) {
	past := &pastHealth{}
	deps := routing.Deps{Health: past, Usage: past}
	live, err := routing.ParseMode(in.Live, deps, in.Mode)
	if err != nil {
		return ReplayReport{}, fmt.Errorf("live config: %w", err)
	}
	cand, err := routing.ParseMode(in.Candidate, deps, in.Mode)
	if err != nil {
		return ReplayReport{}, fmt.Errorf("candidate config: %w", err)
	}
	th := health.DefaultThresholds
	if in.Window > 0 {
		th.Window = in.Window
	}
	hist := health.NewHistory(store, health.ThresholdsFrom(th, live.Config().Health))
	d := in.Day.In(WIB)
	from := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, WIB)
	transfers, err := store.ListRoutedBetween(ctx, from, from.AddDate(0, 0, 1))
	if err != nil {
		return ReplayReport{}, err
	}
	engine := "v1"
	if in.Mode == routing.ModeV2 {
		engine = "v2"
	}
	rep := ReplayReport{Day: from.Format(time.DateOnly), Engine: engine, LiveVersion: live.Version(), CandidateVersion: cand.Version(),
		Changes: map[string]int{}, LiveFirst: map[string]int{}, CandidateFirst: map[string]int{}}
	for _, t := range transfers {
		var stored routing.Result
		_ = json.Unmarshal(t.Routing, &stored)
		at := stored.RoutedAt
		if at.IsZero() {
			at = t.CreatedAt
		}
		v, err := hist.At(ctx, at)
		if err != nil {
			return ReplayReport{}, err
		}
		past.v = v.WithDrained(drainedIn(t))
		req := routing.Request{TransferID: t.ID, Amount: t.Amount, Currency: t.Currency, BankCode: t.BankCode, Now: at,
			ServiceClass: t.ServiceClass}
		lr, cr := live.Route(ctx, req), cand.Route(ctx, req)
		a, b := firstName(lr), firstName(cr)
		if lc, cc := firstCost(lr), firstCost(cr); lc != nil && cc != nil {
			rep.Priced++
			rep.LiveExpectedCost += *lc
			rep.CandidateExpectedCost += *cc
		}
		rep.Transfers++
		rep.LiveFirst[a]++
		rep.CandidateFirst[b]++
		if a != b {
			rep.Changed++
			rep.Changes[a+" → "+b]++
		}
	}
	return rep, nil
}

// drainedIn are the routes a transfer's stored decisions (the one that
// acted and, in shadow mode, the other) dropped as drained.
func drainedIn(t repository.Transfer) []health.Route {
	var out []health.Route
	for _, raw := range []json.RawMessage{t.Routing, t.RoutingShadow} {
		var r routing.Result
		if len(raw) == 0 || json.Unmarshal(raw, &r) != nil {
			continue
		}
		for _, d := range r.Decisions {
			if d.Rule == "route_drained" && !d.Kept {
				out = append(out, health.Route{BankMiddleware: d.BankMiddleware, Rail: d.Rail})
			}
		}
	}
	return out
}

// firstCost is the first candidate's expected cost in a decision v2.
func firstCost(r routing.Result) *int64 {
	if len(r.Scores) == 0 {
		return nil
	}
	return r.Scores[0].ExpectedCost
}

func firstName(r routing.Result) string {
	if c, ok := firstOf(r); ok {
		return c.BankMiddleware + "/" + c.Rail
	}
	return noRoute
}

// Text is the report as `routing simulate --replay` prints it: the changes
// by route, most first, then each first route's count under both configs.
func (r ReplayReport) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "replay %s (WIB), engine %s: %d routed transfers\n", r.Day, r.Engine, r.Transfers)
	fmt.Fprintf(&b, "live config %s, candidate config %s\n", r.LiveVersion, r.CandidateVersion)
	share := 0.0
	if r.Transfers > 0 {
		share = 100 * float64(r.Changed) / float64(r.Transfers)
	}
	fmt.Fprintf(&b, "first route changes: %d (%.2f %%)\n", r.Changed, share)
	for _, k := range sortedByCount(r.Changes) {
		fmt.Fprintf(&b, "  %-60s %d\n", k, r.Changes[k])
	}
	routes := map[string]int{}
	for k, n := range r.LiveFirst {
		routes[k] += n
	}
	for k, n := range r.CandidateFirst {
		routes[k] += n
	}
	if r.Priced > 0 {
		fmt.Fprintf(&b, "expected cost of the first routes (%d priced transfers): live %d, candidate %d, change %+d\n",
			r.Priced, r.LiveExpectedCost, r.CandidateExpectedCost, r.CandidateExpectedCost-r.LiveExpectedCost)
	}
	fmt.Fprintf(&b, "first routes: %-46s %8s %10s\n", "", "live", "candidate")
	for _, k := range sortedByCount(routes) {
		fmt.Fprintf(&b, "  %-58s %8d %10d\n", k, r.LiveFirst[k], r.CandidateFirst[k])
	}
	return b.String()
}

func sortedByCount(m map[string]int) []string {
	keys := slices.Collect(maps.Keys(m))
	slices.SortFunc(keys, func(a, b string) int {
		if c := cmp.Compare(m[b], m[a]); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	})
	return keys
}
