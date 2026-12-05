//go:build integration

package audit_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/testutil/pgtest"
)

func appendOne(t *testing.T, pool *pgxpool.Pool, w *audit.Writer, e audit.Event) int64 {
	t.Helper()
	ctx := context.Background()
	var id int64
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		id, err = w.Append(ctx, tx, e)
		return err
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	return id
}

func event(i int) audit.Event {
	return audit.Event{ActorKind: audit.ActorSystem, ActorIP: "2001:DB8::1", RequestID: fmt.Sprintf("req-%d", i),
		Action: "test.event", TargetType: "test", TargetID: fmt.Sprint(i),
		Before: map[string]any{"n": i}, After: map[string]any{"n": i + 1, "big": int64(1) << 60, "nested": map[string]any{"z": 1, "a": "é<>&"}},
		Reason: "integration test of the audit chain"}
}

func TestChainVerifies(t *testing.T) {
	pool := pgtest.New(t)
	w := audit.NewWriter()
	var last int64
	for i := 1; i <= 3; i++ {
		last = appendOne(t, pool, w, event(i))
	}
	got, err := audit.Verify(context.Background(), pool, 0)
	if err != nil || got != last {
		t.Fatalf("Verify = %d, %v; want %d, nil", got, err, last)
	}
	// Incremental: from the second row.
	if got, err := audit.Verify(context.Background(), pool, last-1); err != nil || got != last {
		t.Fatalf("Verify from %d = %d, %v", last-1, got, err)
	}
	var first string
	if err := pool.QueryRow(context.Background(), `SELECT prev_hash FROM iam.audit_log ORDER BY id LIMIT 1`).Scan(&first); err != nil || first != audit.ZeroHash {
		t.Fatalf("first prev_hash = %q, %v; want zeros", first, err)
	}
}

func TestVerifyFindsEditedRow(t *testing.T) {
	pool := pgtest.New(t)
	ctx := context.Background()
	w := audit.NewWriter()
	ids := []int64{appendOne(t, pool, w, event(1)), appendOne(t, pool, w, event(2)), appendOne(t, pool, w, event(3))}

	for _, sql := range []string{
		`ALTER TABLE iam.audit_log DISABLE TRIGGER audit_log_guard_row`,
		fmt.Sprintf(`UPDATE iam.audit_log SET reason = 'edited after the fact' WHERE id = %d`, ids[1]),
		`ALTER TABLE iam.audit_log ENABLE TRIGGER audit_log_guard_row`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	last, err := audit.Verify(ctx, pool, 0)
	var be *audit.BreakError
	if !errors.As(err, &be) || be.ID != ids[1] || last != ids[0] {
		t.Fatalf("Verify = %d, %v; want a break at %d after %d", last, err, ids[1], ids[0])
	}
}

func TestConcurrentAppendsNoFork(t *testing.T) {
	pool := pgtest.New(t)
	w := audit.NewWriter()
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				_, err := w.Append(ctx, tx, event(i))
				return err
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var n, linked int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE ok) FROM (
		SELECT prev_hash = coalesce(lag(hash) OVER (ORDER BY id), repeat('0', 64)) AS ok FROM iam.audit_log) s`).Scan(&n, &linked); err != nil {
		t.Fatal(err)
	}
	if n != 50 || linked != 50 {
		t.Fatalf("rows %d, linked to the previous row %d; want 50, 50", n, linked)
	}
	if _, err := audit.Verify(ctx, pool, 0); err != nil {
		t.Fatalf("Verify after concurrent appends: %v", err)
	}
}

// A rolled-back append leaves no trace and doesn't break the chain.
func TestRolledBackAppendLeavesChainWhole(t *testing.T) {
	pool := pgtest.New(t)
	ctx := context.Background()
	w := audit.NewWriter()
	appendOne(t, pool, w, event(1))
	_ = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := w.Append(ctx, tx, event(2)); err != nil {
			t.Fatal(err)
		}
		return errors.New("roll back")
	})
	last := appendOne(t, pool, w, event(3))
	if got, err := audit.Verify(ctx, pool, 0); err != nil || got != last {
		t.Fatalf("Verify = %d, %v; want %d, nil", got, err, last)
	}
}
