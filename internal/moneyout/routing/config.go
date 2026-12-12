package routing

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fintech-ledger-playground/internal/moneyout/policy"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"fintech-ledger-playground/internal/moneyout/pricing"
)

// The rails MOM knows (P§2.3). Which bank middleware offers which is config.
const (
	RailIntrabank = "INTRABANK"
)

var knownRails = []string{"BIFAST", "RTOL", "SKNBI", "RTGS", RailIntrabank}

// Config is config/money-out/routing.yaml.
type Config struct {
	Version         int               `yaml:"version"`
	Currency        string            `yaml:"currency"` // limits are in its minor units
	RailOrder       []string          `yaml:"rail_order"`
	BankMiddlewares []BankMiddleware  `yaml:"bank_middlewares"`
	Limits          map[string]Limit  `yaml:"limits"`
	Windows         map[string]Window `yaml:"windows"`
	Rules           []string          `yaml:"rules"` // version 1: filters, and intrabank_preference
	// ServiceClasses (orchestrator O1.1): optional; see classes.go.
	ServiceClasses map[string]ServiceClass `yaml:"service_classes"`
	// Version 2 (orchestrator T§10.3, O2.2): filters and scorers replace
	// rules, and health sets the route state's thresholds.
	Filters []string      `yaml:"filters"`
	Scorers []string      `yaml:"scorers"`
	Health  *HealthConfig `yaml:"health"`
	// Pricing (orchestrator T§6.1, O3.1): each route's fee schedule, by bank
	// middleware then rail, in Currency's minor units. Version 2 only. A
	// route without one has no expected cost.
	Pricing map[string]map[string]pricing.Schedule `yaml:"pricing"`
	// Distribution (orchestrator T§9.6, O5.6): how the engine v2 spreads
	// transfers after ordering them. Version 2 only; absent, it doesn't.
	Distribution *Distribution `yaml:"distribution"`
}

// Distribution is routing.yaml's distribution section (T§9.6, O5.6). Each
// zero value turns its part off.
type Distribution struct {
	// MaxShare is the most of the window's transfers among a decision's
	// candidates that its first route may carry while another healthy one
	// remains, in [0, 1]; 0 or 1 is no limit.
	MaxShare float64 `yaml:"max_share"`
	// Exploration is the share of transfers sent to a healthy route that
	// isn't first, so every route keeps fresh measurements, in [0, 0.5].
	Exploration float64 `yaml:"exploration"`
	// RecoveryRamp is the share of its transfers a route that has just come
	// back to healthy keeps, one step per health window, each in (0, 1),
	// increasing; after the last step, all of them.
	RecoveryRamp []float64 `yaml:"recovery_ramp"`
}

// PricingOf is the route's fee schedule; false when it has none or c is
// nil.
func (c *Config) PricingOf(bankMiddleware, rail string) (pricing.Schedule, bool) {
	if c == nil {
		return pricing.Schedule{}, false
	}
	s, ok := c.Pricing[bankMiddleware][rail]
	return s, ok
}

// ExpectedCost is what the route is expected to charge for amount when
// monthCount transfers have used it this month (T§6.1), and whether the
// route is priced.
func (c *Config) ExpectedCost(bankMiddleware, rail string, amount, monthCount int64) (int64, bool) {
	s, ok := c.Pricing[bankMiddleware][rail]
	if !ok {
		return 0, false
	}
	return s.Expected(amount, monthCount), true
}

// HealthConfig is routing.yaml's health section (T§5.3, §5.4, §10.3). Every
// field is optional; health.DefaultThresholds and DefaultPriorWeight fill
// the rest.
type HealthConfig struct {
	Window        time.Duration `yaml:"window"`
	MinCalls      int64         `yaml:"min_calls"`
	PriorWeight   float64       `yaml:"prior_weight"` // the declared SLA is worth this many calls (T§5.4)
	Degraded      Degraded      `yaml:"degraded"`
	RecoverMargin *float64      `yaml:"recover_margin"`
	// LateEventQuarantine is how long a late event (a bank saying money
	// moved on an attempt MOM had failed) keeps its route degraded
	// (orchestrator O5.1, T§9); 0 is the default, 30 minutes.
	LateEventQuarantine time.Duration `yaml:"late_event_quarantine"`
}

