package policy_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/policy"
)

var (
	now    = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	routes = []policy.Route{{BankMiddleware: "bank-middleware-a", Rail: "BIFAST"}, {BankMiddleware: "bank-middleware-a", Rail: "RTOL"},
		{BankMiddleware: "bank-middleware-c", Rail: "BIFAST"}, {BankMiddleware: "bank-middleware-d", Rail: "BIFAST"},
		{BankMiddleware: "bank-middleware-d", Rail: "SKNBI"}}
	env = policy.Env{Now: now, MaxDays: 90, Routes: routes}
)

func i64(v int64) *int64 { return &v }

// hardPin is T§7.1's example: payments uses only bank A for BIFAST until
// the end of the year.
func hardPin() policy.Policy {
	return policy.Policy{ClientID: "payments", Kind: policy.Pin, Mode: policy.Hard, BankMiddlewares: []string{"bank-middleware-a"},
		Rails: []string{"BIFAST"}, OnUnavailable: policy.Defer, ValidUntil: now.Add(19 * 24 * time.Hour),
		Reason: "bank A contract for payments until year end", CreatedBy: "ops-alice"}
}

// T§7.1, O4.1 Step 1: what an operator must correct is refused with the
// catalog's reason (transfer.policy_change): invalid_input, or
// reason_required for the reason text.
func TestPolicyValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*policy.Policy)
		reason string // "" = valid
	}{
		{"the TRD's example", func(*policy.Policy) {}, ""},
		{"soft pin", func(p *policy.Policy) { p.Mode, p.OnUnavailable = policy.Soft, "" }, ""},
		{"prefer with rails only", func(p *policy.Policy) {
			p.Kind, p.Mode, p.OnUnavailable, p.BankMiddlewares = policy.Prefer, "", "", nil
		}, ""},
		{"exclude a bank", func(p *policy.Policy) {
			p.Kind, p.Mode, p.OnUnavailable, p.Rails = policy.Exclude, "", "", nil
		}, ""},
		{"hard pin without on_unavailable defers", func(p *policy.Policy) { p.OnUnavailable = "" }, ""},
		{"narrowed by bank, class and amount", func(p *policy.Policy) {
			p.Match = policy.Scope{BeneficiaryBank: "022", ServiceClass: "instant", AmountMin: i64(0), AmountMax: i64(250_000_000)}
		}, ""},
		{"expiry exactly 90 days away", func(p *policy.Policy) { p.ValidUntil = now.Add(90 * 24 * time.Hour) }, ""},

		{"missing reason", func(p *policy.Policy) { p.Reason = "" }, "reason_required"},
		{"reason under 10 characters after trimming", func(p *policy.Policy) { p.Reason = "  too short  " }, "reason_required"},
		{"reason over 500 characters", func(p *policy.Policy) { p.Reason = strings.Repeat("x", 501) }, "reason_required"},
		{"no --by", func(p *policy.Policy) { p.CreatedBy = "" }, "invalid_input"},
		{"--by over 100 characters", func(p *policy.Policy) { p.CreatedBy = strings.Repeat("a", 101) }, "invalid_input"},
		{"client id not [a-z0-9_-]", func(p *policy.Policy) { p.ClientID = "Payments" }, "invalid_input"},
		{"no client", func(p *policy.Policy) { p.ClientID = "" }, "invalid_input"},
		{"unknown kind", func(p *policy.Policy) { p.Kind = "force" }, "invalid_input"},
		{"pin without a mode", func(p *policy.Policy) { p.Mode = "" }, "invalid_input"},
		{"mode on a prefer", func(p *policy.Policy) { p.Kind, p.OnUnavailable = policy.Prefer, "" }, "invalid_input"},
		{"on_unavailable on a soft pin", func(p *policy.Policy) { p.Mode = policy.Soft }, "invalid_input"},
		{"unknown on_unavailable", func(p *policy.Policy) { p.OnUnavailable = "retry" }, "invalid_input"},
		{"no expiry", func(p *policy.Policy) { p.ValidUntil = time.Time{} }, "invalid_input"},
		{"expiry in the past", func(p *policy.Policy) { p.ValidUntil = now.Add(-time.Minute) }, "invalid_input"},
		{"expiry over 90 days away", func(p *policy.Policy) { p.ValidUntil = now.Add(90*24*time.Hour + time.Second) }, "invalid_input"},
		{"valid_from not before valid_until", func(p *policy.Policy) { p.ValidFrom = p.ValidUntil }, "invalid_input"},
		{"unknown bank middleware", func(p *policy.Policy) { p.BankMiddlewares = []string{"bank-middleware-z"} }, "invalid_input"},
		{"unknown rail", func(p *policy.Policy) { p.Rails = []string{"SWIFT"} }, "invalid_input"},
		{"a bank and rail that make no route", func(p *policy.Policy) { p.Rails = []string{"SKNBI"} }, "invalid_input"},
		{"names no route at all", func(p *policy.Policy) { p.BankMiddlewares, p.Rails = nil, nil }, "invalid_input"},
		{"bad beneficiary bank", func(p *policy.Policy) { p.Match.BeneficiaryBank = "22" }, "invalid_input"},
		{"unknown service class", func(p *policy.Policy) { p.Match.ServiceClass = "express" }, "invalid_input"},
		{"amount range upside down", func(p *policy.Policy) { p.Match.AmountMin, p.Match.AmountMax = i64(10), i64(9) }, "invalid_input"},
		{"negative amount", func(p *policy.Policy) { p.Match.AmountMin = i64(-1) }, "invalid_input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := hardPin()
			tc.change(&p)
			got, err := policy.Validate(p, env)
			if tc.reason == "" {
				if err != nil {
					t.Fatalf("Validate = %v, want valid", err)
				}
				if got.ValidFrom.IsZero() || got.CreatedAt.IsZero() {
					t.Errorf("valid_from %v, created_at %v: defaults to now", got.ValidFrom, got.CreatedAt)
				}
				if got.Kind == policy.Pin && got.Mode == policy.Hard && got.OnUnavailable != policy.Defer && p.OnUnavailable == "" {
					t.Errorf("on_unavailable = %q, want defer by default (Q2)", got.OnUnavailable)
				}
				return
			}
			var pe *policy.Error
			if !errors.As(err, &pe) || pe.Reason != tc.reason {
				t.Fatalf("Validate = %v, want reason %s", err, tc.reason)
			}
			if strings.Contains(err.Error(), "bank A contract") {
				t.Errorf("the error repeats the reason text: %v", err)
			}
		})
	}
}

