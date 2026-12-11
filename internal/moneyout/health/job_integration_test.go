//go:build integration

package health_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
	"fintech-ledger-playground/internal/testutil/pgtest"
)

type jenv struct {
	t     *testing.T
	ctx   context.Context
	logs  *bytes.Buffer
	pool  *pgxpool.Pool
	store *repository.Store
}

func newJobEnv(t *testing.T) *jenv {
	t.Helper()
	logs := &bytes.Buffer{}
	pool := pgtest.NewFrom(t, "migrations/money_out")
	return &jenv{t: t, ctx: logger.WithContext(context.Background(), logger.New(logs, slog.LevelDebug, "money-out-middleware")),
		logs: logs, pool: pool, store: repository.NewStore(pool)}
}

func (e *jenv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// attempt inserts a transfer and its attempt as the dispatcher would leave
// them, created at created.
func (e *jenv) attempt(bmw string, created time.Time) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state, requested_at)
		VALUES ($1, 'h', 100, 'IDR', '022', '0201245681', 'DISPATCHING', now())`, id)
	e.exec(`INSERT INTO attempts (transfer_id, attempt_no, request_id, bank_middleware, rail, status, created_at)
		VALUES ($1, 1, gen_random_uuid(), $2, 'BIFAST', 'DISPATCHING', $3)`, id, bmw, created)
	return id
}

func (e *jenv) sums() (calls, succeeded, unknown, firstAnswers int64) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `SELECT coalesce(sum(calls), 0), coalesce(sum(succeeded), 0), coalesce(sum(unknown), 0),
		coalesce(sum((SELECT sum(v) FROM unnest(first_answer_hist) v)), 0) FROM route_stats`).Scan(&calls, &succeeded, &unknown, &firstAnswers); err != nil {
		e.t.Fatal(err)
	}
	return
}

// The job folds each change of an attempt once: run twice, nothing doubles;
// a new job (a restart, or another leader) starts where the last one
// stopped, because what was folded is recorded on the attempt in the same
// transaction as the counts.
func TestRouteStatsJobWatermark(t *testing.T) {
	e := newJobEnv(t)
	now := time.Now().UTC()
	ids := []string{e.attempt("bmw-a", now.Add(-time.Minute)), e.attempt("bmw-a", now.Add(-time.Minute)), e.attempt("bmw-c", now.Add(-30*time.Second))}
	job := health.NewJob(e.store)
	for range 2 {
		if err := job.Run(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if c, s, u, f := e.sums(); c != 3 || s != 0 || u != 0 || f != 0 {
		t.Fatalf("after two runs: calls %d succeeded %d unknown %d first answers %d; want 3 0 0 0", c, s, u, f)
	}
	// One times out, then succeeds; one answers and succeeds.
	e.exec(`UPDATE attempts SET status = 'UNKNOWN', reached_bank = true, unknown_at = now() WHERE transfer_id = $1`, ids[0])
	if err := job.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE attempts SET status = 'SUCCEEDED', first_answer_at = now(), final_at = now() WHERE transfer_id = ANY($1)`, ids[:2])
	restarted := health.NewJob(e.store)
	for range 2 {
		if err := restarted.Run(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if c, s, u, f := e.sums(); c != 3 || s != 2 || u != 1 || f != 2 {
		t.Fatalf("after the outcomes: calls %d succeeded %d unknown %d first answers %d; want 3 2 1 2", c, s, u, f)
	}
	var pending int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM attempts WHERE stats_folded & 4 = 0`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("attempts not final-folded = %d, %v; want the open bmw-c one", pending, err)
	}
	// Rows older than 30 days are purged; recent ones stay.
	e.exec(`INSERT INTO route_stats (bank_middleware, rail, minute, first_answer_hist, final_hist)
		VALUES ('bmw-a', 'BIFAST', date_trunc('minute', now() - interval '31 days'), $1, $1)`, make([]int64, health.Buckets))
	purger := health.NewJob(e.store)
	if err := purger.Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	var old int
	_ = e.pool.QueryRow(e.ctx, `SELECT count(*) FROM route_stats WHERE minute < now() - interval '30 days'`).Scan(&old)
	if c, _, _, _ := e.sums(); old != 0 || c != 3 {
		t.Fatalf("after purge: %d old rows, calls %d", old, c)
	}
	var purged map[string]any
	for _, line := range strings.Split(e.logs.String(), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["event"] == "transfer.route_stats" && m["step"] == "purge" {
			purged = m
		}
	}
	if purged == nil || purged["outcome"] != "success" || purged["deleted"] != 1.0 {
		t.Fatalf("purge event = %v", purged)
	}
}

// A database failure is logged once per run: transfer.route_stats failure
// pg_error, at error level.
func TestRouteStatsJobFailureLogged(t *testing.T) {
	e := newJobEnv(t)
	e.attempt("bmw-a", time.Now())
	e.exec(`ALTER TABLE route_stats RENAME TO route_stats_gone`)
	if err := health.NewJob(e.store).Run(e.ctx); err == nil {
		t.Fatal("no error")
	}
	var got []map[string]any
	for _, line := range strings.Split(e.logs.String(), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["event"] == "transfer.route_stats" {
			got = append(got, m)
		}
	}
	if len(got) != 1 || got[0]["outcome"] != "failure" || got[0]["reason"] != "pg_error" || got[0]["level"] != "error" || got[0]["step"] != "fold" {
		t.Fatalf("events = %v", got)
	}
}

type noBreakers struct{}

func (noBreakers) Open(string, string) bool { return false }

// Every instance builds the same snapshot from the table: two snapshots
// (two MOM instances) agree after a refresh, and a route that is configured
// but has had no traffic is listed with no data.
func TestSnapshotRefreshOnEveryInstance(t *testing.T) {
	e := newJobEnv(t)
	now := time.Now().UTC()
	for i := range 30 {
		id := e.attempt("bmw-a", now.Add(-2*time.Minute))
		final := `UPDATE attempts SET status = 'SUCCEEDED', reached_bank = true, first_answer_at = created_at + interval '400 ms',
			final_at = created_at + interval '2 s' WHERE transfer_id = $1`
		if i%10 == 9 {
			final = `UPDATE attempts SET status = 'FAILED', reason = 'RAIL_UNAVAILABLE', reached_bank = true,
				first_answer_at = created_at + interval '400 ms', final_at = created_at + interval '400 ms' WHERE transfer_id = $1`
		}
		e.exec(final, id)
	}
	if err := health.NewJob(e.store).Run(e.ctx); err != nil {
		t.Fatal(err)
	}
	routes := configOf(t, twoRoutes)
	one := health.NewSnapshot(e.store, routes, noBreakers{}, health.DefaultThresholds)
	two := health.NewSnapshot(e.store, routes, noBreakers{}, health.DefaultThresholds)
	for _, s := range []*health.Snapshot{one, two} {
		if err := s.Refresh(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	a1, a2 := one.Route("bmw-a", "BIFAST"), two.Route("bmw-a", "BIFAST")
	if a1.Window.Calls != 30 || a1.Window.Succeeded != 27 || a1.Window.FailedCounted != 3 || a1.Day.Calls != 30 {
		t.Fatalf("bmw-a = %+v", a1)
	}
	if a1.Window.SuccessRate == nil || *a1.Window.SuccessRate != 0.9 || a1.State != health.Degraded {
		t.Fatalf("bmw-a success %v state %s, want 0.9 degraded", a1.Window.SuccessRate, a1.State)
	}
	if a1.Window.FirstAnswerP95 <= 250*time.Millisecond || a1.Window.FirstAnswerP95 > 500*time.Millisecond {
		t.Fatalf("first answer p95 = %v", a1.Window.FirstAnswerP95)
	}
	if !sameStats(a1.Window, a2.Window) || !sameStats(a1.Day, a2.Day) || a1.State != a2.State {
		t.Fatalf("instances disagree: %+v vs %+v", a1, a2)
	}
	c := one.Route("bmw-c", "BIFAST")
	if c.Window.Calls != 0 || c.Window.SuccessRate != nil || c.State != health.Healthy {
		t.Fatalf("idle route = %+v", c)
	}
	if all := one.All(); len(all) != 2 || all[0].BankMiddleware != "bmw-a" || all[1].BankMiddleware != "bmw-c" {
		t.Fatalf("All = %+v", all)
	}
}

// sameStats compares stats by value (the rates are pointers).
func sameStats(a, b health.Stats) bool {
	rate := func(p *float64) float64 {
		if p == nil {
			return -1
		}
		return *p
	}
	ar, br := rate(a.SuccessRate), rate(b.SuccessRate)
	au, bu := rate(a.UnknownRate), rate(b.UnknownRate)
	a.SuccessRate, a.UnknownRate, b.SuccessRate, b.UnknownRate = nil, nil, nil, nil
	return a == b && ar == br && au == bu
}

// twoRoutes configures bmw-a/BIFAST and bmw-c/BIFAST.
const twoRoutes = `
version: 1
currency: IDR
rail_order: [BIFAST]
bank_middlewares:
  - {name: bmw-a, rails: [BIFAST]}
  - {name: bmw-c, rails: [BIFAST]}
rules: [bmw_enabled, route_drained]
`

func configOf(t *testing.T, yaml string) func() *routing.Config {
	t.Helper()
	c, err := routing.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return func() *routing.Config { return c.Config() }
}
