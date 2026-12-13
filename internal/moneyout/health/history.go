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
	month map[string]map[Route]int64 // by WIB date: the month's counts before it
}

func NewHistory(store *repository.Store, th Thresholds) *History {
	return &History{store: store, th: th, cache: map[time.Time]map[Route]Counts{}, month: map[string]map[Route]int64{}}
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
	day := t.In(wib)
	key := day.Format(time.DateOnly)
	month, ok := h.month[key]
	if !ok {
		month = map[Route]int64{}
		if day.Day() > 1 { // the month's days before this one: a volume tier as it stood that morning
			us, err := h.store.SumRouteUsage(ctx, day.AddDate(0, 0, 1-day.Day()), day.AddDate(0, 0, -1))
			if err != nil {
				return PastView{}, err
			}
			for _, u := range us {
				month[Route{BankMiddleware: u.BankMiddleware, Rail: u.Rail}] = u.Count
			}
		}
		h.month[key] = month
	}
	return PastView{at: t, th: h.th, win: win, month: month}, nil
}

// PastView is a routing.HealthView of one past moment.
type PastView struct {
	at      time.Time
	th      Thresholds
	win     map[Route]Counts
	drained map[Route]bool
	month   map[Route]int64
}

// MonthCount is routing.UsageView: the route's count in the month up to the
// start of the view's WIB day (route_usage_daily has days, not minutes).
func (v PastView) MonthCount(bankMiddleware, rail string, _ time.Time) int64 {
	return v.month[Route{BankMiddleware: bankMiddleware, Rail: rail}]
}

// DayUsage is routing.UsageView: 0, since the view knows its day's usage
// only from its start (route_usage_daily has days, not minutes), so a
// replay doesn't apply quotas (orchestrator O5.6).
func (v PastView) DayUsage(string, string, time.Time) (int64, int64) { return 0, 0 }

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
