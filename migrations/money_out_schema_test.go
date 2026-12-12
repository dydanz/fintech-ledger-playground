//go:build integration

// Integration tests for migrations/money_out: money-out-middleware's own
// database.
package migrations_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/testutil/pgtest"
)

// 006 (#99): an attempt from before it keeps a NULL attempt_seq, because it
// was sent to bank B with the hash id and its inquiries must keep asking by
// it; every attempt after it gets the next value, never past 8 base36
// characters.
func TestAttemptSeqMigration(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewFrom(t, "migrations/money_out")
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	attempt := func() string {
		t.Helper()
		tid, rid := uuid.NewString(), uuid.NewString()
		if err := exec(`INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state, requested_at)
			VALUES ($1, 'h', 100, 'IDR', '014', '0201245681', 'DISPATCHING', now())`, tid); err != nil {
			t.Fatal(err)
		}
		if err := exec(`INSERT INTO attempts (transfer_id, attempt_no, request_id, bank_middleware, rail, status)
			VALUES ($1, 1, $2, 'bank-middleware-b', 'INTRABANK', 'UNKNOWN')`, tid, rid); err != nil {
			t.Fatal(err)
		}
		return rid
	}
	seqOf := func(rid string) *int64 {
		t.Helper()
		var seq *int64
		if err := pool.QueryRow(ctx, `SELECT attempt_seq FROM attempts WHERE request_id = $1`, rid).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		return seq
	}

	pgtest.ExecMigration(t, pool, "money_out/006_attempt_seq.down.sql")
	old := attempt() // in flight at the upgrade
	pgtest.ExecMigration(t, pool, "money_out/006_attempt_seq.up.sql")
	if s := seqOf(old); s != nil {
		t.Fatalf("attempt from before 006 got attempt_seq %d, want NULL", *s)
	}
	// MOM reads it as 0, so its inquiry carries no attempt_seq and bank B's
	// middleware asks by the hash it was sent with.
	if a, err := repository.NewStore(pool).AttemptByRequestID(ctx, old); err != nil || a.AttemptSeq != 0 || a.Inquiry().AttemptSeq != 0 {
		t.Fatalf("old attempt read as %+v, %v; want attempt_seq 0", a, err)
	}
	a, b := seqOf(attempt()), seqOf(attempt())
	if a == nil || b == nil || *a < 1 || *b <= *a {
		t.Fatalf("new attempts' attempt_seq = %v, %v; want increasing from 1", a, b)
	}

	// The last value that fits in 8 base36 characters, then a refusal.
	if err := exec(`SELECT setval('attempt_seq', 2821109907454)`); err != nil {
		t.Fatal(err)
	}
	if s := seqOf(attempt()); s == nil || *s != 2821109907455 {
		t.Fatalf("last attempt_seq = %v, want 2821109907455 (ZZZZZZZZ)", s)
	}
	if err := exec(`INSERT INTO attempts (transfer_id, attempt_no, request_id, bank_middleware, rail, status)
		SELECT transfer_id, 2, $1, 'bank-middleware-b', 'INTRABANK', 'SUCCEEDED' FROM transfers LIMIT 1`, uuid.NewString()); err == nil ||
		!strings.Contains(err.Error(), "reached maximum value") {
		t.Fatalf("insert past the maximum: %v, want the sequence to refuse", err)
	}
}

