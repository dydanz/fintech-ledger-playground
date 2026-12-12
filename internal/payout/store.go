package payout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"fintech-ledger-playground/internal/moneyout/contract"
)

// Notifier wakes the outbox relay after a commit (outbox.Notifier).
type Notifier interface{ Notify() }

// Store is payout-adapter's schema in the core database (migrations/payout).
// It never logs: the service decides the event.
type Store struct {
	db       *pgxpool.Pool
	notifier Notifier
}

func NewStore(db *pgxpool.Pool) *Store { return &Store{db: db} }

// WithNotifier sets the relay notifier.
func (s *Store) WithNotifier(n Notifier) *Store { s.notifier = n; return s }

const payoutColumns = `transfer_id::text, request_hash, client_id, account_id::text, amount, currency, bank_code, account_no,
	metadata, stage, coalesce(debit_transaction_id::text, ''), coalesce(refusal_status, 0), coalesce(refusal_code, ''),
	debit_attempts, next_attempt_at, trace_id, created_at, updated_at, coalesce(result_event_id::text, ''),
	coalesce(result_status, ''), coalesce(void_transaction_id::text, ''), release_attempts, next_release_at,
	coalesce(service_class, ''), coalesce(routing_hint, '')`

func scanPayout(row pgx.Row) (Payout, error) {
	var p Payout
	var meta []byte
	var stage string
	err := row.Scan(&p.TransferID, &p.RequestHash, &p.ClientID, &p.AccountID, &p.Amount, &p.Currency, &p.Beneficiary.BankCode,
		&p.Beneficiary.AccountNo, &meta, &stage, &p.DebitTransactionID, &p.RefusalStatus, &p.RefusalCode, &p.DebitAttempts,
		&p.NextAttemptAt, &p.TraceID, &p.CreatedAt, &p.UpdatedAt, &p.ResultEventID, &p.ResultStatus, &p.VoidTransactionID,
		&p.ReleaseAttempts, &p.NextReleaseAt, &p.ServiceClass, &p.RoutingHint)
	if errors.Is(err, pgx.ErrNoRows) {
		return Payout{}, ErrNotFound
	}
	p.Stage, p.Metadata = Stage(stage), meta
	return p, err
}

// Create records a DEBITING payout, first retried by the resume job after
// firstRetry (the request path makes the first attempt). If the transfer_id
// exists, it returns that row and false.
func (s *Store) Create(ctx context.Context, r Request, firstRetry time.Duration) (Payout, bool, error) {
	var meta any
	if len(r.Metadata) > 0 {
		meta = string(r.Metadata)
	}
	p, err := scanPayout(s.db.QueryRow(ctx, `INSERT INTO payout.payouts (transfer_id, request_hash, client_id, account_id, amount,
		currency, bank_code, account_no, metadata, stage, next_attempt_at, trace_id, service_class, routing_hint)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, 'DEBITING', now() + make_interval(secs => $10), $11, nullif($12, ''),
			nullif($13, ''))
		ON CONFLICT (transfer_id) DO NOTHING RETURNING `+payoutColumns,
		r.TransferID, r.Hash(), r.ClientID, r.AccountID, r.Amount, r.Currency, r.Beneficiary.BankCode, r.Beneficiary.AccountNo,
		meta, firstRetry.Seconds(), r.TraceID, r.ServiceClass, r.RoutingHint))
	if err == nil {
		return p, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Payout{}, false, fmt.Errorf("insert payout: %w", err)
	}
	p, err = s.Get(ctx, r.TransferID)
	return p, false, err
}

func (s *Store) Get(ctx context.Context, transferID string) (Payout, error) {
	p, err := scanPayout(s.db.QueryRow(ctx, `SELECT `+payoutColumns+` FROM payout.payouts WHERE transfer_id = $1`, transferID))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Payout{}, fmt.Errorf("get payout: %w", err)
	}
	return p, err
}

