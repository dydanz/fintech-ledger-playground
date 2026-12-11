package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// What the route_stats job has counted of an attempt (attempts.stats_folded,
// migration 008).
const (
	FoldedCall        int16 = 1 // dispatched
	FoldedFirstAnswer int16 = 2 // its first answer
	FoldedFinal       int16 = 4 // SUCCEEDED or FAILED: nothing changes after it
	FoldedUnknown     int16 = 8 // it became UNKNOWN
	FoldedAll               = FoldedCall | FoldedFirstAnswer | FoldedFinal | FoldedUnknown
)

// StatsAttempt is what the route_stats job reads of an attempt.
type StatsAttempt struct {
	TransferID     string
	AttemptNo      int
	BankMiddleware string
	Rail           string
	Status         string
	Reason         string
	ReachedBank    bool
	CreatedAt      time.Time
	FirstAnswerAt  *time.Time
	UnknownAt      *time.Time
	FinalAt        *time.Time
	Folded         int16
}

// FoldMark is an attempt's new stats_folded.
type FoldMark struct {
	TransferID string
	AttemptNo  int
	Folded     int16
}

// RouteStatsRow is a delta to add to, or a sum of, route_stats rows.
type RouteStatsRow struct {
	BankMiddleware   string
	Rail             string
	Minute           time.Time
	Calls            int64
	Succeeded        int64
	FailedDefinitive int64
	FailedCounted    int64
	Unknown          int64
	FirstAnswerHist  []int64
	FinalHist        []int64
}

// ClaimUnfolded locks up to limit attempts with a change the job hasn't
// counted, oldest first. Rows another transaction holds are skipped: they
// are counted on a later run.
func (x *Tx) ClaimUnfolded(ctx context.Context, limit int) ([]StatsAttempt, error) {
	rows, err := x.tx.Query(ctx, `SELECT transfer_id::text, attempt_no, bank_middleware, rail, status, coalesce(reason, ''), reached_bank,
		created_at, first_answer_at, unknown_at, final_at, stats_folded
		FROM attempts
		WHERE stats_folded & 4 = 0 AND (stats_folded & 1 = 0
			OR (first_answer_at IS NOT NULL AND stats_folded & 2 = 0)
			OR (unknown_at IS NOT NULL AND stats_folded & 8 = 0)
			OR status IN ('SUCCEEDED', 'FAILED'))
		ORDER BY created_at LIMIT $1 FOR UPDATE SKIP LOCKED`, limit)
	if err != nil {
		return nil, fmt.Errorf("claim unfolded attempts: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (StatsAttempt, error) {
		var a StatsAttempt
		err := r.Scan(&a.TransferID, &a.AttemptNo, &a.BankMiddleware, &a.Rail, &a.Status, &a.Reason, &a.ReachedBank,
			&a.CreatedAt, &a.FirstAnswerAt, &a.UnknownAt, &a.FinalAt, &a.Folded)
		return a, err
	})
	if err != nil {
		return nil, fmt.Errorf("claim unfolded attempts: %w", err)
	}
	return out, nil
}

// AddRouteStats adds each delta to its route and minute's row.
func (x *Tx) AddRouteStats(ctx context.Context, deltas []RouteStatsRow) error {
	b := &pgx.Batch{}
	for _, d := range deltas {
		b.Queue(`INSERT INTO route_stats AS r (bank_middleware, rail, minute, calls, succeeded, failed_definitive, failed_counted, unknown,
				first_answer_hist, final_hist)
			VALUES ($1, $2, date_trunc('minute', $3::timestamptz), $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (bank_middleware, rail, minute) DO UPDATE SET
				calls = r.calls + EXCLUDED.calls, succeeded = r.succeeded + EXCLUDED.succeeded,
				failed_definitive = r.failed_definitive + EXCLUDED.failed_definitive,
				failed_counted = r.failed_counted + EXCLUDED.failed_counted, unknown = r.unknown + EXCLUDED.unknown,
				first_answer_hist = ARRAY(SELECT a + b FROM unnest(r.first_answer_hist, EXCLUDED.first_answer_hist) WITH ORDINALITY u(a, b, i) ORDER BY i),
				final_hist = ARRAY(SELECT a + b FROM unnest(r.final_hist, EXCLUDED.final_hist) WITH ORDINALITY u(a, b, i) ORDER BY i)`,
			d.BankMiddleware, d.Rail, d.Minute, d.Calls, d.Succeeded, d.FailedDefinitive, d.FailedCounted, d.Unknown,
			d.FirstAnswerHist, d.FinalHist)
	}
	if err := x.tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("add route stats: %w", err)
	}
	return nil
}

