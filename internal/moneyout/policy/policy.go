// Package policy is MOM's client routing policies (orchestrator T§7, O4):
// "client X only bank A for BIFAST until the end of the year", kept in
// MOM's database, changed by `money-out-middleware policy add|retire` with
// who and why, and cached in every instance (Cache). This package is the
// pure part: what a policy says, what makes one valid, which apply to a
// transfer and in what order, and which two conflict. Routing applies them
// in O4.2; the store and its events are service.Policies.
package policy

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"fintech-ledger-playground/internal/moneyout/contract"
)

// Kind is what a policy does to the routes it names (T§7.1).
type Kind string

const (
	Exclude Kind = "exclude" // never these routes; beats everything
	Pin     Kind = "pin"     // only these routes (Mode says how strictly)
	Prefer  Kind = "prefer"  // these first
)

// Mode is a pin's strictness: hard never uses another route; soft uses
// others only when every pinned route is down.
type Mode string

const (
	Hard Mode = "hard"
	Soft Mode = "soft"
)

// OnUnavailable is what a hard pin does when every pinned route is down
// (Q2): defer up to the class deadline (the default), or fail now.
type OnUnavailable string

const (
	Defer OnUnavailable = "defer"
	Fail  OnUnavailable = "fail"
)

// Scope narrows when a policy applies (T§7.1 `match`); an empty field
// matches every transfer. Amounts are in minor units, inclusive, in the
// currency of routing.yaml.
type Scope struct {
	BeneficiaryBank string `json:"beneficiary_bank,omitempty"`
	ServiceClass    string `json:"service_class,omitempty"`
	AmountMin       *int64 `json:"amount_min,omitempty"`
	AmountMax       *int64 `json:"amount_max,omitempty"`
}

// Policy is one row of client_policies (T§10.1). An empty BankMiddlewares
// or Rails means any. Rows are retired, never deleted.
type Policy struct {
	ID              string        `json:"policy_id"`
	ClientID        string        `json:"client_id"`
	Kind            Kind          `json:"kind"`
	Mode            Mode          `json:"mode,omitempty"`
	BankMiddlewares []string      `json:"bank_middlewares"`
	Rails           []string      `json:"rails"`
	Match           Scope         `json:"match"`
	OnUnavailable   OnUnavailable `json:"on_unavailable,omitempty"`
	ValidFrom       time.Time     `json:"valid_from"`
	ValidUntil      time.Time     `json:"valid_until"`
	Reason          string        `json:"reason"` // journaled and stored; never logged
	CreatedBy       string        `json:"created_by"`
	CreatedAt       time.Time     `json:"created_at"`
	RetiredAt       time.Time     `json:"retired_at,omitzero"`
	RetiredBy       string        `json:"retired_by,omitempty"`
	RetireReason    string        `json:"retire_reason,omitempty"` // as Reason
	Version         int64         `json:"version"`
}

// Retired says whether an operator retired the policy.
func (p Policy) Retired() bool { return !p.RetiredAt.IsZero() }

// Live says whether the policy applies at t: not retired, and
// valid_from <= t < valid_until.
func (p Policy) Live(t time.Time) bool {
	return !p.Retired() && !t.Before(p.ValidFrom) && t.Before(p.ValidUntil)
}

// Names says whether the policy names the route (an empty list is any).
func (p Policy) Names(bankMiddleware, rail string) bool {
	return (len(p.BankMiddlewares) == 0 || slices.Contains(p.BankMiddlewares, bankMiddleware)) &&
		(len(p.Rails) == 0 || slices.Contains(p.Rails, rail))
}

// Route is a bank middleware and one of its rails in routing.yaml.
type Route struct{ BankMiddleware, Rail string }

// Env is what Validate checks a policy against.
type Env struct {
	Now     time.Time
	MaxDays int     // MOM_POLICY_MAX_DAYS: the furthest valid_until from now
	Routes  []Route // every route routing.yaml has
}