// MarkRequested moves a DEBITING payout to REQUESTED with its settled debit
// and, in the same transaction, writes cmd to the outbox for
// money-out.commands.v1. It reports false, writing nothing, when the payout
// was no longer DEBITING: whoever moved it wrote the one command.
func (s *Store) MarkRequested(ctx context.Context, transferID, debitID string, cmd contract.Envelope) (bool, error) {
	msg, err := contract.Encode(cmd)
	if err != nil {
		return false, err
	}
	headers, err := json.Marshal(msg.Headers)
	if err != nil {
		return false, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("mark requested: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	tag, err := tx.Exec(ctx, `UPDATE payout.payouts SET stage = 'REQUESTED', debit_transaction_id = $2, updated_at = now()
		WHERE transfer_id = $1 AND stage = 'DEBITING'`, transferID, debitID)
	if err != nil {
		return false, fmt.Errorf("mark requested: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payout.outbox (event_id, topic, msg_key, payload, headers) VALUES ($1, $2, $3, $4, $5)`,
		msg.EventID, contract.TopicCommands, msg.Key, string(msg.Value), headers); err != nil {
		return false, fmt.Errorf("enqueue command: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("mark requested: commit: %w", err)
	}
	if s.notifier != nil {
		s.notifier.Notify()
	}
	return true, nil
}

// MarkRefused moves a DEBITING payout to REFUSED with the core's answer. It
// reports false when the payout was no longer DEBITING.
func (s *Store) MarkRefused(ctx context.Context, transferID string, status int, code string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE payout.payouts SET stage = 'REFUSED', refusal_status = $2, refusal_code = $3, updated_at = now()
		WHERE transfer_id = $1 AND stage = 'DEBITING'`, transferID, status, code)
	if err != nil {
		return false, fmt.Errorf("mark refused: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Reschedule counts a debit attempt that settled nothing and sets the next
// one after `after`.
func (s *Store) Reschedule(ctx context.Context, transferID string, after time.Duration) error {
	if _, err := s.db.Exec(ctx, `UPDATE payout.payouts SET debit_attempts = debit_attempts + 1,
		next_attempt_at = now() + make_interval(secs => $2), updated_at = now() WHERE transfer_id = $1 AND stage = 'DEBITING'`,
		transferID, after.Seconds()); err != nil {
		return fmt.Errorf("reschedule payout: %w", err)
	}
	return nil
}

// ListDue returns up to limit DEBITING payouts whose next attempt is due,
// oldest first.
func (s *Store) ListDue(ctx context.Context, limit int) ([]Payout, error) {
	rows, err := s.db.Query(ctx, `SELECT `+payoutColumns+` FROM payout.payouts
		WHERE stage = 'DEBITING' AND next_attempt_at <= now() ORDER BY next_attempt_at LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list due payouts: %w", err)
	}
	defer rows.Close()
	var out []Payout
	for rows.Next() {
		p, err := scanPayout(rows)
		if err != nil {
			return nil, fmt.Errorf("list due payouts: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// inTx runs fn in one transaction and wakes the relay after a commit that
// wrote to the outbox.
func (s *Store) inTx(ctx context.Context, fn func(tx pgx.Tx) (wrote bool, err error)) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	wrote, err := fn(tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if wrote && s.notifier != nil {
		s.notifier.Notify()
	}
	return nil
}

// enqueueAck writes ack for money-out.core-acks.v1. Its event id is derived
// from the result's, so writing it again is a no-op.
func enqueueAck(ctx context.Context, tx pgx.Tx, ack contract.Envelope) error {
	msg, err := contract.Encode(ack)
	if err != nil {
		return err
	}
	headers, err := json.Marshal(msg.Headers)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payout.outbox (event_id, topic, msg_key, payload, headers) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (event_id) DO NOTHING`, msg.EventID, contract.TopicCoreAcks, msg.Key, string(msg.Value), headers); err != nil {
		return fmt.Errorf("enqueue ack: %w", err)
	}
	return nil
}

func markProcessed(ctx context.Context, tx pgx.Tx, eventID string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO payout.processed_events (event_id, topic) VALUES ($1, $2) ON CONFLICT (event_id) DO NOTHING`,
		eventID, contract.TopicResults); err != nil {
		return fmt.Errorf("mark processed: %w", err)
	}
	return nil
}

// ApplySucceeded records a SUCCEEDED result on a REQUESTED payout and, in
// the same transaction, writes its ack. It reports false, writing nothing,
// when the payout wasn't REQUESTED.
func (s *Store) ApplySucceeded(ctx context.Context, transferID, resultEventID string, ack contract.Envelope) (bool, error) {
	var moved bool
	err := s.inTx(ctx, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `UPDATE payout.payouts SET stage = 'SUCCEEDED', result_event_id = $2, result_status = 'SUCCEEDED',
			updated_at = now() WHERE transfer_id = $1 AND stage = 'REQUESTED'`, transferID, resultEventID)
		if err != nil || tag.RowsAffected() == 0 {
			return false, err
		}
		moved = true
		if err := markProcessed(ctx, tx, resultEventID); err != nil {
			return false, err
		}
		return true, enqueueAck(ctx, tx, ack)
	})
	if err != nil {
		return false, fmt.Errorf("apply succeeded: %w", err)
	}
	return moved, nil
}

// MarkReleasing records a FAILED result on a REQUESTED payout: it is
// RELEASING until its void settles, first retried after firstRetry. It
// reports false when the payout wasn't REQUESTED.
func (s *Store) MarkReleasing(ctx context.Context, transferID, resultEventID string, firstRetry time.Duration) (bool, error) {
	var moved bool
	err := s.inTx(ctx, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `UPDATE payout.payouts SET stage = 'RELEASING', result_event_id = $2, result_status = 'FAILED',
			next_release_at = now() + make_interval(secs => $3), updated_at = now() WHERE transfer_id = $1 AND stage = 'REQUESTED'`,
			transferID, resultEventID, firstRetry.Seconds())
		if err != nil || tag.RowsAffected() == 0 {
			return false, err
		}
		moved = true
		return false, markProcessed(ctx, tx, resultEventID)
	})
	if err != nil {
		return false, fmt.Errorf("mark releasing: %w", err)
	}
	return moved, nil
}

