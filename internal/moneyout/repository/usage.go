package repository

import (
	"context"
	"fmt"
	"time"
)

// RouteUsage is a route's count and amount over a period of
// route_usage_daily (orchestrator O3.1).
type RouteUsage struct {
	BankMiddleware string
	Rail           string
	Count          int64
	Amount         int64 // minor units of the transfers' currency
}

// UsageCap is a route's daily quota (orchestrator O5.6, T§9.7): 0 is no
// cap.
type UsageCap struct {
	Count  int64
	Amount int64 // minor units
}

// ClaimUsage counts one attempt of amount on the route, on the WIB business
// date of at, in the transaction that claims the attempt (T§9.7, planning
// change 6), unless that would take the date's count or amount over limit:
// then nothing is counted and ok is false (O5.6). It returns that date, and
// how many attempts the route had already carried in the date's WIB
// calendar month: the count a volume tier is priced on (T§6.1). Two claims
// racing on one route are ordered by the row's lock, and the second judges
// the cap on the first's count (Review Focus 6: one gets the last of the
// quota, the other is refused); both may be priced on the same month count.
func (x *Tx) ClaimUsage(ctx context.Context, bankMiddleware, rail string, amount int64, at time.Time, limit UsageCap) (day time.Time, monthBefore int64, ok bool, err error) {
	err = x.tx.QueryRow(ctx, `SELECT d, (SELECT coalesce(sum(count), 0) FROM route_usage_daily
			WHERE bank_middleware = $1 AND rail = $2 AND business_date >= date_trunc('month', d)::date AND business_date <= d)::bigint
		FROM (SELECT ($3::timestamptz AT TIME ZONE 'Asia/Jakarta')::date AS d) x`, bankMiddleware, rail, at).Scan(&day, &monthBefore)
	if err != nil {
		return time.Time{}, 0, false, fmt.Errorf("read route usage: %w", err)
	}
	// The insert's own row is judged by the SELECT's WHERE; a row already
	// there (or inserted meanwhile by a claim this one waited for) by the
	// update's, on its latest version.
	tag, err := x.tx.Exec(ctx, `INSERT INTO route_usage_daily (bank_middleware, rail, business_date, count, amount)
		SELECT $1, $2, $3, 1, $4 WHERE ($5::bigint = 0 OR 1 <= $5) AND ($6::bigint = 0 OR $4 <= $6)
		ON CONFLICT (bank_middleware, rail, business_date) DO UPDATE
		SET count = route_usage_daily.count + 1, amount = route_usage_daily.amount + EXCLUDED.amount
		WHERE ($5::bigint = 0 OR route_usage_daily.count + 1 <= $5) AND ($6::bigint = 0 OR route_usage_daily.amount + EXCLUDED.amount <= $6)`,
		bankMiddleware, rail, day, amount, limit.Count, limit.Amount)
	if err != nil {
		return time.Time{}, 0, false, fmt.Errorf("count route usage: %w", err)
	}
	return day, monthBefore, tag.RowsAffected() == 1, nil
}

// UnclaimUsage takes back a claim this transaction made and didn't use (the
// route's breaker then refused the attempt): one attempt of amount on day.
func (x *Tx) UnclaimUsage(ctx context.Context, bankMiddleware, rail string, day time.Time, amount int64) error {
	if _, err := x.tx.Exec(ctx, `UPDATE route_usage_daily SET count = count - 1, amount = amount - $4
		WHERE bank_middleware = $1 AND rail = $2 AND business_date = $3`, bankMiddleware, rail, day, amount); err != nil {
		return fmt.Errorf("uncount route usage: %w", err)
	}
	return nil
}

// ReleaseUsage gives back the usage an attempt counted, once: when it
// failed without reaching the bank (planning change 6), so a transfer that
// provably never left doesn't use up a volume tier or a quota. It clears
// the attempt's usage_date in the same statement, so a second call does
// nothing. released is false when there was nothing to give back.
func (x *Tx) ReleaseUsage(ctx context.Context, transferID string, attemptNo int, amount int64) (released bool, err error) {
	tag, err := x.tx.Exec(ctx, `WITH a AS (
			UPDATE attempts n SET usage_date = NULL FROM attempts o
			WHERE n.transfer_id = $1 AND n.attempt_no = $2 AND o.transfer_id = n.transfer_id AND o.attempt_no = n.attempt_no
				AND o.usage_date IS NOT NULL
			RETURNING n.bank_middleware, n.rail, o.usage_date)
		UPDATE route_usage_daily u SET count = u.count - 1, amount = u.amount - $3
		FROM a WHERE u.bank_middleware = a.bank_middleware AND u.rail = a.rail AND u.business_date = a.usage_date`, transferID, attemptNo, amount)
	if err != nil {
		return false, fmt.Errorf("release route usage: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// SumRouteUsage is each route's usage from from to to, both WIB business
// dates, inclusive.
func (s *Store) SumRouteUsage(ctx context.Context, from, to time.Time) ([]RouteUsage, error) {
	rows, err := s.db.Query(ctx, `SELECT bank_middleware, rail, sum(count)::bigint, sum(amount)::bigint FROM route_usage_daily
		WHERE business_date BETWEEN $1::date AND $2::date GROUP BY 1, 2 ORDER BY 1, 2`, from.Format(time.DateOnly), to.Format(time.DateOnly))
	if err != nil {
		return nil, fmt.Errorf("sum route usage: %w", err)
	}
	defer rows.Close()
	var out []RouteUsage
	for rows.Next() {
		var u RouteUsage
		if err := rows.Scan(&u.BankMiddleware, &u.Rail, &u.Count, &u.Amount); err != nil {
			return nil, fmt.Errorf("sum route usage: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