type Degraded struct {
	SuccessBelow float64       `yaml:"success_below"`
	UnknownAbove *float64      `yaml:"unknown_above"`
	LatencyAbove time.Duration `yaml:"latency_above"`
}

// DeclaredSLA is what a bank's contract promises (T§5.2): the prior of the
// risk and speed scorers until measurements build up.
type DeclaredSLA struct {
	Availability float64       `yaml:"availability"` // percent, (0, 100]
	P95Final     time.Duration `yaml:"p95_final"`
}

// Maintenance is a window in WIB when the bank is known to be down (T§5.2).
// Weekday (MON … SUN) is the day the window opens; empty is every day. A
// close before the open runs past midnight into the next day.
type Maintenance struct {
	Weekday     string `yaml:"weekday"`
	Open        string `yaml:"open"`
	Close       string `yaml:"close"`
	open, close int
	day         time.Weekday
	everyDay    bool
}

type BankMiddleware struct {
	Name     string   `yaml:"name"`
	Enabled  *bool    `yaml:"enabled"` // default true
	Rails    []string `yaml:"rails"`
	HomeBank string   `yaml:"home_bank"` // the bank its source account is at; INTRABANK goes only there
	// SameNodeRetries is how often a request that provably never reached
	// the bank is retried on this middleware before failing over (P§3.3).
	SameNodeRetries *int `yaml:"same_node_retries"` // default 2
	// InquiryLookbackDays is how far back the bank answers a status inquiry
	// (P§3.7): reconciliation doesn't ask about older attempts.
	InquiryLookbackDays *int `yaml:"inquiry_lookback_days"` // default 31
	// DeclaredSLA and Maintenance (orchestrator T§5.2, O2.2): optional in
	// either version.
	DeclaredSLA *DeclaredSLA  `yaml:"declared_sla"`
	Maintenance []Maintenance `yaml:"maintenance"`
	// Limits are its bulkhead (orchestrator O5.3, T§9.5): optional in
	// either version.
	Limits *CallLimits `yaml:"limits"`
	// Quota caps each rail's daily use (orchestrator O5.6, T§9.7): by rail,
	// optional in either version.
	Quota map[string]Quota `yaml:"quota"`
}

// Quota is a route's daily cap (T§9.7): attempts and their amount (in the
// config's currency's minor units) on one WIB business date, counted in
// route_usage_daily when an attempt is claimed and given back when it never
// reached the bank. A zero value is no cap. Its main use is prefunded
// liquidity: the money in the source account at that bank.
type Quota struct {
	DailyAmount int64 `yaml:"daily_amount" json:"daily_amount,omitempty"`
	DailyCount  int64 `yaml:"daily_count" json:"daily_count,omitempty"`
}

// QuotaOf is the route's daily cap; false when it has none.
func (c *Config) QuotaOf(bankMiddleware, rail string) (Quota, bool) {
	if c == nil {
		return Quota{}, false
	}
	q, ok := c.bmw(bankMiddleware).Quota[rail]
	return q, ok && (q.DailyAmount > 0 || q.DailyCount > 0)
}

// Allows says whether one more attempt of amount fits under the cap, after
// count attempts of used on the day.
func (q Quota) Allows(count, used, amount int64) bool {
	return (q.DailyCount <= 0 || count+1 <= q.DailyCount) && (q.DailyAmount <= 0 || used+amount <= q.DailyAmount)
}

