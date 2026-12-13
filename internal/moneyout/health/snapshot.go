package health

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/pricing"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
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
	Drained     bool      `json:"drained"`
	DrainedBy   string    `json:"drained_by,omitempty"`
	DrainReason string    `json:"drain_reason,omitempty"`
	DrainedAt   time.Time `json:"drained_at,omitzero"`
	Window      Stats     `json:"window"` // over Thresholds.Window
	Day         Stats     `json:"day"`    // over Period
	// Usage is route_usage_daily for today and the month to date, WIB
	// business dates (orchestrator O3.1): what volume tiers and quotas read.
	Usage Usage `json:"usage"`
	// Pricing is the route's fee schedule in the live routing.yaml (nil:
	// unpriced).
	Pricing *pricing.Schedule `json:"pricing,omitempty"`
	// Quota is the route's daily cap in the live routing.yaml (nil: none,
	// orchestrator O5.6): route_quota compares Usage.Today with it.
	Quota   *routing.Quota `json:"quota,omitempty"`
	win     Counts         // the window's counts, for the risk's slow successes
	version int64          // route_health's version, for compare-and-set
}

// Usage is a route's counted attempts and their amount (minor units).
type Usage struct {
	Today UsageCount `json:"today"`
	Month UsageCount `json:"month"`
}

type UsageCount struct {
	Count  int64 `json:"count"`
	Amount int64 `json:"amount"`
}

// wib is the zone of MOM's business dates (P§3.7).
var wib = time.FixedZone("WIB", 7*60*60)

// Snapshot is one instance's view of every route's health, refreshed from
// route_stats and route_health (like the breakers' view, breakers.RunRefresh).
// Reads never query: they see the last refresh. A refresh that finds a
// route's state changed writes it to route_health by compare-and-set and
// journals it; the instance that wins logs it, the others see it next time.
type Snapshot struct {
	store    *repository.Store
	cfg      func() *routing.Config
	breakers BreakerView
	th       Thresholds // the base: routing.yaml's health section goes over it
	now      func() time.Time

	mu       sync.Mutex // serializes refreshes; reads use view
	view     atomic.Pointer[map[Route]RouteHealth]
	failing  bool
	loadedAt atomic.Pointer[time.Time]
	coverage map[string]string // each class's last logged coverage status (O6.1), under mu
}

// NewSnapshot builds an empty snapshot. cfg is the live routing.yaml: its
// routes are listed even without traffic, its maintenance windows and
// health section apply. breakers may be nil.
func NewSnapshot(store *repository.Store, cfg func() *routing.Config, breakers BreakerView, th Thresholds) *Snapshot {
	s := &Snapshot{store: store, cfg: cfg, breakers: breakers, th: th, now: time.Now}
	empty := map[Route]RouteHealth{}
	s.view.Store(&empty)
	return s
}

// Thresholds are the snapshot's, with the live routing.yaml's health section.
func (s *Snapshot) Thresholds() Thresholds {
	if s.cfg == nil {
		return s.th
	}
	return ThresholdsFrom(s.th, s.cfg().Health)
}

// LoadedAt is when the view was last refreshed; zero before the first.
func (s *Snapshot) LoadedAt() time.Time {
	if t := s.loadedAt.Load(); t != nil {
		return *t
	}
	return time.Time{}
}

