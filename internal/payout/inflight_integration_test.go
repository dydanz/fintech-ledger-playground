//go:build integration

package payout_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/payout"
)

// S4 (T§12.3): money in flight older than PAYOUT_IN_FLIGHT_MAX_AGE is an
// error-level payout.in_flight, per currency; payout_clearing's balance
// can't show it, because it also holds the paid-out money.

func (e *env) backdate(transferID string, by time.Duration) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, `UPDATE payout.payouts SET created_at = now() - make_interval(secs => $2) WHERE transfer_id = $1`,
		transferID, by.Seconds()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) inFlightService(pool *pgxpool.Pool) *payout.Service {
	return payout.NewService(payout.NewStore(pool), nil, payout.Config{InFlightMaxAge: 2 * time.Hour})
}

func TestInFlightTooOldIsAnError(t *testing.T) {
	e := newEnv(t)
	old, _ := e.requested(10_000_000, 3_000_000)
	older, _ := e.requested(10_000_000, 2_000_000)
	fresh, _ := e.requested(10_000_000, 1_000_000)
	e.backdate(old.TransferID, 3*time.Hour)
	e.backdate(older.TransferID, 5*time.Hour)
	// Old but final: paid, or released by a FAILED result. Neither is in flight.
	paid, _ := e.requested(10_000_000, 4_000_000)
	e.apply(result(t, paid.TransferID, contract.StatusSucceeded))
	released, _ := e.requested(10_000_000, 5_000_000)
	e.apply(result(t, released.TransferID, contract.StatusFailed))
	e.backdate(paid.TransferID, 6*time.Hour)
	e.backdate(released.TransferID, 6*time.Hour)
	_ = fresh

	if err := e.inFlightService(e.pool).CheckInFlight(e.ctx); err != nil {
		t.Fatal(err)
	}
	got := e.events("payout.in_flight")
	if len(got) != 1 {
		t.Fatalf("want one payout.in_flight, got %v", got)
	}
	m := got[0]
	if m["level"] != "error" || m["outcome"] != "failure" || m["reason"] != "too_old" || m["currency"] != "IDR" ||
		m["count"] != float64(2) || m["amount"] != float64(5_000_000) || m["open"] != float64(3) || m["open_amount"] != float64(6_000_000) ||
		m["transfer_id"] != older.TransferID || m["max_age"] != "2h0m0s" {
		t.Fatalf("event %v", m)
	}
	if age, _ := m["oldest_age_s"].(float64); age < 5*3600 || age > 5*3600+60 {
		t.Fatalf("oldest_age_s = %v", m["oldest_age_s"])
	}
}

func TestInFlightUnderMaxAgeIsASuccess(t *testing.T) {
	e := newEnv(t)
	p, _ := e.requested(10_000_000, 1_000_000)
	e.backdate(p.TransferID, time.Hour)
	if err := e.inFlightService(e.pool).CheckInFlight(e.ctx); err != nil {
		t.Fatal(err)
	}
	got := e.events("payout.in_flight")
	if len(got) != 1 || got[0]["level"] != "info" || got[0]["outcome"] != "success" || got[0]["currency"] != "IDR" ||
		got[0]["open"] != float64(1) || got[0]["open_amount"] != float64(1_000_000) || got[0]["reason"] != nil {
		t.Fatalf("events %v", got)
	}
}

func TestInFlightNothingOpen(t *testing.T) {
	e := newEnv(t)
	if err := e.inFlightService(e.pool).CheckInFlight(e.ctx); err != nil {
		t.Fatal(err)
	}
	got := e.events("payout.in_flight")
	if len(got) != 1 || got[0]["outcome"] != "success" || got[0]["open"] != float64(0) || got[0]["currency"] != nil {
		t.Fatalf("events %v", got)
	}
}

// A payout stuck DEBITING (ledger-api never answered) may have been debited
// unseen: it counts too.
func TestInFlightCountsUndecidedDebits(t *testing.T) {
	e := newEnv(t)
	e.inject(faultUnreachable)
	p, _, err := e.svc.Request(e.ctx, e.request(e.account(10_000_000), 1_000_000))
	if err != nil || p.Stage != payout.StageDebiting {
		t.Fatalf("payout %+v %v", p, err)
	}
	e.backdate(p.TransferID, 3*time.Hour)
	if err := e.inFlightService(e.pool).CheckInFlight(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.wantEvent("payout.in_flight", map[string]any{"reason": "too_old", "count": float64(1), "transfer_id": p.TransferID})
}

func TestInFlightDatabaseDown(t *testing.T) {
	e := newEnv(t)
	pool, err := pgxpool.New(e.ctx, e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	if err := e.inFlightService(pool).CheckInFlight(e.ctx); err == nil {
		t.Fatal("no error from a closed pool")
	}
	e.wantEvent("payout.in_flight", map[string]any{"level": "warn", "outcome": "failure", "reason": "pg_error"})
}
