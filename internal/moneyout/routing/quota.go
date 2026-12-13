package routing

import "context"

func init() {
	RegisterDep(RuleQuota, func(c *Config, d Deps) (Filter, error) { return quotaFilter{c, d.Usage}, nil })
}

// RuleQuota is the filter route_quota (orchestrator O5.6, T§9.7).
const RuleQuota = "route_quota"

// ReasonQuotaExhausted is route_quota's reason: the route's daily cap
// can't take this transfer.
const ReasonQuotaExhausted = "quota_exhausted"

// quotaFilter drops a route whose daily quota (routing.yaml
// bank_middlewares[].quota) can't take one more attempt of the transfer's
// amount, by today's usage in the instance's snapshot. The snapshot lags by
// up to a refresh: the dispatcher's claim enforces the cap exactly, in the
// transaction that counts the attempt (repository.ClaimUsage), and skips
// to the next route when it's used up meanwhile (Review Focus 6). Unlike
// health_gate it can empty the list: sending more than the source account
// holds fails at the bank anyway (INSUFFICIENT_SOURCE_FUNDS).
type quotaFilter struct {
	cfg   *Config
	usage UsageView
}

func (quotaFilter) Name() string { return RuleQuota }

func (f quotaFilter) Apply(_ context.Context, req Request, in []Candidate) ([]Candidate, []Decision) {
	return filter(RuleQuota, in, func(c Candidate) (bool, string) {
		q, ok := f.cfg.QuotaOf(c.BankMiddleware, c.Rail)
		if !ok {
			return true, ""
		}
		var count, amount int64
		if f.usage != nil {
			count, amount = f.usage.DayUsage(c.BankMiddleware, c.Rail, req.Now)
		}
		return q.Allows(count, amount, req.Amount), ReasonQuotaExhausted
	})
}