// 007 (orchestrator O1.1): a transfer from before it reads as no client and
// instant with no deadline; the columns refuse a class or client id the
// contract wouldn't send; down and up again round-trip.
func TestTransferOriginMigration(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewFrom(t, "migrations/money_out")
	pgtest.ExecMigration(t, pool, "money_out/007_transfer_origin.down.sql")
	old := uuid.NewString()
	insert := `INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state, requested_at)
		VALUES ($1, 'h', 100, 'IDR', '014', '0201245681', 'RECEIVED', now())`
	if _, err := pool.Exec(ctx, insert, old); err != nil {
		t.Fatal(err)
	}
	pgtest.ExecMigration(t, pool, "money_out/007_transfer_origin.up.sql")
	tr, _, err := repository.NewStore(pool).GetTransfer(ctx, old)
	if err != nil || tr.ClientID != "" || tr.ServiceClass != "instant" || tr.SLADeadline != nil {
		t.Fatalf("pre-007 transfer = client %q class %q deadline %v, %v", tr.ClientID, tr.ServiceClass, tr.SLADeadline, err)
	}
	for name, set := range map[string]string{
		"unknown class": `service_class = 'express'`,
		"bad client":    `client_id = 'Payments Team'`,
	} {
		if _, err := pool.Exec(ctx, `UPDATE transfers SET `+set+` WHERE transfer_id = $1`, old); err == nil ||
			!strings.Contains(err.Error(), "check constraint") {
			t.Errorf("%s: %v, want a check violation", name, err)
		}
	}
	pgtest.ExecMigration(t, pool, "money_out/007_transfer_origin.down.sql")
	pgtest.ExecMigration(t, pool, "money_out/007_transfer_origin.up.sql")
}

// 008 (orchestrator O1.3): attempts from before it are already folded (no
// timings to count); new ones start unfolded; route_stats refuses a
// histogram of the wrong size or a minute that isn't one; down and up again
// round-trip.
func TestRouteStatsMigration(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewFrom(t, "migrations/money_out")
	pgtest.ExecMigration(t, pool, "money_out/008_route_stats.down.sql")
	insert := func() string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state, requested_at)
			VALUES ($1, 'h', 100, 'IDR', '014', '0201245681', 'DISPATCHING', now())`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO attempts (transfer_id, attempt_no, request_id, bank_middleware, rail, status)
			VALUES ($1, 1, gen_random_uuid(), 'bank-middleware-a', 'BIFAST', 'SUCCEEDED')`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := insert()
	pgtest.ExecMigration(t, pool, "money_out/008_route_stats.up.sql")
	fresh := insert()
	folded := func(id string) int {
		var f int
		if err := pool.QueryRow(ctx, `SELECT stats_folded FROM attempts WHERE transfer_id = $1`, id).Scan(&f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	if folded(old) != 15 || folded(fresh) != 0 {
		t.Fatalf("stats_folded: pre-008 %d (want 15), new %d (want 0)", folded(old), folded(fresh))
	}
	for name, sql := range map[string]string{
		"short histogram": `INSERT INTO route_stats (bank_middleware, rail, minute, first_answer_hist, final_hist)
			VALUES ('a', 'BIFAST', date_trunc('minute', now()), '{1,2}', '{0,0,0,0,0,0,0,0,0,0,0,0}')`,
		"not a minute": `INSERT INTO route_stats (bank_middleware, rail, minute, first_answer_hist, final_hist)
			VALUES ('a', 'BIFAST', date_trunc('minute', now()) + interval '1 s', '{0,0,0,0,0,0,0,0,0,0,0,0}', '{0,0,0,0,0,0,0,0,0,0,0,0}')`,
	} {
		if _, err := pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "check constraint") {
			t.Errorf("%s: %v, want a check violation", name, err)
		}
	}
	pgtest.ExecMigration(t, pool, "money_out/008_route_stats.down.sql")
	pgtest.ExecMigration(t, pool, "money_out/008_route_stats.up.sql")
}

// 009 (orchestrator O1.4): the SLA target and the completion time are NULL
// for older transfers and refused when not positive; down and up round-trip.
func TestSLAMigration(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewFrom(t, "migrations/money_out")
	id := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state, requested_at)
		VALUES ($1, 'h', 100, 'IDR', '014', '0201245681', 'RECEIVED', now())`, id); err != nil {
		t.Fatal(err)
	}
	tr, _, err := repository.NewStore(pool).GetTransfer(ctx, id)
	if err != nil || tr.SLATargetMs != nil || tr.CompletedAt != nil {
		t.Fatalf("defaults = %v %v, %v", tr.SLATargetMs, tr.CompletedAt, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE transfers SET sla_target_ms = 0 WHERE transfer_id = $1`, id); err == nil ||
		!strings.Contains(err.Error(), "check constraint") {
		t.Fatalf("a zero target: %v, want a check violation", err)
	}
	pgtest.ExecMigration(t, pool, "money_out/009_sla.down.sql")
	pgtest.ExecMigration(t, pool, "money_out/009_sla.up.sql")
}