// CallLimits bound the calls MOM makes to one bank middleware (orchestrator
// O5.3, T§9.5), so a slow bank fills only its own pool. Each zero value is
// "no own limit": the dispatcher's default concurrency, no rate limit,
// MOM_BMW_TIMEOUT.
type CallLimits struct {
	Concurrency int           `yaml:"concurrency"` // transfer and inquiry calls in flight at once
	RatePerS    float64       `yaml:"rate_per_s"`  // calls started per second (a token bucket, burst 1 s's worth)
	Timeout     time.Duration `yaml:"timeout"`     // one call; a timeout is UNKNOWN and an inquiry, never a re-send
}

// CallLimits is name's bulkhead; zero for a name without one.
func (c *Config) CallLimits(name string) CallLimits {
	if b := c.bmw(name); b.Limits != nil {
		return *b.Limits
	}
	return CallLimits{}
}

const (
	defaultSameNodeRetries = 2
	defaultLookbackDays    = 31
)

// InquiryLookback is how far back name's bank answers status inquiries; 0
// for a name not configured.
func (c *Config) InquiryLookback(name string) time.Duration {
	for _, b := range c.BankMiddlewares {
		if b.Name == name {
			days := defaultLookbackDays
			if b.InquiryLookbackDays != nil {
				days = *b.InquiryLookbackDays
			}
			return time.Duration(days) * 24 * time.Hour
		}
	}
	return 0
}

// SameNodeRetries is name's same-node retry limit; 0 for a name not
// configured.
func (c *Config) SameNodeRetries(name string) int {
	for _, b := range c.BankMiddlewares {
		if b.Name == name {
			if b.SameNodeRetries == nil {
				return defaultSameNodeRetries
			}
			return *b.SameNodeRetries
		}
	}
	return 0
}

func (b BankMiddleware) enabled() bool { return b.Enabled == nil || *b.Enabled }

// Limit bounds an amount, inclusive; 0 is no bound.
type Limit struct {
	Min int64 `yaml:"min"`
	Max int64 `yaml:"max"`
}

// Window is a rail's operating hours in WIB.
type Window struct {
	Open         string `yaml:"open"`  // "HH:MM", inclusive
	Close        string `yaml:"close"` // "HH:MM", exclusive
	WeekdaysOnly bool   `yaml:"weekdays_only"`
	open, close  int    // minutes since midnight
}

// Factory builds a filter from the configuration.
type Factory func(*Config) (Filter, error)

// BreakerView says whether a candidate's circuit breaker is open (M4.3).
type BreakerView interface {
	Open(bankMiddleware, rail string) bool
}

// Deps are what a filter or scorer may need beyond the configuration.
type Deps struct {
	Breakers BreakerView // nil: no breaker is open
	Health   HealthView  // nil: no measurements, no drained route
	Usage    UsageView   // nil: every route's month count is 0 (the base fee)
	Policies PolicyView  // nil: no client policy applies (orchestrator O4.2)
	// StaleDispatch is MOM_STALE_DISPATCH: a bank middleware's
	// limits.timeout must be shorter, or an attempt still in its call would
	// be inquired as interrupted (orchestrator O5.3). 0: not checked.
	StaleDispatch time.Duration
}

// PolicyView is the client policies that apply to a transfer, from the
// instance's cache (policy.Cache, orchestrator O4.1): routing never queries.
type PolicyView interface {
	Match(r policy.Request, at time.Time) []policy.Policy
}

// UsageView is how many transfers each route has carried this month
// (route_usage_daily, orchestrator O3.1), for volume tiers, and today, for
// quotas (O5.6). Like the health, it comes from the instance's snapshot:
// routing never queries.
type UsageView interface {
	// MonthCount is the route's count in the WIB calendar month of at, up
	// to the snapshot.
	MonthCount(bankMiddleware, rail string, at time.Time) int64
	// DayUsage is the route's count and amount on the WIB business date of
	// at, up to the snapshot; 0 when the snapshot is of another date.
	DayUsage(bankMiddleware, rail string, at time.Time) (count, amount int64)
}

