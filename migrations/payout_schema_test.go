//go:build integration

// Integration tests for migrations/payout: payout-adapter's schema in the
// core database, applied after the core's own migrations.
package migrations_test

import (
	"context"
	"strings"
	"testing"

	"fintech-ledger-playground/internal/testutil/pgtest"
)

func TestPayoutMigrations(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewWith(t, "migrations", "migrations/payout")
	count := func(sql string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	clearing := `SELECT count(*) FROM ledger.ledgers WHERE kind = 'SYSTEM' AND code = 'payout_clearing'`
	if n := count(clearing + ` AND currency = 'IDR'`); n != 1 {
		t.Fatalf("payout_clearing IDR = %d, want 1", n)
	}
	if n := count(clearing); n != 1 {
		t.Fatalf("payout_clearing ledgers = %d, want only IDR", n)
	}
	// Re-applying 008 (a rerun of migrate-payout after a manual fix) changes nothing.
	pgtest.ExecMigration(t, pool, "payout/008_payout_clearing.up.sql")
	if n := count(clearing); n != 1 {
		t.Fatalf("after re-applying 008: %d", n)
	}

	insert := `INSERT INTO payout.payouts (transfer_id, request_hash, client_id, account_id, amount, currency, bank_code, account_no, stage`
	for name, sql := range map[string]string{
		"REQUESTED without a debit":  insert + `) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '0201245681', 'REQUESTED')`,
		"REFUSED without a code":     insert + `) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '0201245681', 'REFUSED')`,
		"RELEASED without a void":    insert + `, debit_transaction_id) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '0201245681', 'RELEASED', gen_random_uuid())`,
		"an unknown stage":           insert + `) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '0201245681', 'SENT')`,
		"a zero amount":              insert + `) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 0, 'IDR', '014', '0201245681', 'DEBITING')`,
		"a malformed account number": insert + `) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '02012x', 'DEBITING')`,
		"SUCCEEDED without a result": insert + `, debit_transaction_id) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '0201245681', 'SUCCEEDED', gen_random_uuid())`,
		"RELEASING for a SUCCEEDED":  insert + `, debit_transaction_id, result_event_id, result_status) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '0201245681', 'RELEASING', gen_random_uuid(), gen_random_uuid(), 'SUCCEEDED')`,
	} {
		if _, err := pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "violates check constraint") {
			t.Errorf("%s: err = %v, want a check violation", name, err)
		}
	}
	if _, err := pool.Exec(ctx, insert+`) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '0201245681', 'DEBITING')`); err != nil {
		t.Fatalf("a DEBITING payout: %v", err)
	}

	// 013 (orchestrator O4.4): the granted caller's hint, NULL when none, a
	// bank middleware name.
	for _, bad := range []string{"", "Bank A"} {
		if _, err := pool.Exec(ctx, insert+`, routing_hint) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '0201245681', 'DEBITING', $1)`, bad); err == nil ||
			!strings.Contains(err.Error(), "violates check constraint") {
			t.Errorf("routing_hint %q: err = %v, want a check violation", bad, err)
		}
	}
	if _, err := pool.Exec(ctx, insert+`, routing_hint) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '0201245681', 'DEBITING', 'bank-middleware-c')`); err != nil {
		t.Fatalf("a hinted payout: %v", err)
	}
	if n := count(`SELECT count(*) FROM payout.payouts WHERE routing_hint IS NULL`); n != 1 {
		t.Fatalf("payouts without a hint = %d, want the first DEBITING one", n)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM payout.payouts WHERE routing_hint IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	pgtest.ExecMigration(t, pool, "payout/013_payout_hint.down.sql")
	if n := count(`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'payout' AND column_name = 'routing_hint'`); n != 0 {
		t.Fatal("013 down left routing_hint")
	}

	// 012 (orchestrator O1.2): the asked class, NULL when none, one of the
	// contract's classes.
	if _, err := pool.Exec(ctx, insert+`, service_class) VALUES (gen_random_uuid(), 'h', 'c', gen_random_uuid(), 1, 'IDR', '014', '0201245681', 'DEBITING', 'express')`); err == nil ||
		!strings.Contains(err.Error(), "violates check constraint") {
		t.Errorf("an unknown class: err = %v, want a check violation", err)
	}
	if n := count(`SELECT count(*) FROM payout.payouts WHERE service_class IS NULL`); n != 1 {
		t.Fatalf("payouts without a class = %d, want the DEBITING one", n)
	}
	pgtest.ExecMigration(t, pool, "payout/012_payout_origin.down.sql")
	if n := count(`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'payout' AND column_name = 'service_class'`); n != 0 {
		t.Fatal("012 down left service_class")
	}

	// 011: the money-in-flight check (S4) reads the open payouts through a partial index.
	inFlightIdx := `SELECT count(*) FROM pg_indexes WHERE schemaname = 'payout' AND indexname = 'payouts_in_flight_idx'`
	if n := count(inFlightIdx); n != 1 {
		t.Fatalf("payouts_in_flight_idx = %d, want 1", n)
	}
	pgtest.ExecMigration(t, pool, "payout/011_payout_in_flight.down.sql")
	if n := count(inFlightIdx); n != 0 {
		t.Fatalf("payouts_in_flight_idx after down = %d", n)
	}
	pgtest.ExecMigration(t, pool, "payout/010_payout_release.down.sql")
	pgtest.ExecMigration(t, pool, "payout/009_payout_adapter.down.sql")
	pgtest.ExecMigration(t, pool, "payout/008_payout_clearing.down.sql")
	if n := count(`SELECT count(*) FROM information_schema.schemata WHERE schema_name = 'payout'`); n != 0 || count(clearing) != 0 {
		t.Fatal("down migrations left the schema or the ledger")
	}
	if n := count(`SELECT count(*) FROM ledger.ledgers WHERE kind = 'SYSTEM'`); n != 2 {
		t.Fatalf("SYSTEM ledgers after down = %d, want migrations/002's 2", n)
	}
}

// Once money moved through payout_clearing, 008's down refuses: a journal
// line can't lose its ledger.
func TestPayoutClearingDownRefusedOnceUsed(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewWith(t, "migrations", "migrations/payout")
	var user, acct, ledgerID, clearingID string
	q := func(dst *string, sql string, args ...any) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(dst); err != nil {
			t.Fatalf("%s: %v", strings.Fields(sql)[0], err)
		}
	}
	q(&user, `INSERT INTO users (email, password_hash) VALUES ('p@x.io', 'x') RETURNING id`)
	q(&acct, `INSERT INTO ledger.accounts (id, user_id) VALUES (gen_random_uuid(), $1) RETURNING id`, user)
	q(&ledgerID, `INSERT INTO ledger.ledgers (id, kind, account_id, currency, overdraft_limit) VALUES (gen_random_uuid(), 'USER', $1, 'IDR', 1000) RETURNING id`, acct)
	q(&clearingID, `SELECT id FROM ledger.ledgers WHERE kind = 'SYSTEM' AND code = 'payout_clearing' AND currency = 'IDR'`)
	if _, err := pool.Exec(ctx, `
		WITH t AS (INSERT INTO ledger.transactions (id, account_id, ledger_id, counterparty_ledger_id, type, status, amount, currency, requested_by, version, trace_id, settled_at)
			VALUES (gen_random_uuid(), $1, $2, $3, 'DEBIT', 'SETTLED', 10, 'IDR', 'payout', 1, '4bf92f3577b34da6a3ce929d0e0e4736', now()) RETURNING id)
		INSERT INTO ledger.journal_entries (id, transaction_id, ledger_id, amount, currency, ledger_sequence, balance_after, trace_id)
		SELECT gen_random_uuid(), t.id, $2, -10, 'IDR', 1, -10, '4bf92f3577b34da6a3ce929d0e0e4736' FROM t
		UNION ALL SELECT gen_random_uuid(), t.id, $3, 10, 'IDR', NULL, NULL, '4bf92f3577b34da6a3ce929d0e0e4736' FROM t`,
		acct, ledgerID, clearingID); err != nil {
		t.Fatalf("journal a debit: %v", err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `DELETE FROM ledger.ledgers WHERE kind = 'SYSTEM' AND code = 'payout_clearing' AND currency = 'IDR'`)
	if err == nil {
		t.Fatal("008 down deleted a ledger that holds journal lines")
	}
}