// Refresh reloads the window, the period and every route's shared state,
// works out each route's next state, and writes the changes. A failed
// write keeps the stored state in the view and is returned, after the rest
// of the view is stored.
func (s *Snapshot) Refresh(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	th := s.Thresholds()
	sums, err := s.store.SumRouteStats(ctx, now.Add(-Period), now.Add(-th.Window), Buckets)
	if err != nil {
		return err
	}
	stored, err := s.store.ListRouteHealth(ctx)
	if err != nil {
		return err
	}
	today := now.In(wib)
	month, err := s.store.SumRouteUsage(ctx, today.AddDate(0, 0, 1-today.Day()), today)
	if err != nil {
		return err
	}
	day, err := s.store.SumRouteUsage(ctx, today, today)
	if err != nil {
		return err
	}
	usage := map[Route]Usage{}
	for _, u := range month {
		x := usage[Route{u.BankMiddleware, u.Rail}]
		x.Month = UsageCount{u.Count, u.Amount}
		usage[Route{u.BankMiddleware, u.Rail}] = x
	}
	for _, u := range day {
		x := usage[Route{u.BankMiddleware, u.Rail}]
		x.Today = UsageCount{u.Count, u.Amount}
		usage[Route{u.BankMiddleware, u.Rail}] = x
	}
	rows := make(map[Route]repository.RouteHealthRow, len(stored))
	for _, r := range stored {
		rows[Route{r.BankMiddleware, r.Rail}] = r
	}
	var cfg *routing.Config
	if s.cfg != nil {
		cfg = s.cfg()
	}
	var firstErr error
	next := make(map[Route]RouteHealth, len(sums))
	type pending struct {
		h   RouteHealth
		row repository.RouteHealthRow
		in  Inputs
	}
	var order []Route
	prep := map[Route]*pending{}
	add := func(r Route) {
		if _, ok := prep[r]; ok {
			return
		}
		var w, d Counts
		if sum := sums[[2]string{r.BankMiddleware, r.Rail}]; sum != nil {
			w, d = counts(sum.Window), counts(sum.Period)
		}
		row, ok := rows[r]
		if !ok {
			row = repository.RouteHealthRow{BankMiddleware: r.BankMiddleware, Rail: r.Rail, State: string(Healthy), Since: now}
		}
		h := RouteHealth{Route: r, Window: StatsOf(w), Day: StatsOf(d), win: w, Usage: usage[r]}
		if p, ok := cfg.PricingOf(r.BankMiddleware, r.Rail); ok {
			h.Pricing = &p
		}
		if q, ok := cfg.QuotaOf(r.BankMiddleware, r.Rail); ok {
			h.Quota = &q
		}
		h.BreakerOpen = s.breakers != nil && s.breakers.Open(r.BankMiddleware, r.Rail)
		in := Inputs{Stats: h.Window, BreakerOpen: h.BreakerOpen, Drained: row.Drained(),
			Maintenance: cfg != nil && cfg.InMaintenance(r.BankMiddleware, now)}
		prep[r] = &pending{h: h, row: row, in: in}
		order = append(order, r)
	}
	decide := func(r Route) {
		p := prep[r]
		h, row, in := p.h, p.row, p.in
		if st, why := Next(State(row.State), row.Reason, row.Since, in, th, now); st != State(row.State) {
			changed := row
			changed.State, changed.Since, changed.Reason = string(st), now, why
			switch err := writeChange(ctx, s.store, row, changed, &h.Window, "", now); {
			case err == nil:
				row = changed
				row.Version++
			case errors.Is(err, repository.ErrVersionConflict): // another instance wrote it: seen next time
			default:
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		h.State, h.StateSince, h.StateReason, h.version = State(row.State), row.Since, row.Reason, row.Version
		h.Drained, h.DrainedBy, h.DrainReason, h.DrainedAt = row.Drained(), row.DrainedBy, row.DrainReason, row.DrainedAt
		next[r] = h
	}
	if cfg != nil {
		for _, b := range cfg.BankMiddlewares {
			for _, rail := range b.Rails {
				add(Route{BankMiddleware: b.Name, Rail: rail})
			}
		}
	}
	for k := range sums { // routes with traffic but no longer configured
		add(Route{BankMiddleware: k[0], Rail: k[1]})
	}
	for r := range rows { // drained or down, without traffic or config
		add(r)
	}
	for r := range usage { // counted this month, no longer configured
		add(r)
	}
	bank := bankSignal(order, func(r Route) (State, string, Inputs, bool) {
		p := prep[r]
		st, why := Next(State(p.row.State), p.row.Reason, p.row.Since, p.in, th, now)
		if why == "" {
			why = p.row.Reason
		}
		return st, why, p.in, p.in.Stats.Calls >= th.MinCalls
	})
	for _, r := range order {
		prep[r].in.Bank = bank[r.BankMiddleware]
		decide(r)
	}
	s.view.Store(&next)
	s.loadedAt.Store(&now)
	s.noteCoverage(ctx, cfg, next, now)
	return firstErr
}

// bankSignal is each bank middleware's worst state on evidence (O5.1): a
// route down by its open breaker makes it down; a route with at least
// min_calls that its own numbers make degraded makes it degraded. A state
// the bank's signal or a late event set isn't evidence about the bank.
// tentative is a route's next state without the signal, its reason, its
// inputs, and whether it has min_calls.
func bankSignal(routes []Route, tentative func(Route) (State, string, Inputs, bool)) map[string]State {
	out := map[string]State{}
	for _, r := range routes {
		st, why, in, observed := tentative(r)
		switch {
		case in.BreakerOpen:
			out[r.BankMiddleware] = Down
		case observed && st == Degraded && !bankReason(why) && why != ReasonLateEvent && out[r.BankMiddleware] != Down:
			out[r.BankMiddleware] = Degraded
		}
	}
	return out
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

// RouteHealth is routing.HealthView: the route's state, drain and window
// stats, with the successes slower than target among its bad outcomes.
//
// A route that holds its bank's signal (bank_degraded, bank_down, O5.1) has
// too few calls of its own: it is scored on its bank's observed routes
// together (their calls and bad outcomes, the slowest p95), so its risk
// prior moves with the bank.
func (s *Snapshot) RouteHealth(bankMiddleware, rail string, target time.Duration) routing.RouteHealth {
	h := s.Route(bankMiddleware, rail)
	out := routing.RouteHealth{State: string(h.State), Drained: h.Drained, Calls: h.Window.Calls,
		Bad: h.Window.FailedCounted + h.Window.Unknown + slowSuccesses(h.win, target), Finals: h.Window.Finals, FinalP95: h.Window.FinalP95,
		Since: h.StateSince, Recovered: h.State == Healthy && h.StateReason != ""}
	if !bankReason(h.StateReason) {
		return out
	}
	min := s.Thresholds().MinCalls
	for r, o := range *s.view.Load() {
		if r.BankMiddleware != bankMiddleware || r.Rail == rail || o.Window.Calls < min {
			continue
		}
		out.Calls += o.Window.Calls
		out.Bad += o.Window.FailedCounted + o.Window.Unknown + slowSuccesses(o.win, target)
		out.Finals += o.Window.Finals
		out.FinalP95 = max(out.FinalP95, o.Window.FinalP95)
	}
	return out
}

// SnapshotAt is routing.HealthView's: when the view was loaded.
func (s *Snapshot) SnapshotAt() time.Time { return s.LoadedAt() }

// MonthCount is routing.UsageView (orchestrator O3.1): the route's count
// this WIB month as of the last refresh, 0 when at is in another month
// than the refresh (just past midnight on the 1st).
func (s *Snapshot) MonthCount(bankMiddleware, rail string, at time.Time) int64 {
	loaded := s.LoadedAt().In(wib)
	if a := at.In(wib); a.Year() != loaded.Year() || a.Month() != loaded.Month() {
		return 0
	}
	return (*s.view.Load())[Route{bankMiddleware, rail}].Usage.Month.Count
}

// DayUsage is routing.UsageView (orchestrator O5.6): the route's count and
// amount on the WIB business date of the last refresh, 0 when at is on
// another date (just past midnight).
func (s *Snapshot) DayUsage(bankMiddleware, rail string, at time.Time) (int64, int64) {
	loaded := s.LoadedAt().In(wib)
	if a := at.In(wib); a.YearDay() != loaded.YearDay() || a.Year() != loaded.Year() {
		return 0, 0
	}
	u := (*s.view.Load())[Route{bankMiddleware, rail}].Usage.Today
	return u.Count, u.Amount
}

// slowSuccesses estimates the successes slower than target: the finals in
// buckets that start at or above target, times the share of finals that
// succeeded (the histogram holds both outcomes, not successes alone). It is
// an estimate: bucket resolution undercounts near the target, and it is off
// when slow finals fail more or less often than fast ones. 0 without a target.
func slowSuccesses(c Counts, target time.Duration) int64 {
	if target <= 0 || c.Succeeded == 0 {
		return 0
	}
	var slow int64
	for i := 1; i < Buckets; i++ {
		if Bounds[i-1] >= target {
			slow += c.Final[i]
		}
	}
	finals := c.Succeeded + c.FailedDefinitive
	if finals == 0 {
		return 0
	}
	return slow * c.Succeeded / finals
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