// HealthView is each route's measured health, from the instance's health
// snapshot (orchestrator T§5.1): routing never queries for it.
type HealthView interface {
	// RouteHealth is the route's state and its window's stats; target is the
	// class's target_p95, for the count of successes slower than it.
	RouteHealth(bankMiddleware, rail string, target time.Duration) RouteHealth
	// SnapshotAt is when the view was loaded; zero before the first load.
	SnapshotAt() time.Time
}

// RouteHealth is what the health snapshot knows of a route over its window.
type RouteHealth struct {
	State   string // healthy, degraded or down
	Drained bool   // an operator drained it (route drain)
	Calls   int64  // attempts dispatched
	// Bad are the attempts that didn't reach a final status within the
	// target: failures the route is blamed for, UNKNOWNs, and successes
	// slower than the target (T§5.4). Beneficiary refusals aren't counted.
	Bad      int64
	Finals   int64         // attempts with a final status, for FinalP95
	FinalP95 time.Duration // dispatch to final status, p95
	// Since is when the route entered State; zero when unknown.
	Since time.Time
	// Recovered is true for a healthy route that came back from degraded
	// or down (rather than never having left healthy): the recovery ramp
	// reads it with Since (orchestrator O5.6).
	Recovered bool
}

// DepFactory builds a filter that needs Deps.
type DepFactory func(*Config, Deps) (Filter, error)

// ScorerFactory builds a scorer.
type ScorerFactory func(*Config, Deps) (Scorer, error)

var (
	registryMu sync.RWMutex
	registry   = map[string]DepFactory{}
	scorers    = map[string]ScorerFactory{}
	// v1Scorers are the scorers a version 1 rules list names by their v1
	// rule name, with weight 1 (T§8.2: intrabank_preference orders, so it
	// became the home_bank scorer).
	v1Scorers = map[string]string{"intrabank_preference": "home_bank"}
)

// Register adds a filter class under name, for routing.yaml's rules list
// (P§3.1: new rules without changing the chain). It panics on a duplicate.
func Register(name string, f Factory) {
	RegisterDep(name, func(c *Config, _ Deps) (Filter, error) { return f(c) })
}

// RegisterDep is Register for a filter that needs Deps.
func RegisterDep(name string, f DepFactory) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, dup := registry[name]; dup || scorers[name] != nil || v1Scorers[name] != "" {
		panic("routing: rule registered twice: " + name)
	}
	registry[name] = f
}

// RegisterScorer adds a scorer class under name (T§8.1: registered the
// same way as filters). It panics on a duplicate.
func RegisterScorer(name string, f ScorerFactory) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, dup := scorers[name]; dup || registry[name] != nil {
		panic("routing: scorer registered twice: " + name)
	}
	scorers[name] = f
}

var (
	hhmm     = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	bankCode = regexp.MustCompile(`^[0-9]{3}$`)
	currency = regexp.MustCompile(`^[A-Z]{3}$`)
)

// Mode is which engine a version 2 routing.yaml builds (orchestrator
// O2.2, decided 2026-12-11: one file, version 2). A version 1 file builds
// routing v1 in either mode. O2.3's MOM_ROUTING_MODE picks it.
type Mode int

const (
	// ModeV1 builds routing v1's chain from the file (Config.V1Rules): MOM's
	// only mode until O2.3, so the version 2 file routes as before.
	ModeV1 Mode = iota
	// ModeV2 builds the engine v2: the class's rails, the filters, the
	// weighted scorers, decisions v2.
	ModeV2
)

func (m Mode) String() string {
	if m == ModeV2 {
		return "v2"
	}
	return "v1"
}

// Parse validates a routing.yaml and builds its routing v1 chain. Unknown
// keys, rules and rails are errors: a typo must not silently change
// routing.
func Parse(b []byte) (*Chain, error) { return ParseWith(b, Deps{}) }

// ParseWith is Parse with the rules' dependencies.
func ParseWith(b []byte, deps Deps) (*Chain, error) { return ParseMode(b, deps, ModeV1) }

