package health

import (
	"context"
	"time"

	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// History is route health as it was at past moments, rebuilt from
// route_stats (kept Retention), for routing simulate --replay
// (orchestrator O2.5). Each moment is a minute: its window is the minutes
// before it, as the live snapshot's was then. Breakers and drains aren't in
// route_stats: the replay takes drains from each transfer's stored decision
// (PastView.WithDrained) and treats every breaker as closed.
type History struct {
	store *repository.Store
	th    Thresholds
	cache map[time.Time]map[Route]Counts
}

func NewHistory(store *repository.Store, th Thresholds) *History {
	return &History{store: store, th: th, cache: map[time.Time]map[Route]Counts{}}
}

// At is the route health at t, to the minute: each route's counts over the
// window that ended then.
func (h *History) At(ctx context.Context, t time.Time) (PastView, error) {
	end := t.Truncate(time.Minute)
	win, ok := h.cache[end]
	if !ok {
		sums, err := h.store.SumRouteStatsBetween(ctx, end.Add(-h.th.Window), end, Buckets)
		if err != nil {
			return PastView{}, err
		}
		win = make(map[Route]Counts, len(sums))
		for k, r := range sums {
			win[Route{BankMiddleware: k[0], Rail: k[1]}] = counts(r)
		}
		h.cache[end] = win
	}
	return PastView{at: t, th: h.th, win: win}, nil
}

// PastView is a routing.HealthView of one past moment.
type PastView struct {
	at      time.Time
	th      Thresholds
	win     map[Route]Counts
	drained map[Route]bool
}

// WithDrained is the view with routes drained (from a stored decision).
func (v PastView) WithDrained(routes []Route) PastView {
	v.drained = make(map[Route]bool, len(routes))
	for _, r := range routes {
		v.drained[r] = true
	}
	return v
}

// RouteHealth is what the live snapshot would have said then: the window's
// numbers as Snapshot.RouteHealth gives them, and the state they lead to
// (without the hysteresis the live state carries over time).
func (v PastView) RouteHealth(bankMiddleware, rail string, target time.Duration) routing.RouteHealth {
	r := Route{BankMiddleware: bankMiddleware, Rail: rail}
	c := v.win[r]
	s := StatsOf(c)
	st, _ := Next(Healthy, "", v.at.Add(-Period), Inputs{Stats: s, Drained: v.drained[r]}, v.th, v.at)
	return routing.RouteHealth{State: string(st), Drained: v.drained[r], Calls: s.Calls,
		Bad: s.FailedCounted + s.Unknown + slowSuccesses(c, target), Finals: s.Finals, FinalP95: s.FinalP95}
}

// SnapshotAt is the moment the view is of.
func (v PastView) SnapshotAt() time.Time { return v.at }