// 010 (orchestrator O2.2): route_health refuses a half-recorded drain, a
// drain reason under 10 characters and an unknown state; transfers'
// routing_mode is v1, shadow or active; down and up round-trip.
func TestRouteHealthMigration(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewFrom(t, "migrations/money_out")
	if _, err := pool.Exec(ctx, `INSERT INTO route_health (bank_middleware, rail, state, drained_by, drain_reason, drained_at)
		VALUES ('a', 'BIFAST', 'down', 'ops', 'a planned upgrade', now())`); err != nil {
		t.Fatal(err)
	}
	for name, sql := range map[string]string{
		"drained without a reason": `INSERT INTO route_health (bank_middleware, rail, drained_by, drained_at) VALUES ('b', 'BIFAST', 'ops', now())`,
		"short drain reason":       `INSERT INTO route_health (bank_middleware, rail, drained_by, drain_reason, drained_at) VALUES ('c', 'BIFAST', 'ops', 'maint', now())`,
		"unknown state":            `INSERT INTO route_health (bank_middleware, rail, state) VALUES ('d', 'BIFAST', 'flaky')`,
		"unknown rail":             `INSERT INTO route_health (bank_middleware, rail) VALUES ('e', 'SWIFT')`,
		"unknown routing_mode": `INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state, requested_at, routing_mode)
			VALUES (gen_random_uuid(), 'h', 100, 'IDR', '014', '0201245681', 'RECEIVED', now(), 'v3')`,
	} {
		if _, err := pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "check constraint") {
			t.Errorf("%s: %v, want a check violation", name, err)
		}
	}
	pgtest.ExecMigration(t, pool, "money_out/010_route_health.down.sql")
	pgtest.ExecMigration(t, pool, "money_out/010_route_health.up.sql")
}

// 011 (orchestrator O2.4): transfers.reroutes is NULL or a JSON array (the
// dispatcher appends to it); down and up round-trip.
func TestReroutesMigration(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewFrom(t, "migrations/money_out")
	insert := `INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state, requested_at, reroutes)
		VALUES (gen_random_uuid(), 'h', 100, 'IDR', '014', '0201245681', 'RECEIVED', now(), $1)`
	for _, ok := range []any{nil, `[]`, `[{"after_attempt":1,"from_index":1,"routing":{"candidates":[]}}]`} {
		if _, err := pool.Exec(ctx, insert, ok); err != nil {
			t.Fatalf("reroutes %v: %v", ok, err)
		}
	}
	if _, err := pool.Exec(ctx, insert, `{"after_attempt":1}`); err == nil || !strings.Contains(err.Error(), "check constraint") {
		t.Fatalf("an object, not an array: %v, want a check violation", err)
	}
	pgtest.ExecMigration(t, pool, "money_out/011_reroutes.down.sql")
	pgtest.ExecMigration(t, pool, "money_out/011_reroutes.up.sql")
}