// Error is a policy the operator must correct. Reason is the catalog's
// (transfer.policy_change denied): invalid_input or reason_required. The
// message never repeats the reason text.
type Error struct{ Reason, Msg string }

func (e *Error) Error() string { return "policy: " + e.Msg }

var (
	clientIDPattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`) // as origin.client_id (contract)
	bankCodePattern = regexp.MustCompile(`^[0-9]{3}$`)         // as beneficiary.bank_code
)

// Validate checks p as `policy add` would store it and returns it in
// canonical form: the reason trimmed, the route lists sorted without
// duplicates, valid_from and created_at defaulted to env.Now, and a hard
// pin's on_unavailable defaulted to defer (Q2).
func Validate(p Policy, env Env) (Policy, error) {
	bad := func(format string, a ...any) (Policy, error) {
		return Policy{}, &Error{Reason: "invalid_input", Msg: fmt.Sprintf(format, a...)}
	}
	p.Reason = strings.TrimSpace(p.Reason)
	p.BankMiddlewares, p.Rails = canonical(p.BankMiddlewares), canonical(p.Rails)
	if p.ValidFrom.IsZero() {
		p.ValidFrom = env.Now
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = env.Now
	}
	if p.Kind == Pin && p.Mode == Hard && p.OnUnavailable == "" {
		p.OnUnavailable = Defer
	}
	switch {
	case p.CreatedBy == "" || utf8.RuneCountInString(p.CreatedBy) > 100:
		return bad("--by must be 1-100 characters")
	case !clientIDPattern.MatchString(p.ClientID):
		return bad("--client must be 1-64 of [a-z0-9_-]")
	case p.Kind != Pin && p.Kind != Prefer && p.Kind != Exclude:
		return bad("--kind must be pin, prefer or exclude")
	case p.Kind == Pin && p.Mode != Hard && p.Mode != Soft:
		return bad("a pin needs --mode hard or soft")
	case p.Kind != Pin && p.Mode != "":
		return bad("--mode is only for a pin")
	case p.Kind == Pin && p.Mode == Hard && p.OnUnavailable != Defer && p.OnUnavailable != Fail:
		return bad("--on-unavailable must be defer or fail")
	case !(p.Kind == Pin && p.Mode == Hard) && p.OnUnavailable != "":
		return bad("--on-unavailable is only for a hard pin")
	case p.ValidUntil.IsZero():
		return bad("--valid-until is required")
	case !p.ValidUntil.After(env.Now):
		return bad("--valid-until must be in the future")
	case p.ValidUntil.After(env.Now.Add(time.Duration(env.MaxDays) * 24 * time.Hour)):
		return bad("--valid-until must be at most %d days away (MOM_POLICY_MAX_DAYS)", env.MaxDays)
	case !p.ValidFrom.Before(p.ValidUntil):
		return bad("--valid-from must be before --valid-until")
	case len(p.BankMiddlewares) == 0 && len(p.Rails) == 0:
		return bad("name at least one of --bank-middlewares or --rails")
	case p.Match.BeneficiaryBank != "" && !bankCodePattern.MatchString(p.Match.BeneficiaryBank):
		return bad("--beneficiary-bank must be a 3-digit bank code")
	case p.Match.ServiceClass != "" && !slices.Contains(contract.ServiceClasses, p.Match.ServiceClass):
		return bad("--service-class must be one of %s", strings.Join(contract.ServiceClasses, ", "))
	case p.Match.AmountMin != nil && *p.Match.AmountMin < 0, p.Match.AmountMax != nil && *p.Match.AmountMax < 0:
		return bad("amounts must not be negative")
	case p.Match.AmountMin != nil && p.Match.AmountMax != nil && *p.Match.AmountMin > *p.Match.AmountMax:
		return bad("--amount-min must not be above --amount-max")
	}
	for _, b := range p.BankMiddlewares {
		if !slices.ContainsFunc(env.Routes, func(r Route) bool { return r.BankMiddleware == b }) {
			return bad("%s isn't a bank middleware in routing.yaml", b)
		}
	}
	for _, rail := range p.Rails {
		if !slices.ContainsFunc(env.Routes, func(r Route) bool { return r.Rail == rail }) {
			return bad("%s isn't a rail in routing.yaml", rail)
		}
	}
	if !slices.ContainsFunc(env.Routes, func(r Route) bool { return p.Names(r.BankMiddleware, r.Rail) }) {
		return bad("the bank middlewares and rails named make no route in routing.yaml")
	}
	if n := utf8.RuneCountInString(p.Reason); n < 10 || n > 500 {
		return Policy{}, &Error{Reason: "reason_required", Msg: "--reason must be 10-500 characters"}
	}
	return p, nil
}

func canonical(list []string) []string {
	out := slices.Clone(list)
	slices.Sort(out)
	return slices.Compact(out)
}

// Request is what a policy's scope is matched against: one transfer.
type Request struct {
	ClientID        string
	BeneficiaryBank string
	Amount          int64 // minor units
	ServiceClass    string
}

// Applies says whether p applies to r at t: the transfer's client, live,
// and within its scope. A transfer without a client gets no policy.
func (p Policy) Applies(r Request, t time.Time) bool {
	s := p.Match
	return r.ClientID != "" && p.ClientID == r.ClientID && p.Live(t) &&
		(s.BeneficiaryBank == "" || s.BeneficiaryBank == r.BeneficiaryBank) &&
		(s.ServiceClass == "" || s.ServiceClass == r.ServiceClass) &&
		(s.AmountMin == nil || r.Amount >= *s.AmountMin) &&
		(s.AmountMax == nil || r.Amount <= *s.AmountMax)
}

var precedence = map[Kind]int{Exclude: 0, Pin: 1, Prefer: 2}

// Match returns the policies of ps that apply to r at t in T§7.1's
// precedence: exclude, then pin, then prefer; within a kind the oldest
// first (then by id), so the order never depends on how rows were read.
func Match(ps []Policy, r Request, t time.Time) []Policy {
	var out []Policy
	for _, p := range ps {
		if p.Applies(r, t) {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(a, b Policy) int {
		if d := precedence[a.Kind] - precedence[b.Kind]; d != 0 {
			return d
		}
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// Conflicts says whether a and b can't both stand (T§7.1): two pins of the
// same client, neither retired, whose validity and scope overlap, that
// would treat a transfer differently (other routes, mode or
// on_unavailable). Prefers and excludes add up, and a pin and an exclude
// resolve by precedence, so those never conflict.
func Conflicts(a, b Policy) bool {
	if a.Kind != Pin || b.Kind != Pin || a.ClientID != b.ClientID || a.Retired() || b.Retired() ||
		!a.ValidFrom.Before(b.ValidUntil) || !b.ValidFrom.Before(a.ValidUntil) || !overlap(a.Match, b.Match) {
		return false
	}
	return !slices.Equal(canonical(a.BankMiddlewares), canonical(b.BankMiddlewares)) ||
		!slices.Equal(canonical(a.Rails), canonical(b.Rails)) || a.Mode != b.Mode || a.OnUnavailable != b.OnUnavailable
}

// overlap says whether some transfer is in both scopes.
func overlap(a, b Scope) bool {
	differ := func(x, y string) bool { return x != "" && y != "" && x != y }
	if differ(a.BeneficiaryBank, b.BeneficiaryBank) || differ(a.ServiceClass, b.ServiceClass) {
		return false
	}
	lo := func(s Scope) int64 {
		if s.AmountMin == nil {
			return 0
		}
		return *s.AmountMin
	}
	hi := func(s Scope) int64 {
		if s.AmountMax == nil {
			return 1<<63 - 1
		}
		return *s.AmountMax
	}
	return max(lo(a), lo(b)) <= min(hi(a), hi(b))
}