// ParseMode is ParseWith for an engine. The whole file is validated in
// either mode.
func ParseMode(b []byte, deps Deps, mode Mode) (*Chain, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("routing: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	for _, bm := range cfg.BankMiddlewares {
		if deps.StaleDispatch > 0 && bm.Limits != nil && bm.Limits.Timeout >= deps.StaleDispatch {
			return nil, fmt.Errorf("routing: invalid configuration: %s: limits.timeout %s must be shorter than MOM_STALE_DISPATCH (%s)",
				bm.Name, bm.Limits.Timeout, deps.StaleDispatch)
		}
	}
	sum := sha256.Sum256(b)
	c := &Chain{cfg: &cfg, version: hex.EncodeToString(sum[:])[:12], health: deps.Health, usage: deps.Usage, policies: deps.Policies}
	registryMu.RLock()
	defer registryMu.RUnlock()
	if cfg.Version == 2 && mode == ModeV2 {
		return c, c.buildV2(deps)
	}
	for _, name := range cfg.V1Rules() {
		if f, ok := registry[name]; ok {
			r, err := f(&cfg, deps)
			if err != nil {
				return nil, fmt.Errorf("routing: rule %s: %w", name, err)
			}
			c.steps = append(c.steps, step{filter: r, rule: name})
			continue
		}
		sname, ok := v1Scorers[name]
		if !ok {
			return nil, fmt.Errorf("routing: unknown rule %q", name)
		}
		s, err := scorers[sname](&cfg, deps)
		if err != nil {
			return nil, fmt.Errorf("routing: rule %s: %w", name, err)
		}
		c.steps = append(c.steps, step{scorer: s, rule: name})
		c.scorers = append(c.scorers, weighted{scorer: s, weight: 1})
	}
	return c, nil
}

// buildV2 is a version 2 chain (T§8.1): a class's rails, then the filters
// in order; the scorers, weighted per class; decisions v2.
func (c *Chain) buildV2(deps Deps) error {
	c.v2 = true
	c.steps = append(c.steps, step{filter: classRails{c.cfg}, rule: RuleServiceClass})
	for _, name := range c.cfg.Filters {
		f, err := registry[name](c.cfg, deps)
		if err != nil {
			return fmt.Errorf("routing: filter %s: %w", name, err)
		}
		c.steps = append(c.steps, step{filter: f, rule: name})
	}
	for _, name := range c.cfg.Scorers {
		s, err := scorers[name](c.cfg, deps)
		if err != nil {
			return fmt.Errorf("routing: scorer %s: %w", name, err)
		}
		c.scorers = append(c.scorers, weighted{scorer: s})
	}
	return nil
}

// v1Filters are the filters routing v1 ran: the shipped version 1 rules
// list as it stood when the file became version 2 (2026-12-11). Routing v1
// is frozen: a filter added later is v2 only.
var v1Filters = map[string]bool{"bmw_enabled": true, "rail_capability": true, "amount_rail_limits": true,
	RuleWindow: true, RuleDrained: true, "breaker_open": true}

// V1Rules is the routing v1 rules list the file stands for. A version 1
// file lists it. From a version 2 file it is derived: the filters routing
// v1 had, in the file's order (maintenance_window and every later v2
// filter left out), and, when the file scores preference or home_bank, the
// home-bank sort (intrabank_preference) where routing v1 ran it: after the
// static filters, before the first of route_drained and breaker_open. With
// the shipped file this is exactly the version 1 list it replaced.
func (c *Config) V1Rules() []string {
	if c.Version < 2 {
		return slices.Clone(c.Rules)
	}
	pref := slices.Contains(c.Scorers, "preference") || slices.Contains(c.Scorers, "home_bank")
	var out []string
	for _, f := range c.Filters {
		if !v1Filters[f] {
			continue
		}
		if pref && (f == RuleDrained || f == "breaker_open") {
			out, pref = append(out, "intrabank_preference"), false
		}
		out = append(out, f)
	}
	if pref {
		out = append(out, "intrabank_preference")
	}
	return out
}