// 012 (orchestrator O3.1): attempts' costs are never negative, a fee comes
// with its currency, usage counts never go below 0; down and up
// round-trip.
func TestCostMigration(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewFrom(t, "migrations/money_out")
	var id string
	if err := pool.QueryRow(ctx, `INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state, requested_at)
		VALUES (gen_random_uuid(), 'h', 100, 'IDR', '014', '0201245681', 'RECEIVED', now()) RETURNING transfer_id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	attempt := `INSERT INTO attempts (transfer_id, attempt_no, request_id, bank_middleware, rail, status, expected_cost, actual_fee, fee_currency, usage_date)
		VALUES ($1, $2, gen_random_uuid(), 'bank-middleware-c', 'BIFAST', 'SUCCEEDED', $3, $4, $5, current_date)`
	if _, err := pool.Exec(ctx, attempt, id, 1, 2500, 2500, "IDR"); err != nil {
		t.Fatalf("an attempt with costs: %v", err)
	}
	if _, err := pool.Exec(ctx, attempt, id, 2, nil, nil, nil); err != nil {
		t.Fatalf("an attempt without costs: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO route_usage_daily VALUES ('bank-middleware-a', 'BIFAST', current_date, 1, 100)`); err != nil {
		t.Fatal(err)
	}
	for name, sql := range map[string]string{
		"negative expected cost": `UPDATE attempts SET expected_cost = -1 WHERE attempt_no = 1`,
		"fee without currency":   `UPDATE attempts SET fee_currency = NULL WHERE attempt_no = 1`,
		"currency without fee":   `UPDATE attempts SET fee_currency = 'IDR' WHERE attempt_no = 2`,
		"bad currency":           `UPDATE attempts SET fee_currency = 'idr' WHERE attempt_no = 1`,
		"usage below 0":          `UPDATE route_usage_daily SET count = count - 2`,
	} {
		if _, err := pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "check constraint") {
			t.Errorf("%s: %v, want a check violation", name, err)
		}
	}
	pgtest.ExecMigration(t, pool, "money_out/012_cost.down.sql")
	pgtest.ExecMigration(t, pool, "money_out/012_cost.up.sql")
}

// 014 (orchestrator O4.4): transfers.routing_hint is NULL or a bank
// middleware name; down and up round-trip.
func TestTransferHintMigration(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewFrom(t, "migrations/money_out")
	insert := `INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state, requested_at, routing_hint)
		VALUES (gen_random_uuid(), 'h', 100, 'IDR', '014', '0201245681', 'RECEIVED', now(), $1)`
	for _, ok := range []any{nil, "bank-middleware-a"} {
		if _, err := pool.Exec(ctx, insert, ok); err != nil {
			t.Fatalf("routing_hint %v: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Bank A", strings.Repeat("a", 65)} {
		if _, err := pool.Exec(ctx, insert, bad); err == nil || !strings.Contains(err.Error(), "check constraint") {
			t.Errorf("routing_hint %q: %v, want a check violation", bad, err)
		}
	}
	pgtest.ExecMigration(t, pool, "money_out/014_transfer_hint.down.sql")
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'transfers' AND column_name = 'routing_hint'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("014 down left routing_hint: %d %v", n, err)
	}
	pgtest.ExecMigration(t, pool, "money_out/014_transfer_hint.up.sql")
}

// O5.2: 015 adds transfers.sla_overdue_at (NULL until MOM logs the
// transfer past its deadline with an attempt open) and its partial index;
// down drops both.
func TestSLAOverdueMigration(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewFrom(t, "migrations/money_out")
	var id string
	if err := pool.QueryRow(ctx, `INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no, state, requested_at)
		VALUES (gen_random_uuid(), 'h', 100, 'IDR', '014', '0201245681', 'RECEIVED', now()) RETURNING transfer_id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var overdue *time.Time
	if err := pool.QueryRow(ctx, `SELECT sla_overdue_at FROM transfers WHERE transfer_id = $1`, id).Scan(&overdue); err != nil || overdue != nil {
		t.Fatalf("sla_overdue_at %v %v, want NULL", overdue, err)
	}
	count := func(q string) int {
		var n int
		if err := pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const col = `SELECT count(*) FROM information_schema.columns WHERE table_name = 'transfers' AND column_name = 'sla_overdue_at'`
	const idx = `SELECT count(*) FROM pg_indexes WHERE indexname = 'transfers_sla_overdue_idx'`
	if count(idx) != 1 {
		t.Fatal("no transfers_sla_overdue_idx")
	}
	pgtest.ExecMigration(t, pool, "money_out/015_sla_overdue.down.sql")
	if count(col) != 0 || count(idx) != 0 {
		t.Fatal("015 down left the column or the index")
	}
	pgtest.ExecMigration(t, pool, "money_out/015_sla_overdue.up.sql")
	if count(col) != 1 {
		t.Fatal("015 up again: no column")
	}
}