// Validate keeps a canonical form: lists sorted without duplicates and the
// reason trimmed, so two policies naming the same routes compare equal.
func TestPolicyValidateNormalizes(t *testing.T) {
	p := hardPin()
	p.BankMiddlewares = []string{"bank-middleware-d", "bank-middleware-a", "bank-middleware-d"}
	p.Reason = "  bank A contract for payments until year end \n"
	got, err := policy.Validate(p, env)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.BankMiddlewares, ",") != "bank-middleware-a,bank-middleware-d" || got.Reason != "bank A contract for payments until year end" {
		t.Fatalf("normalized = %v %q", got.BankMiddlewares, got.Reason)
	}
}

func req() policy.Request {
	return policy.Request{ClientID: "payments", BeneficiaryBank: "022", Amount: 1_000_000, ServiceClass: "instant"}
}

// T§7.1: exclude beats everything, then pin, then prefer, whatever order
// the rows were read in; ties keep the oldest first.
func TestPolicyPrecedence(t *testing.T) {
	mk := func(id string, k policy.Kind, created time.Duration) policy.Policy {
		p := policy.Policy{ID: id, ClientID: "payments", Kind: k, BankMiddlewares: []string{"bank-middleware-a"},
			ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour), CreatedAt: now.Add(created)}
		if k == policy.Pin {
			p.Mode = policy.Soft
		}
		return p
	}
	ps := []policy.Policy{mk("p2", policy.Prefer, -time.Minute), mk("p1", policy.Pin, 0), mk("e2", policy.Exclude, 0),
		mk("p3", policy.Prefer, -2*time.Minute), mk("e1", policy.Exclude, -time.Minute)}
	var got []string
	for _, p := range policy.Match(ps, req(), now) {
		got = append(got, p.ID)
	}
	if strings.Join(got, ",") != "e1,e2,p1,p3,p2" {
		t.Fatalf("Match order = %v, want e1,e2,p1,p3,p2", got)
	}
}

