//go:build integration

// Integration tests for migrations/money_out: money-out-middleware's own
// database.
package migrations_test

import (
	"context"
	"strings"
	"testing"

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