// MarkFolded records what the job has counted of each attempt.
func (x *Tx) MarkFolded(ctx context.Context, marks []FoldMark) error {
	if len(marks) == 0 {
		return nil
	}
	ids, nos, bits := make([]string, len(marks)), make([]int32, len(marks)), make([]int16, len(marks))
	for i, m := range marks {
		ids[i], nos[i], bits[i] = m.TransferID, int32(m.AttemptNo), m.Folded
	}
	if _, err := x.tx.Exec(ctx, `UPDATE attempts a SET stats_folded = m.folded
		FROM unnest($1::uuid[], $2::int[], $3::smallint[]) AS m(transfer_id, attempt_no, folded)
		WHERE a.transfer_id = m.transfer_id AND a.attempt_no = m.attempt_no`, ids, nos, bits); err != nil {
		return fmt.Errorf("mark folded: %w", err)
	}
	return nil
}

// PurgeRouteStats deletes rows older than before.
func (s *Store) PurgeRouteStats(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.db.Exec(ctx, `DELETE FROM route_stats WHERE minute < $1`, before)
	if err != nil {
		return 0, fmt.Errorf("purge route stats: %w", err)
	}
	return tag.RowsAffected(), nil
}

// RouteStatsSums is one route's sums over a recent window and over the
// whole period loaded.
type RouteStatsSums struct {
	Window, Period RouteStatsRow
}