func (c *Config) validate() error {
	var errs []error
	bad := func(f string, a ...any) { errs = append(errs, fmt.Errorf("routing: "+f, a...)) }
	if c.Version != 1 && c.Version != 2 {
		bad("version must be 1 or 2, got %d", c.Version)
	}
	if !currency.MatchString(c.Currency) {
		bad("currency must be an ISO 4217 code")
	}
	seen := map[string]bool{}
	for _, r := range c.RailOrder {
		if !slices.Contains(knownRails, r) || seen[r] {
			bad("rail_order: unknown or repeated rail %q", r)
		}
		seen[r] = true
	}
	if len(c.BankMiddlewares) == 0 {
		bad("no bank_middlewares")
	}
	names := map[string]bool{}
	for _, b := range c.BankMiddlewares {
		switch {
		case b.Name == "" || names[b.Name]:
			bad("bank middleware name %q empty or repeated", b.Name)
		case len(b.Rails) == 0:
			bad("%s: no rails", b.Name)
		case b.HomeBank != "" && !bankCode.MatchString(b.HomeBank):
			bad("%s: home_bank must be 3 digits", b.Name)
		case slices.Contains(b.Rails, RailIntrabank) && b.HomeBank == "":
			bad("%s: INTRABANK needs a home_bank", b.Name)
		case b.SameNodeRetries != nil && (*b.SameNodeRetries < 0 || *b.SameNodeRetries > 10):
			bad("%s: same_node_retries must be 0-10", b.Name)
		case b.InquiryLookbackDays != nil && (*b.InquiryLookbackDays < 1 || *b.InquiryLookbackDays > 366):
			bad("%s: inquiry_lookback_days must be 1-366", b.Name)
		case b.Limits != nil && (b.Limits.Concurrency < 0 || b.Limits.RatePerS < 0 || b.Limits.Timeout < 0):
			bad("%s: limits can't be negative", b.Name)
		}
		for _, rail := range slices.Sorted(maps.Keys(b.Quota)) {
			q := b.Quota[rail]
			switch {
			case !slices.Contains(b.Rails, rail):
				bad("%s: quota for rail %q, which it doesn't offer", b.Name, rail)
			case q.DailyAmount < 0 || q.DailyCount < 0:
				bad("%s: quota %s can't be negative", b.Name, rail)
			case q.DailyAmount == 0 && q.DailyCount == 0:
				bad("%s: quota %s needs daily_amount or daily_count", b.Name, rail)
			}
		}
		names[b.Name] = true
		for _, r := range b.Rails {
			if !seen[r] {
				bad("%s: rail %q isn't in rail_order", b.Name, r)
			}
		}
		if d := b.DeclaredSLA; d != nil && (d.Availability <= 0 || d.Availability > 100 || d.P95Final < 0) {
			bad("%s: declared_sla needs availability in (0, 100] and a p95_final not negative", b.Name)
		}
		for i := range b.Maintenance {
			if err := b.Maintenance[i].parse(); err != nil {
				bad("%s: maintenance %d: %v", b.Name, i+1, err)
			}
		}
	}
	for rail, l := range c.Limits {
		switch {
		case !slices.Contains(knownRails, rail):
			bad("limits: unknown rail %q", rail)
		case l.Min < 0 || l.Max < 0:
			bad("limits %s: negative", rail)
		case l.Max > 0 && l.Min > l.Max:
			bad("limits %s: min above max", rail)
		}
	}
	for rail, w := range c.Windows {
		if !slices.Contains(knownRails, rail) {
			bad("windows: unknown rail %q", rail)
			continue
		}
		if !hhmm.MatchString(w.Open) || !hhmm.MatchString(w.Close) {
			bad("windows %s: open and close must be HH:MM", rail)
			continue
		}
		o, _ := time.Parse("15:04", w.Open)
		cl, _ := time.Parse("15:04", w.Close)
		w.open, w.close = o.Hour()*60+o.Minute(), cl.Hour()*60+cl.Minute()
		if w.open >= w.close {
			bad("windows %s: open must be before close", rail)
		}
		c.Windows[rail] = w
	}
	once := func(list []string, what string) {
		seen := map[string]bool{}
		for _, r := range list {
			if seen[r] {
				bad("%s %q listed twice", what, r)
			}
			seen[r] = true
		}
	}
	if c.Version == 2 {
		c.validateV2(bad)
	} else {
		once(c.Rules, "rule")
		if len(c.Rules) == 0 {
			bad("no rules")
		}
		if len(c.Filters) > 0 || len(c.Scorers) > 0 || c.Health != nil || c.Pricing != nil || c.Distribution != nil {
			bad("filters, scorers, health, pricing and distribution need version 2")
		}
	}
	once(c.Filters, "filter")
	once(c.Scorers, "scorer")
	c.validateClasses(bad)
	return errors.Join(errs...)
}

