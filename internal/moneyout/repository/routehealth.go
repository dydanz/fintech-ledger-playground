package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"fintech-ledger-playground/internal/moneyout/contract"
)

// RouteHealthRow is one route's shared state (orchestrator T§5.3, O2.2). A
// route without a row is healthy, not drained, at version 0.
type RouteHealthRow struct {
	BankMiddleware string    `json:"bank_middleware"`
	Rail           string    `json:"rail"`
	State          string    `json:"state"`
	Since          time.Time `json:"since"`
	Reason         string    `json:"reason,omitempty"`
	DrainedBy      string    `json:"drained_by,omitempty"`
	DrainReason    string    `json:"drain_reason,omitempty"`
	DrainedAt      time.Time `json:"drained_at,omitzero"`
	Version        int64     `json:"version"`
}

// Drained says whether an operator drained the route.
func (r RouteHealthRow) Drained() bool { return r.DrainedBy != "" }

const routeHealthColumns = `bank_middleware, rail, state, since, reason, coalesce(drained_by, ''), coalesce(drain_reason, ''),
	coalesce(drained_at, 'epoch'), version`

func scanRouteHealth(row pgx.Row) (RouteHealthRow, error) {
	var r RouteHealthRow
	err := row.Scan(&r.BankMiddleware, &r.Rail, &r.State, &r.Since, &r.Reason, &r.DrainedBy, &r.DrainReason, &r.DrainedAt, &r.Version)
	if r.DrainedAt.Unix() == 0 {
		r.DrainedAt = time.Time{}
	}
	return r, err
}

// ListRouteHealth returns every route_health row.
func (s *Store) ListRouteHealth(ctx context.Context) ([]RouteHealthRow, error) {
	rows, err := s.db.Query(ctx, `SELECT `+routeHealthColumns+` FROM route_health ORDER BY bank_middleware, rail`)
	if err != nil {
		return nil, fmt.Errorf("list route health: %w", err)
	}
	defer rows.Close()
	var out []RouteHealthRow
	for rows.Next() {
		r, err := scanRouteHealth(rows)
		if err != nil {
			return nil, fmt.Errorf("list route health: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LockRouteHealth reads a route's row FOR UPDATE; a route without one is
// returned healthy at version 0, and not created (SaveRouteHealth inserts).
func (x *Tx) LockRouteHealth(ctx context.Context, bmw, rail string) (RouteHealthRow, error) {
	r, err := scanRouteHealth(x.tx.QueryRow(ctx, `SELECT `+routeHealthColumns+` FROM route_health
		WHERE bank_middleware = $1 AND rail = $2 FOR UPDATE`, bmw, rail))
	if errors.Is(err, pgx.ErrNoRows) {
		return RouteHealthRow{BankMiddleware: bmw, Rail: rail, State: "healthy"}, nil
	}
	if err != nil {
		return RouteHealthRow{}, fmt.Errorf("lock route health: %w", err)
	}
	return r, nil
}

// SaveRouteHealth writes next if the route is still at version from (0: no
// row yet), at version from+1, and journals change, at that stream version,
// in the same transaction. ErrVersionConflict when another writer was first.
func (x *Tx) SaveRouteHealth(ctx context.Context, from int64, next RouteHealthRow, change contract.Envelope) error {
	if change.StreamVersion != from+1 {
		return ErrStreamVersion
	}
	var drainedBy, drainReason, drainedAt any
	if next.Drained() {
		drainedBy, drainReason, drainedAt = next.DrainedBy, next.DrainReason, next.DrainedAt
	}
	var (
		n   int64
		err error
	)
	if from == 0 {
		tag, e := x.tx.Exec(ctx, `INSERT INTO route_health (bank_middleware, rail, state, since, reason, drained_by, drain_reason, drained_at, version)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1) ON CONFLICT DO NOTHING`,
			next.BankMiddleware, next.Rail, next.State, next.Since, next.Reason, drainedBy, drainReason, drainedAt)
		n, err = tag.RowsAffected(), e
	} else {
		tag, e := x.tx.Exec(ctx, `UPDATE route_health SET state = $3, since = $4, reason = $5, drained_by = $6, drain_reason = $7,
			drained_at = $8, version = $9 + 1, updated_at = now() WHERE bank_middleware = $1 AND rail = $2 AND version = $9`,
			next.BankMiddleware, next.Rail, next.State, next.Since, next.Reason, drainedBy, drainReason, drainedAt, from)
		n, err = tag.RowsAffected(), e
	}
	if err != nil {
		return fmt.Errorf("save route health: %w", err)
	}
	if n == 0 {
		return ErrVersionConflict
	}
	return x.Enqueue(ctx, contract.TopicJournal, change)
}
