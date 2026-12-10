package health

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/startup"
)

// Period is the long view the snapshot loads beside the window (T§5.1).
const Period = 24 * time.Hour

// BreakerView says whether a route's circuit breaker is open.
type BreakerView interface {
	Open(bankMiddleware, rail string) bool
}

// RouteHealth is one route as the snapshot sees it.
type RouteHealth struct {
	Route
	State       State     `json:"state"`
	StateSince  time.Time `json:"state_since"`
	StateReason string    `json:"state_reason,omitempty"` // why it entered its state
	BreakerOpen bool      `json:"breaker_open"`
	Window      Stats     `json:"window"` // over Thresholds.Window
	Day         Stats     `json:"day"`    // over Period
}

// Snapshot is one instance's view of every route's health, refreshed from
// route_stats (like the breakers' view, breakers.RunRefresh). Reads never
// query: they see the last refresh.
type Snapshot struct {
	store    *repository.Store
	routes   func() []Route
	breakers BreakerView
	th       Thresholds
	now      func() time.Time

	mu       sync.Mutex // serializes refreshes; reads use view
	view     atomic.Pointer[map[Route]RouteHealth]
	failing  bool
	loadedAt atomic.Pointer[time.Time]
}

// NewSnapshot builds an empty snapshot. routes lists the configured routes,
// so a route without traffic is still shown; breakers may be nil.
func NewSnapshot(store *repository.Store, routes func() []Route, breakers BreakerView, th Thresholds) *Snapshot {
	s := &Snapshot{store: store, routes: routes, breakers: breakers, th: th, now: time.Now}
	empty := map[Route]RouteHealth{}
	s.view.Store(&empty)
	return s
}

// Thresholds are the snapshot's.
func (s *Snapshot) Thresholds() Thresholds { return s.th }

// LoadedAt is when the view was last refreshed; zero before the first.
func (s *Snapshot) LoadedAt() time.Time {
	if t := s.loadedAt.Load(); t != nil {
		return *t
	}
	return time.Time{}
}

// Refresh reloads the window and the period and works out each route's state.
func (s *Snapshot) Refresh(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	sums, err := s.store.SumRouteStats(ctx, now.Add(-Period), now.Add(-s.th.Window), Buckets)
	if err != nil {
		return err
	}
	prev := *s.view.Load()
	next := make(map[Route]RouteHealth, len(sums))
	add := func(r Route) {
		if _, ok := next[r]; ok {
			return
		}
		var w, d Counts
		if sum := sums[[2]string{r.BankMiddleware, r.Rail}]; sum != nil {
			w, d = counts(sum.Window), counts(sum.Period)
		}
		h := RouteHealth{Route: r, Window: StatsOf(w), Day: StatsOf(d)}
		h.BreakerOpen = s.breakers != nil && s.breakers.Open(r.BankMiddleware, r.Rail)
		old, seen := prev[r]
		if !seen {
			old = RouteHealth{State: Healthy, StateSince: now}
		}
		h.State, h.StateSince, h.StateReason = old.State, old.StateSince, old.StateReason
		if st, why := NextState(old.State, old.StateSince, h.Window, h.BreakerOpen, s.th, now); st != old.State {
			h.State, h.StateSince, h.StateReason = st, now, why
		}
		next[r] = h
	}
	if s.routes != nil {
		for _, r := range s.routes() {
			add(r)
		}
	}
	for k := range sums { // routes with traffic but no longer configured
		add(Route{BankMiddleware: k[0], Rail: k[1]})
	}
	s.view.Store(&next)
	s.loadedAt.Store(&now)
	return nil
}

func counts(r repository.RouteStatsRow) Counts {
	return Counts{Calls: r.Calls, Succeeded: r.Succeeded, FailedDefinitive: r.FailedDefinitive, FailedCounted: r.FailedCounted,
		Unknown: r.Unknown, FirstAnswer: fromSlice(r.FirstAnswerHist), Final: fromSlice(r.FinalHist)}
}

// RunRefresh refreshes every interval until ctx ends. A failure is logged
// once per outage, as a degraded dependency call: the last view stays.
func (s *Snapshot) RunRefresh(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	log := logger.FromContext(ctx)
	for {
		start := time.Now()
		err := s.Refresh(ctx)
		switch {
		case err != nil && ctx.Err() == nil && !s.failing:
			s.failing = true
			reason := startup.ConnectReason(err)
			if reason != "timeout" && reason != "refused" {
				reason = "unknown"
			}
			log.WarnContext(ctx, "route health not refreshed; keeping the last view", "event", "dependency.call", "outcome", "failure",
				"reason", reason, "dependency", "postgres", "operation", "route_health_refresh",
				"duration_ms", float64(time.Since(start).Microseconds())/1000, "error", err)
		case err == nil:
			s.failing = false
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Route is one route's health; a route never seen is healthy with no data.
func (s *Snapshot) Route(bankMiddleware, rail string) RouteHealth {
	r := Route{BankMiddleware: bankMiddleware, Rail: rail}
	if h, ok := (*s.view.Load())[r]; ok {
		return h
	}
	return RouteHealth{Route: r, State: Healthy}
}

// All is every route in the view, by bank middleware then rail.
func (s *Snapshot) All() []RouteHealth {
	m := *s.view.Load()
	out := make([]RouteHealth, 0, len(m))
	for _, h := range m {
		out = append(out, h)
	}
	slices.SortFunc(out, func(a, b RouteHealth) int {
		if c := strings.Compare(a.BankMiddleware, b.BankMiddleware); c != 0 {
			return c
		}
		return strings.Compare(a.Rail, b.Rail)
	})
	return out
}