var weekdays = map[string]time.Weekday{"SUN": time.Sunday, "MON": time.Monday, "TUE": time.Tuesday, "WED": time.Wednesday,
	"THU": time.Thursday, "FRI": time.Friday, "SAT": time.Saturday}

func (m *Maintenance) parse() error {
	d, ok := weekdays[m.Weekday]
	switch {
	case m.Weekday != "" && !ok:
		return fmt.Errorf("weekday must be one of MON TUE WED THU FRI SAT SUN, got %q", m.Weekday)
	case !hhmm.MatchString(m.Open) || !hhmm.MatchString(m.Close):
		return errors.New("open and close must be HH:MM")
	}
	o, _ := time.Parse("15:04", m.Open)
	cl, _ := time.Parse("15:04", m.Close)
	m.open, m.close, m.day, m.everyDay = o.Hour()*60+o.Minute(), cl.Hour()*60+cl.Minute(), d, m.Weekday == ""
	if m.open == m.close {
		return errors.New("open and close are the same minute")
	}
	return nil
}

// covers says whether the window holds t (in WIB). An overnight window
// (close before open) that opens on its weekday also holds the next
// morning until close.
func (m Maintenance) covers(t time.Time) bool {
	t = t.In(wib)
	minute := t.Hour()*60 + t.Minute()
	if m.open < m.close {
		return (m.everyDay || t.Weekday() == m.day) && minute >= m.open && minute < m.close
	}
	if minute >= m.open { // the evening it opens
		return m.everyDay || t.Weekday() == m.day
	}
	if minute < m.close { // the morning after
		return m.everyDay || t.Weekday() == (m.day+1)%7
	}
	return false
}

// InMaintenance says whether name's bank is in a declared maintenance
// window at t.
func (c *Config) InMaintenance(name string, t time.Time) bool {
	for _, m := range c.bmw(name).Maintenance {
		if m.covers(t) {
			return true
		}
	}
	return false
}

