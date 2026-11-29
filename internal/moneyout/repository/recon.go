package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReconRun is a recon_runs row.
type ReconRun struct {
	ID           int64
	BusinessDate time.Time // midnight UTC of the WIB calendar day, as Postgres DATE scans
	Trigger      string    // schedule or cli
	Status       string    // running, ok or failed
	Totals       json.RawMessage
	Error        string
	StartedAt    time.Time
	FinishedAt   *time.Time
}

// ReconException is a recon_exceptions row.
type ReconException struct {
	ID             int64
	RunID          int64
	BusinessDate   time.Time
	TransferID     string
	Check          int
	Type           string
	MOMValue       string
	ExternalValue  string
	BankMiddleware string
	Rail           string
	AttemptNo      int // 0: not about one attempt
	CreatedAt      time.Time
}

var ErrReconNotFound = errors.New("money-out: no reconciliation run for that date")

// ReconTransfers returns the transfers received in [from, to).
func (s *Store) ReconTransfers(ctx context.Context, from, to time.Time) ([]Transfer, error) {
	return s.transfers(ctx, `SELECT `+transferColumns+` FROM transfers WHERE created_at >= $1 AND created_at < $2 ORDER BY created_at`, from, to)
}

// ReconStale returns transfers in states that should have moved on, last
// changed before `before` (T§8 #4).
func (s *Store) ReconStale(ctx context.Context, before time.Time) ([]Transfer, error) {
	return s.transfers(ctx, `SELECT `+transferColumns+` FROM transfers
		WHERE state IN ('ACCEPTED', 'PROCESSING', 'UNKNOWN', 'NEEDS_MANUAL_REVIEW') AND updated_at < $1 ORDER BY updated_at`, before)
}