// SumRouteStats sums each route's rows since periodFrom, and separately
// those since windowFrom.
func (s *Store) SumRouteStats(ctx context.Context, periodFrom, windowFrom time.Time, buckets int) (map[[2]string]*RouteStatsSums, error) {
	out := map[[2]string]*RouteStatsSums{}
	get := func(bmw, rail string) *RouteStatsSums {
		k := [2]string{bmw, rail}
		if out[k] == nil {
			out[k] = &RouteStatsSums{
				Window: RouteStatsRow{BankMiddleware: bmw, Rail: rail, FirstAnswerHist: make([]int64, buckets), FinalHist: make([]int64, buckets)},
				Period: RouteStatsRow{BankMiddleware: bmw, Rail: rail, FirstAnswerHist: make([]int64, buckets), FinalHist: make([]int64, buckets)},
			}
		}
		return out[k]
	}
	rows, err := s.db.Query(ctx, `SELECT bank_middleware, rail,
			coalesce(sum(calls) FILTER (WHERE minute >= $2), 0), coalesce(sum(succeeded) FILTER (WHERE minute >= $2), 0),
			coalesce(sum(failed_definitive) FILTER (WHERE minute >= $2), 0), coalesce(sum(failed_counted) FILTER (WHERE minute >= $2), 0),
			coalesce(sum(unknown) FILTER (WHERE minute >= $2), 0),
			sum(calls), sum(succeeded), sum(failed_definitive), sum(failed_counted), sum(unknown)
		FROM route_stats WHERE minute >= $1 GROUP BY 1, 2`, periodFrom, windowFrom)
	if err != nil {
		return nil, fmt.Errorf("sum route stats: %w", err)
	}
	for rows.Next() {
		var bmw, rail string
		var w, p RouteStatsRow
		if err := rows.Scan(&bmw, &rail, &w.Calls, &w.Succeeded, &w.FailedDefinitive, &w.FailedCounted, &w.Unknown,
			&p.Calls, &p.Succeeded, &p.FailedDefinitive, &p.FailedCounted, &p.Unknown); err != nil {
			rows.Close()
			return nil, fmt.Errorf("sum route stats: %w", err)
		}
		s := get(bmw, rail)
		w.BankMiddleware, w.Rail, w.FirstAnswerHist, w.FinalHist = bmw, rail, s.Window.FirstAnswerHist, s.Window.FinalHist
		p.BankMiddleware, p.Rail, p.FirstAnswerHist, p.FinalHist = bmw, rail, s.Period.FirstAnswerHist, s.Period.FinalHist
		s.Window, s.Period = w, p
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sum route stats: %w", err)
	}
	rows, err = s.db.Query(ctx, `SELECT bank_middleware, rail, i::int,
			coalesce(sum(f) FILTER (WHERE minute >= $2), 0), coalesce(sum(fin) FILTER (WHERE minute >= $2), 0), sum(f), sum(fin)
		FROM route_stats, unnest(first_answer_hist, final_hist) WITH ORDINALITY u(f, fin, i)
		WHERE minute >= $1 GROUP BY 1, 2, 3`, periodFrom, windowFrom)
	if err != nil {
		return nil, fmt.Errorf("sum route histograms: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var bmw, rail string
		var i int
		var wf, wfin, pf, pfin int64
		if err := rows.Scan(&bmw, &rail, &i, &wf, &wfin, &pf, &pfin); err != nil {
			return nil, fmt.Errorf("sum route histograms: %w", err)
		}
		if i < 1 || i > buckets {
			continue
		}
		s := get(bmw, rail)
		s.Window.FirstAnswerHist[i-1], s.Window.FinalHist[i-1] = wf, wfin
		s.Period.FirstAnswerHist[i-1], s.Period.FinalHist[i-1] = pf, pfin
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sum route histograms: %w", err)
	}
	return out, nil
}

// SumRouteStatsBetween sums each route's rows with from <= minute < to: the
// route health of a past window, for routing simulate --replay (O2.5).
func (s *Store) SumRouteStatsBetween(ctx context.Context, from, to time.Time, buckets int) (map[[2]string]RouteStatsRow, error) {
	out := map[[2]string]RouteStatsRow{}
	rows, err := s.db.Query(ctx, `SELECT bank_middleware, rail, sum(calls), sum(succeeded), sum(failed_definitive), sum(failed_counted),
			sum(unknown)
		FROM route_stats WHERE minute >= $1 AND minute < $2 GROUP BY 1, 2`, from, to)
	if err != nil {
		return nil, fmt.Errorf("sum route stats: %w", err)
	}
	for rows.Next() {
		r := RouteStatsRow{FirstAnswerHist: make([]int64, buckets), FinalHist: make([]int64, buckets)}
		if err := rows.Scan(&r.BankMiddleware, &r.Rail, &r.Calls, &r.Succeeded, &r.FailedDefinitive, &r.FailedCounted, &r.Unknown); err != nil {
			rows.Close()
			return nil, fmt.Errorf("sum route stats: %w", err)
		}
		out[[2]string{r.BankMiddleware, r.Rail}] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sum route stats: %w", err)
	}
	rows, err = s.db.Query(ctx, `SELECT bank_middleware, rail, i::int, sum(f), sum(fin)
		FROM route_stats, unnest(first_answer_hist, final_hist) WITH ORDINALITY u(f, fin, i)
		WHERE minute >= $1 AND minute < $2 GROUP BY 1, 2, 3`, from, to)
	if err != nil {
		return nil, fmt.Errorf("sum route histograms: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var bmw, rail string
		var i int
		var f, fin int64
		if err := rows.Scan(&bmw, &rail, &i, &f, &fin); err != nil {
			return nil, fmt.Errorf("sum route histograms: %w", err)
		}
		r, ok := out[[2]string{bmw, rail}]
		if !ok || i < 1 || i > buckets {
			continue
		}
		r.FirstAnswerHist[i-1], r.FinalHist[i-1] = f, fin
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sum route histograms: %w", err)
	}
	return out, nil
}