// validateV2 checks what version 2 adds (T§10.3): filters and scorers that
// exist, every class's weights over the listed scorers summing to 1, known
// rails, and the health thresholds.
func (c *Config) validateV2(bad func(string, ...any)) {
	if len(c.Rules) > 0 {
		bad("version 2 lists filters and scorers, not rules")
	}
	if len(c.Filters) == 0 {
		bad("no filters")
	}
	if len(c.Scorers) == 0 {
		bad("no scorers")
	}
	registryMu.RLock()
	for _, f := range c.Filters {
		if registry[f] == nil {
			bad("unknown filter %q", f)
		}
	}
	for _, s := range c.Scorers {
		if scorers[s] == nil {
			bad("unknown scorer %q", s)
		}
	}
	registryMu.RUnlock()
	if len(c.ServiceClasses) == 0 {
		bad("version 2 needs service_classes: their weights order the routes")
	}
	for name, sc := range c.ServiceClasses {
		sum := 0.0
		for k, w := range sc.Weights {
			if !slices.Contains(c.Scorers, k) {
				bad("service_classes %s: weight for %q, which isn't in scorers", name, k)
			}
			if w < 0 || math.IsNaN(w) {
				bad("service_classes %s: weight %s is negative", name, k)
			}
			sum += w
		}
		if math.Abs(sum-1) > 0.001 {
			bad("service_classes %s: weights sum to %.4f, not 1", name, sum)
		}
		for _, r := range sc.Rails {
			if !seenRail(c.RailOrder, r) {
				bad("service_classes %s: rail %q isn't in rail_order", name, r)
			}
		}
		if sc.MaxRisk < 0 || sc.MaxRisk > 1 {
			bad("service_classes %s: max_risk must be in [0, 1]", name)
		}
		prev := time.Duration(0)
		for _, d := range sc.Inquiry {
			if d <= prev {
				bad("service_classes %s: inquiry delays must be positive and increasing", name)
				break
			}
			prev = d
		}
	}
	c.validatePricing(bad)
	if d := c.Distribution; d != nil {
		if d.MaxShare < 0 || d.MaxShare > 1 || math.IsNaN(d.MaxShare) {
			bad("distribution: max_share must be in [0, 1] (0 or 1: no limit)")
		}
		if d.Exploration < 0 || d.Exploration > 0.5 || math.IsNaN(d.Exploration) {
			bad("distribution: exploration must be in [0, 0.5]")
		}
		prev := 0.0
		for _, r := range d.RecoveryRamp {
			if r <= prev || r >= 1 || math.IsNaN(r) {
				bad("distribution: recovery_ramp steps must be in (0, 1) and increasing")
				break
			}
			prev = r
		}
	}
	if h := c.Health; h != nil {
		switch {
		case h.Window != 0 && h.Window < time.Minute:
			bad("health: window must be at least 1m")
		case h.MinCalls < 0 || h.PriorWeight < 0:
			bad("health: min_calls and prior_weight can't be negative")
		case h.Degraded.SuccessBelow < 0 || h.Degraded.SuccessBelow >= 1:
			bad("health: degraded.success_below must be in [0, 1)")
		case h.Degraded.UnknownAbove != nil && (*h.Degraded.UnknownAbove < 0 || *h.Degraded.UnknownAbove >= 1):
			bad("health: degraded.unknown_above must be in [0, 1)")
		case h.Degraded.LatencyAbove < 0:
			bad("health: degraded.latency_above can't be negative")
		case h.RecoverMargin != nil && (*h.RecoverMargin < 0 || *h.RecoverMargin >= 0.5):
			bad("health: recover_margin must be in [0, 0.5)")
		case h.LateEventQuarantine < 0:
			bad("health: late_event_quarantine can't be negative")
		}
	}
}

func seenRail(order []string, r string) bool { return slices.Contains(order, r) }

// validatePricing checks that every priced route exists and that each
// schedule prices every transfer (T§10.3).
func (c *Config) validatePricing(bad func(string, ...any)) {
	for _, name := range slices.Sorted(maps.Keys(c.Pricing)) {
		b := c.bmw(name)
		if b.Name == "" {
			bad("pricing: no bank middleware %q", name)
			continue
		}
		for _, rail := range slices.Sorted(maps.Keys(c.Pricing[name])) {
			if !slices.Contains(b.Rails, rail) {
				bad("pricing: %s has no rail %q", name, rail)
			}
			if err := c.Pricing[name][rail].Validate(); err != nil {
				for _, e := range splitJoined(err) {
					bad("pricing: %s %s: %v", name, rail, e)
				}
			}
		}
	}
}

// splitJoined lists the errors an errors.Join holds, so each is its own
// problem.
func splitJoined(err error) []error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		return j.Unwrap()
	}
	return []error{err}
}

func (c *Config) bmw(name string) BankMiddleware {
	for _, b := range c.BankMiddlewares {
		if b.Name == name {
			return b
		}
	}
	return BankMiddleware{}
}