func (s *Store) transfers(ctx context.Context, q string, args ...any) ([]Transfer, error) {
	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list transfers: %w", err)
	}
	defer rows.Close()
	var out []Transfer
	for rows.Next() {
		t, err := scanTransfer(rows)
		if err != nil {
			return nil, fmt.Errorf("list transfers: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ReconAttempts returns the attempts made in [from, to) that reached a bank
// (T§8 #1: an attempt that provably never left has nothing to compare).
func (s *Store) ReconAttempts(ctx context.Context, from, to time.Time) ([]Attempt, error) {
	rows, err := s.db.Query(ctx, `SELECT `+attemptColumns+` FROM attempts
		WHERE reached_bank AND created_at >= $1 AND created_at < $2 ORDER BY created_at`, from, to)
	if err != nil {
		return nil, fmt.Errorf("list attempts: %w", err)
	}
	defer rows.Close()
	var out []Attempt
	for rows.Next() {
		a, err := scanAttempt(rows)
		if err != nil {
			return nil, fmt.Errorf("list attempts: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ExistingTransfers reports which of ids have a transfer row.
func (s *Store) ExistingTransfers(ctx context.Context, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT transfer_id::text FROM transfers WHERE transfer_id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("existing transfers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// LockRecon takes the reconciliation lock for a business date on its own
// connection, so a scheduled run and a CLI run of the same date never
// overlap. ok is false if another run holds it.
func (s *Store) LockRecon(ctx context.Context, date time.Time) (release func(), ok bool, err error) {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("recon lock: %w", err)
	}
	key := "money-out-recon:" + date.Format(time.DateOnly)
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&ok); err != nil || !ok {
		conn.Release()
		return nil, false, err
	}
	return func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key)
		conn.Release()
	}, true, nil
}

// StartReconRun records a run as running.
func (s *Store) StartReconRun(ctx context.Context, date time.Time, trigger string) (int64, error) {
	var id int64
	if err := s.db.QueryRow(ctx, `INSERT INTO recon_runs (business_date, trigger) VALUES ($1, $2) RETURNING id`,
		date.Format(time.DateOnly), trigger).Scan(&id); err != nil {
		return 0, fmt.Errorf("start recon run: %w", err)
	}
	return id, nil
}

// FinishReconRun records a run's outcome, once.
func (s *Store) FinishReconRun(ctx context.Context, id int64, status string, totals json.RawMessage, runErr string) error {
	var errText any
	if runErr != "" {
		errText = runErr
	}
	if _, err := s.db.Exec(ctx, `UPDATE recon_runs SET status = $2, totals = $3, error = $4, finished_at = now() WHERE id = $1`,
		id, status, nullJSON(totals), errText); err != nil {
		return fmt.Errorf("finish recon run: %w", err)
	}
	return nil
}

// HasReconRun reports whether date has a run that finished ok.
func (s *Store) HasReconRun(ctx context.Context, date time.Time) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM recon_runs WHERE business_date = $1 AND status = 'ok')`,
		date.Format(time.DateOnly)).Scan(&ok)
	return ok, err
}

// InsertReconException records an exception unless the same one was raised
// for that date before. created is false for a repeat.
func (x *Tx) InsertReconException(ctx context.Context, e ReconException) (created bool, err error) {
	var bmw, rail, attempt any
	if e.BankMiddleware != "" {
		bmw = e.BankMiddleware
	}
	if e.Rail != "" {
		rail = e.Rail
	}
	if e.AttemptNo > 0 {
		attempt = e.AttemptNo
	}
	tag, err := x.tx.Exec(ctx, `INSERT INTO recon_exceptions (run_id, business_date, transfer_id, check_no, type, mom_value,
		external_value, bank_middleware, rail, attempt_no) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT DO NOTHING`,
		e.RunID, e.BusinessDate.Format(time.DateOnly), e.TransferID, e.Check, e.Type, e.MOMValue, e.ExternalValue, bmw, rail, attempt)
	if err != nil {
		return false, fmt.Errorf("insert recon exception: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// LatestReconRun returns date's most recent run and every exception raised
// for that date (by any of its runs: a re-run doesn't raise them again).
func (s *Store) LatestReconRun(ctx context.Context, date time.Time) (ReconRun, []ReconException, error) {
	var r ReconRun
	var totals []byte
	var errText *string
	err := s.db.QueryRow(ctx, `SELECT id, business_date, trigger, status, totals, error, started_at, finished_at
		FROM recon_runs WHERE business_date = $1 ORDER BY id DESC LIMIT 1`, date.Format(time.DateOnly)).
		Scan(&r.ID, &r.BusinessDate, &r.Trigger, &r.Status, &totals, &errText, &r.StartedAt, &r.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReconRun{}, nil, ErrReconNotFound
	}
	if err != nil {
		return ReconRun{}, nil, fmt.Errorf("latest recon run: %w", err)
	}
	r.Totals = totals
	if errText != nil {
		r.Error = *errText
	}
	rows, err := s.db.Query(ctx, `SELECT id, run_id, business_date, transfer_id::text, check_no, type, mom_value, external_value,
		coalesce(bank_middleware, ''), coalesce(rail, ''), coalesce(attempt_no, 0), created_at
		FROM recon_exceptions WHERE business_date = $1 ORDER BY id`, date.Format(time.DateOnly))
	if err != nil {
		return ReconRun{}, nil, fmt.Errorf("list recon exceptions: %w", err)
	}
	defer rows.Close()
	var out []ReconException
	for rows.Next() {
		var e ReconException
		if err := rows.Scan(&e.ID, &e.RunID, &e.BusinessDate, &e.TransferID, &e.Check, &e.Type, &e.MOMValue, &e.ExternalValue,
			&e.BankMiddleware, &e.Rail, &e.AttemptNo, &e.CreatedAt); err != nil {
			return ReconRun{}, nil, err
		}
		out = append(out, e)
	}
	return r, out, rows.Err()
}

// CurrentAttempts returns each transfer's current attempt, for those that
// have one.
func (s *Store) CurrentAttempts(ctx context.Context, ids []string) (map[string]Attempt, error) {
	out := map[string]Attempt{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT `+attemptColumns+` FROM attempts WHERE (transfer_id, attempt_no) IN
		(SELECT transfer_id, current_attempt FROM transfers WHERE transfer_id = ANY($1::uuid[]))`, ids)
	if err != nil {
		return nil, fmt.Errorf("current attempts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAttempt(rows)
		if err != nil {
			return nil, fmt.Errorf("current attempts: %w", err)
		}
		out[a.TransferID] = a
	}
	return out, rows.Err()
}