// Match keeps only the client's policies that are live at that moment and
// whose match narrows to the transfer; a transfer without a client gets
// none.
func TestPolicyMatch(t *testing.T) {
	base := policy.Policy{ID: "x", ClientID: "payments", Kind: policy.Prefer, Rails: []string{"BIFAST"},
		ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour)}
	for _, tc := range []struct {
		name   string
		change func(*policy.Policy, *policy.Request)
		want   bool
	}{
		{"applies", func(*policy.Policy, *policy.Request) {}, true},
		{"another client", func(p *policy.Policy, _ *policy.Request) { p.ClientID = "refunds" }, false},
		{"a transfer without a client", func(p *policy.Policy, r *policy.Request) { r.ClientID = "" }, false},
		{"not yet valid", func(p *policy.Policy, _ *policy.Request) { p.ValidFrom = now.Add(time.Second) }, false},
		{"valid from exactly now", func(p *policy.Policy, _ *policy.Request) { p.ValidFrom = now }, true},
		{"expired", func(p *policy.Policy, _ *policy.Request) { p.ValidUntil = now }, false},
		{"retired", func(p *policy.Policy, _ *policy.Request) { p.RetiredAt = now.Add(-time.Second) }, false},
		{"beneficiary bank matches", func(p *policy.Policy, _ *policy.Request) { p.Match.BeneficiaryBank = "022" }, true},
		{"beneficiary bank differs", func(p *policy.Policy, _ *policy.Request) { p.Match.BeneficiaryBank = "014" }, false},
		{"class differs", func(p *policy.Policy, _ *policy.Request) { p.Match.ServiceClass = "standard" }, false},
		{"amount at the inclusive minimum", func(p *policy.Policy, _ *policy.Request) { p.Match.AmountMin = i64(1_000_000) }, true},
		{"amount below the minimum", func(p *policy.Policy, _ *policy.Request) { p.Match.AmountMin = i64(1_000_001) }, false},
		{"amount at the inclusive maximum", func(p *policy.Policy, _ *policy.Request) { p.Match.AmountMax = i64(1_000_000) }, true},
		{"amount above the maximum", func(p *policy.Policy, _ *policy.Request) { p.Match.AmountMax = i64(999_999) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, r := base, req()
			tc.change(&p, &r)
			if got := len(policy.Match([]policy.Policy{p}, r, now)) == 1; got != tc.want {
				t.Fatalf("applies = %v, want %v", got, tc.want)
			}
		})
	}
}

// T§7.1: two pins of the same client whose scope and validity overlap
// conflict when they'd send a transfer to different routes (a pin to A and
// a pin to C), so the outcome never depends on which row was read first.
// Prefers and excludes add up and never conflict.
func TestPolicyConflicts(t *testing.T) {
	a := hardPin()
	a.ValidFrom = now
	for _, tc := range []struct {
		name   string
		change func(*policy.Policy)
		want   bool
	}{
		{"a pin to A and a pin to C", func(b *policy.Policy) { b.BankMiddlewares = []string{"bank-middleware-c"} }, true},
		{"the same pin again", func(*policy.Policy) {}, false},
		{"same routes, soft instead of hard", func(b *policy.Policy) { b.Mode, b.OnUnavailable = policy.Soft, "" }, true},
		{"same routes, fail instead of defer", func(b *policy.Policy) { b.OnUnavailable = policy.Fail }, true},
		{"another client", func(b *policy.Policy) { b.ClientID, b.BankMiddlewares = "refunds", []string{"bank-middleware-c"} }, false},
		{"a prefer of C", func(b *policy.Policy) {
			b.Kind, b.Mode, b.OnUnavailable, b.BankMiddlewares = policy.Prefer, "", "", []string{"bank-middleware-c"}
		}, false},
		{"an exclude of A", func(b *policy.Policy) { b.Kind, b.Mode, b.OnUnavailable = policy.Exclude, "", "" }, false},
		{"validity doesn't overlap", func(b *policy.Policy) {
			b.BankMiddlewares, b.ValidFrom, b.ValidUntil = []string{"bank-middleware-c"}, a.ValidUntil, a.ValidUntil.Add(time.Hour)
		}, false},
		{"another class", func(b *policy.Policy) {
			b.BankMiddlewares, b.Match.ServiceClass = []string{"bank-middleware-c"}, "standard"
		}, true}, // a has no class: it covers every class
		{"both narrowed to different classes", func(b *policy.Policy) {
			b.BankMiddlewares, b.Match.ServiceClass = []string{"bank-middleware-c"}, "standard"
		}, false},
		{"amount ranges apart", func(b *policy.Policy) {
			b.BankMiddlewares, b.Match.AmountMin = []string{"bank-middleware-c"}, i64(100_000_001)
		}, false},
		{"different beneficiary banks", func(b *policy.Policy) {
			b.BankMiddlewares, b.Match.BeneficiaryBank = []string{"bank-middleware-c"}, "014"
		}, false},
		{"retired", func(b *policy.Policy) {
			b.BankMiddlewares, b.RetiredAt = []string{"bank-middleware-c"}, now
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := a
			switch tc.name {
			case "both narrowed to different classes":
				a.Match.ServiceClass = "instant"
			case "amount ranges apart":
				a.Match.AmountMax = i64(100_000_000)
			case "different beneficiary banks":
				a.Match.BeneficiaryBank = "022"
			}
			b := a
			tc.change(&b)
			if got := policy.Conflicts(a, b); got != tc.want {
				t.Fatalf("Conflicts = %v, want %v", got, tc.want)
			}
			if got := policy.Conflicts(b, a); got != tc.want {
				t.Fatalf("Conflicts (reversed) = %v, want %v", got, tc.want)
			}
		})
	}
}
