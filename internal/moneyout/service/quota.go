package service

import (
	"context"
	"sync"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// quotaLog logs transfer.quota (orchestrator O5.6, T§9.7) once per route
// and WIB business date in each of the instance's router and dispatcher,
// not once per transfer that found the quota used up.
type quotaLog struct {
	mu   sync.Mutex
	seen map[routing.Candidate]time.Time // the business date last logged
}

func newQuotaLog() *quotaLog { return &quotaLog{seen: map[routing.Candidate]time.Time{}} }

// first says whether day is new for the route, and records it.
func (l *quotaLog) first(c routing.Candidate, day time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if last, ok := l.seen[c]; ok && last.Equal(day) {
		return false
	}
	l.seen[c] = day
	return true
}

// note is the route's transfer.quota for after the transaction: step is
// where the quota was found used up (route: the router's route_quota
// filter, on the instance's snapshot; claim: the dispatcher's claim, on
// route_usage_daily itself). Nothing when it was logged for this date.
func (l *quotaLog) note(c routing.Candidate, q routing.Quota, day time.Time, step string) note {
	return func(ctx context.Context) {
		if !l.first(c, day) {
			return
		}
		logger.FromContext(ctx).WarnContext(ctx, "route quota used up", "event", "transfer.quota", "outcome", "failure",
			"reason", routing.ReasonQuotaExhausted, "bank_middleware", c.BankMiddleware, "rail", c.Rail, "step", step,
			"business_date", day.Format(time.DateOnly), "daily_count", q.DailyCount, "daily_amount", q.DailyAmount)
	}
}

// businessDate is t's WIB business date (P§3.7), as route_usage_daily
// counts it.
func businessDate(t time.Time) time.Time {
	w := t.In(WIB)
	return time.Date(w.Year(), w.Month(), w.Day(), 0, 0, 0, 0, time.UTC)
}