// MarkReleased records a RELEASING payout's settled void and, in the same
// transaction, writes its ack. It reports false when the payout wasn't
// RELEASING.
func (s *Store) MarkReleased(ctx context.Context, transferID, voidID string, ack contract.Envelope) (bool, error) {
	var moved bool
	err := s.inTx(ctx, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `UPDATE payout.payouts SET stage = 'RELEASED', void_transaction_id = $2, updated_at = now()
			WHERE transfer_id = $1 AND stage = 'RELEASING'`, transferID, voidID)
		if err != nil || tag.RowsAffected() == 0 {
			return false, err
		}
		moved = true
		return true, enqueueAck(ctx, tx, ack)
	})
	if err != nil {
		return false, fmt.Errorf("mark released: %w", err)
	}
	return moved, nil
}

// EnsureAck writes a final payout's ack again: a no-op if it's in the outbox
// (published or not, until the purge), so a redelivered result is answered.
func (s *Store) EnsureAck(ctx context.Context, ack contract.Envelope) error {
	err := s.inTx(ctx, func(tx pgx.Tx) (bool, error) { return true, enqueueAck(ctx, tx, ack) })
	if err != nil {
		return fmt.Errorf("ensure ack: %w", err)
	}
	return nil
}

// RescheduleRelease counts a void attempt that settled nothing and sets the
// next one after `after`.
func (s *Store) RescheduleRelease(ctx context.Context, transferID string, after time.Duration) error {
	if _, err := s.db.Exec(ctx, `UPDATE payout.payouts SET release_attempts = release_attempts + 1,
		next_release_at = now() + make_interval(secs => $2), updated_at = now() WHERE transfer_id = $1 AND stage = 'RELEASING'`,
		transferID, after.Seconds()); err != nil {
		return fmt.Errorf("reschedule release: %w", err)
	}
	return nil
}

// ListReleasingDue returns up to limit RELEASING payouts whose next void
// attempt is due, oldest first.
func (s *Store) ListReleasingDue(ctx context.Context, limit int) ([]Payout, error) {
	rows, err := s.db.Query(ctx, `SELECT `+payoutColumns+` FROM payout.payouts
		WHERE stage = 'RELEASING' AND next_release_at <= now() ORDER BY next_release_at LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list releasing payouts: %w", err)
	}
	defer rows.Close()
	var out []Payout
	for rows.Next() {
		p, err := scanPayout(rows)
		if err != nil {
			return nil, fmt.Errorf("list releasing payouts: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Ping checks the database, for /readyz.
// InFlight is one currency's money in flight (Store.InFlight).
type InFlight struct {
	Currency         string
	Open             int64     // payouts in DEBITING, REQUESTED or RELEASING
	OpenAmount       int64     // their amounts, in minor units
	Oldest           time.Time // the oldest one's created_at
	OldestTransferID string
	Old              int64 // those created more than olderThan ago
	OldAmount        int64
}

// InFlight sums the payouts whose money isn't final, per currency, and
// those among them older than olderThan. Currencies with none are left out.
func (s *Store) InFlight(ctx context.Context, olderThan time.Duration) ([]InFlight, error) {
	rows, err := s.db.Query(ctx, `
		SELECT currency, count(*), sum(amount), min(created_at),
		       (array_agg(transfer_id::text ORDER BY created_at, transfer_id))[1],
		       count(*) FILTER (WHERE created_at < now() - make_interval(secs => $1)),
		       coalesce(sum(amount) FILTER (WHERE created_at < now() - make_interval(secs => $1)), 0)
		FROM payout.payouts WHERE stage IN ('DEBITING', 'REQUESTED', 'RELEASING')
		GROUP BY currency ORDER BY currency`, olderThan.Seconds())
	if err != nil {
		return nil, fmt.Errorf("payouts in flight: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (InFlight, error) {
		var f InFlight
		err := r.Scan(&f.Currency, &f.Open, &f.OpenAmount, &f.Oldest, &f.OldestTransferID, &f.Old, &f.OldAmount)
		return f, err
	})
	if err != nil {
		return nil, fmt.Errorf("payouts in flight: %w", err)
	}
	return out, nil
}

func (s *Store) Ping(ctx context.Context) error { return s.db.Ping(ctx) }
