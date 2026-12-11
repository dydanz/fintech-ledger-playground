package routing

import "context"

// The scorers of T§8.3.
func init() {
	RegisterScorer("home_bank", func(c *Config, _ Deps) (Scorer, error) { return homeBankScorer{c}, nil })
}

// homeBankScorer prefers the bank middleware whose own bank is the
// beneficiary's: 1 for its candidates, 0 for the others. It was routing
// v1's intrabank_preference rule, which moved those candidates to the
// front keeping every candidate and their order; with weight 1 and no other
// scorer, the stable ordering gives exactly that (T§8.2).
type homeBankScorer struct{ cfg *Config }

func (homeBankScorer) Name() string { return "home_bank" }

func (s homeBankScorer) Score(_ context.Context, req Request, c Candidate) (Component, string) {
	if b := s.cfg.bmw(c.BankMiddleware); b.HomeBank != "" && b.HomeBank == req.BankCode {
		return 1, "home_bank_preferred"
	}
	return 0, ""
}
