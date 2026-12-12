// Package repository is money-out-middleware's Postgres access (spec/money-out
// TRD §5): transfers, attempts, the outbox and consumer deduplication. Like
// the core's repositories it never logs; it returns wrapped errors.
package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

var (
	ErrNotFound        = errors.New("money-out: transfer not found")
	ErrVersionConflict = errors.New("money-out: transfer changed concurrently")
	ErrStreamVersion   = errors.New("money-out: journal event does not follow the transfer's version")
	ErrAttemptOpen     = errors.New("money-out: the transfer already has an open attempt")
)

const pgUniqueViolation = "23505"

// Transfer is a row of transfers.
type Transfer struct {
	ID                string
	PayloadHash       string
	Amount            int64
	Currency          string
	BankCode          string
	AccountNo         string
	Metadata          json.RawMessage
	CoreTransactionID string
	State             transfer.State
	Version           int64
	Routing           json.RawMessage
	RoutingShadow     json.RawMessage // the engine that didn't act, in shadow mode (orchestrator O2.3); nil otherwise
	RoutingMode       string          // v1, shadow or active when routed; "" before O2.3 or before routing
	// Reroutes are the engine v2's re-rankings at failover in active mode
	// (orchestrator O2.4), a JSON array of {after_attempt, from_index,
	// routing}; nil when never rerouted.
	Reroutes       json.RawMessage
	CurrentAttempt int
	CoreAck        string
	// The core's acknowledgement (M5.2): its entry (DEBIT_FINAL or VOID) and
	// that entry's transaction id, set when CoreAck becomes done.
	CoreAckEntry         string
	CoreAckTransactionID string
	CoreAckedAt          *time.Time
	TraceID              string
	RequestedAt          time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
	CandidateIndex       int        // the routing candidate the next or current attempt uses
	SameNodeRetries      int        // retries of that candidate so far (P§3.3)
	NextDispatchAt       *time.Time // not before: a same-node retry's backoff
	ReviewReason         string     // why NEEDS_MANUAL_REVIEW: inquiry_deadline or late_event
	// From the command's origin (orchestrator O1.1): the caller ("" when
	// unknown), the service class (asked for, or derived from the amount)
	// and when the transfer should be final. SLADeadline is nil for a
	// transfer from before migration 007.
	ClientID     string
	ServiceClass string
	SLADeadline  *time.Time
	// RoutingHint is the bank middleware the command's origin.routing_hint
	// prefers, "" without one (orchestrator O4.4): soft, read by the
	// engine v2's preference scorer.
	RoutingHint string
	// SLADeadlineIn is how long after created_at InsertTransfer sets
	// SLADeadline; it is only read by InsertTransfer.
	SLADeadlineIn time.Duration
	// SLATargetMs is the class's SLI-2 target when it was received, nil
	// without one; CompletedAt is when it became SUCCEEDED or FAILED (O1.4).
	SLATargetMs *int64
	CompletedAt *time.Time
}

// Attempt is a row of attempts.
type Attempt struct {
	TransferID      string
	AttemptNo       int
	RequestID       string
	AttemptSeq      int64 // from the attempt_seq sequence; 0 for an attempt from before it (#99)
	BankMiddleware  string
	Rail            string
	Status          string
	Reason          string
	RetryElsewhere  bool
	ReachedBank     bool
	BankReference   string
	BankRawCode     string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	NextInquiryAt   *time.Time
	InquiryDeadline *time.Time
	// Timing (orchestrator O1.3): when MOM first heard from the route (a
	// synchronous answer, a bank event or an inquiry's answer; never a
	// timeout), when the attempt first became UNKNOWN, and when it became
	// SUCCEEDED or FAILED. Each is set once: UpdateAttempt never moves one.
	FirstAnswerAt *time.Time
	UnknownAt     *time.Time
	FinalAt       *time.Time
	// Cost (orchestrator O3.1): the route's expected fee when the attempt
	// was claimed (nil: unpriced), the fee the bank reported (O3.2), and the
	// WIB business date the attempt was counted on in route_usage_daily
	// (nil: not counted, or given back).
	ExpectedCost *int64
	ActualFee    *int64
	FeeCurrency  string
	UsageDate    *time.Time
}

// Inquiry is the status inquiry for the attempt, naming it as it was sent.
func (a Attempt) Inquiry() contract.StatusInquiry {
	return contract.StatusInquiry{TransferID: a.TransferID, RequestID: a.RequestID, AttemptSeq: a.AttemptSeq}
}

// Open reports an attempt still in flight.
func (a Attempt) Open() bool {
	switch a.Status {
	case "DISPATCHING", "ACCEPTED", "PROCESSING", "UNKNOWN":
		return true
	}
	return false
}

// Notifier wakes the outbox relay after a commit that wrote outbox rows
// (outbox.Notifier); nil leaves the relay to its poll.
type Notifier interface{ Notify() }

type Store struct {
	db       *pgxpool.Pool
	notifier Notifier
}

func NewStore(db *pgxpool.Pool) *Store { return &Store{db: db} }

// WithNotifier sets the relay notifier.
func (s *Store) WithNotifier(n Notifier) *Store { s.notifier = n; return s }

// DB is the pool, for the outbox relay's repository and for tests.
func (s *Store) DB() *pgxpool.Pool { return s.db }

// InTx runs fn in one transaction and commits if fn returns nil. After a
// commit that wrote outbox rows it wakes the relay, never from inside the
// transaction (TRD L§7.3).
func (s *Store) InTx(ctx context.Context, fn func(*Tx) error) error {
	ptx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer ptx.Rollback(context.WithoutCancel(ctx)) // no-op after Commit
	tx := &Tx{tx: ptx}
	if err := fn(tx); err != nil {
		return err
	}
	if err := ptx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	if tx.wrote && s.notifier != nil {
		s.notifier.Notify()
	}
	return nil
}

const transferColumns = `transfer_id, payload_hash, amount, currency, bank_code, account_no, metadata,
	coalesce(core_transaction_id, ''), state, version, routing, current_attempt, core_ack, trace_id,
	requested_at, created_at, updated_at, candidate_index, same_node_retries, next_dispatch_at, coalesce(review_reason, ''),
	coalesce(core_ack_entry, ''), coalesce(core_ack_transaction_id, ''), core_acked_at,
	client_id, service_class, sla_deadline, sla_target_ms, completed_at, routing_shadow, coalesce(routing_mode, ''), reroutes,
	coalesce(routing_hint, '')`

func scanTransfer(row pgx.Row) (Transfer, error) {
	var t Transfer
	var state string
	err := row.Scan(&t.ID, &t.PayloadHash, &t.Amount, &t.Currency, &t.BankCode, &t.AccountNo, &t.Metadata,
		&t.CoreTransactionID, &state, &t.Version, &t.Routing, &t.CurrentAttempt, &t.CoreAck, &t.TraceID,
		&t.RequestedAt, &t.CreatedAt, &t.UpdatedAt, &t.CandidateIndex, &t.SameNodeRetries, &t.NextDispatchAt, &t.ReviewReason,
		&t.CoreAckEntry, &t.CoreAckTransactionID, &t.CoreAckedAt,
		&t.ClientID, &t.ServiceClass, &t.SLADeadline, &t.SLATargetMs, &t.CompletedAt, &t.RoutingShadow, &t.RoutingMode, &t.Reroutes,
		&t.RoutingHint)
	if errors.Is(err, pgx.ErrNoRows) {
		return Transfer{}, ErrNotFound
	}
	t.State = transfer.State(state)
	return t, err
}

// GetTransfer reads a transfer and its attempts, outside any transaction.
func (s *Store) GetTransfer(ctx context.Context, id string) (Transfer, []Attempt, error) {
	t, err := scanTransfer(s.db.QueryRow(ctx, `SELECT `+transferColumns+` FROM transfers WHERE transfer_id = $1`, id))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Transfer{}, nil, err
		}
		return Transfer{}, nil, fmt.Errorf("get transfer: %w", err)
	}
	rows, err := s.db.Query(ctx, `SELECT `+attemptColumns+` FROM attempts WHERE transfer_id = $1 ORDER BY attempt_no`, id)
	if err != nil {
		return Transfer{}, nil, fmt.Errorf("list attempts: %w", err)
	}
	defer rows.Close()
	var out []Attempt
	for rows.Next() {
		a, err := scanAttempt(rows)
		if err != nil {
			return Transfer{}, nil, fmt.Errorf("list attempts: %w", err)
		}
		out = append(out, a)
	}
	return t, out, rows.Err()
}

const attemptColumns = `transfer_id::text, attempt_no, request_id::text, bank_middleware, rail, status, coalesce(reason, ''),
	retry_elsewhere, reached_bank, coalesce(bank_reference, ''), coalesce(bank_raw_code, ''), created_at, updated_at,
	next_inquiry_at, inquiry_deadline, coalesce(attempt_seq, 0), first_answer_at, unknown_at, final_at,
	expected_cost, actual_fee, coalesce(fee_currency, ''), usage_date`

func scanAttempt(row pgx.Row) (Attempt, error) {
	var a Attempt
	err := row.Scan(&a.TransferID, &a.AttemptNo, &a.RequestID, &a.BankMiddleware, &a.Rail, &a.Status, &a.Reason,
		&a.RetryElsewhere, &a.ReachedBank, &a.BankReference, &a.BankRawCode, &a.CreatedAt, &a.UpdatedAt,
		&a.NextInquiryAt, &a.InquiryDeadline, &a.AttemptSeq, &a.FirstAnswerAt, &a.UnknownAt, &a.FinalAt,
		&a.ExpectedCost, &a.ActualFee, &a.FeeCurrency, &a.UsageDate)
	if errors.Is(err, pgx.ErrNoRows) {
		return Attempt{}, ErrNotFound
	}
	return a, err
}

// Tx is one transaction's view of the store.
type Tx struct {
	tx    pgx.Tx
	wrote bool
}

// InsertTransfer inserts t at version 1 with its TransferReceived journal
// event. created is false, and nothing is written, when the transfer_id
// already exists: the idempotency gate.
func (x *Tx) InsertTransfer(ctx context.Context, t Transfer, received contract.Envelope) (created bool, err error) {
	if received.StreamVersion != 1 {
		return false, ErrStreamVersion
	}
	tag, err := x.tx.Exec(ctx, `INSERT INTO transfers (transfer_id, payload_hash, amount, currency, bank_code, account_no,
		metadata, core_transaction_id, state, trace_id, requested_at, client_id, service_class, sla_deadline, sla_target_ms,
		routing_hint)
		VALUES ($1, $2, $3, $4, $5, $6, $7, nullif($8, ''), $9, $10, $11, $12, coalesce(nullif($13, ''), 'instant'),
			CASE WHEN $14::bigint > 0 THEN now() + make_interval(secs => $14::bigint / 1000.0) END, $15, nullif($16, ''))
		ON CONFLICT (transfer_id) DO NOTHING`,
		t.ID, t.PayloadHash, t.Amount, t.Currency, t.BankCode, t.AccountNo, nullJSON(t.Metadata), t.CoreTransactionID,
		string(t.State), t.TraceID, t.RequestedAt, t.ClientID, t.ServiceClass, t.SLADeadlineIn.Milliseconds(), t.SLATargetMs,
		t.RoutingHint)
	if err != nil {
		return false, fmt.Errorf("insert transfer: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	return true, x.Enqueue(ctx, contract.TopicJournal, received)
}

// LockTransfer reads a transfer FOR UPDATE.
func (x *Tx) LockTransfer(ctx context.Context, id string) (Transfer, error) {
	t, err := scanTransfer(x.tx.QueryRow(ctx, `SELECT `+transferColumns+` FROM transfers WHERE transfer_id = $1 FOR UPDATE`, id))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Transfer{}, fmt.Errorf("lock transfer: %w", err)
	}
	return t, err
}

// Transition moves the transfer from state `from` at `version` to `to`, as a
// compare-and-set, and journals ev (whose stream_version must be version+1)
// in the same transaction. It returns the new version.
func (x *Tx) Transition(ctx context.Context, id string, from transfer.State, version int64, to transfer.State, ev contract.Envelope) (int64, error) {
	return x.transition(ctx, id, from, version, to, ev, nil)
}

// Finish is Transition to a terminal state that also records completedAt
// (O1.4).
func (x *Tx) Finish(ctx context.Context, id string, from transfer.State, version int64, to transfer.State, ev contract.Envelope, completedAt time.Time) (int64, error) {
	return x.transition(ctx, id, from, version, to, ev, &completedAt)
}

func (x *Tx) transition(ctx context.Context, id string, from transfer.State, version int64, to transfer.State, ev contract.Envelope, completedAt *time.Time) (int64, error) {
	if err := transfer.Apply(from, to); err != nil {
		return 0, err
	}
	if ev.StreamVersion != version+1 || ev.StreamID != id {
		return 0, ErrStreamVersion
	}
	tag, err := x.tx.Exec(ctx, `UPDATE transfers SET state = $4, version = version + 1, updated_at = now(),
		completed_at = coalesce($5, completed_at)
		WHERE transfer_id = $1 AND state = $2 AND version = $3`, id, string(from), version, string(to), completedAt)
	if err != nil {
		return 0, fmt.Errorf("transition: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return 0, ErrVersionConflict
	}
	return version + 1, x.Enqueue(ctx, contract.TopicJournal, ev)
}

// Record journals ev without a state change (a rejected duplicate, a bank
// event): the version still moves on, so the stream stays gapless.
func (x *Tx) Record(ctx context.Context, id string, version int64, ev contract.Envelope) (int64, error) {
	if ev.StreamVersion != version+1 || ev.StreamID != id {
		return 0, ErrStreamVersion
	}
	tag, err := x.tx.Exec(ctx, `UPDATE transfers SET version = version + 1, updated_at = now()
		WHERE transfer_id = $1 AND version = $2`, id, version)
	if err != nil {
		return 0, fmt.Errorf("record: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return 0, ErrVersionConflict
	}
	return version + 1, x.Enqueue(ctx, contract.TopicJournal, ev)
}

// InsertAttempt adds an attempt and returns its attempt_seq. A second open
// attempt for the transfer is ErrAttemptOpen (the partial unique index,
// P§3.2).
func (x *Tx) InsertAttempt(ctx context.Context, a Attempt) (int64, error) {
	var seq int64
	err := x.tx.QueryRow(ctx, `INSERT INTO attempts (transfer_id, attempt_no, request_id, bank_middleware, rail, status, expected_cost, usage_date)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING attempt_seq`, a.TransferID, a.AttemptNo, a.RequestID, a.BankMiddleware, a.Rail, a.Status,
		a.ExpectedCost, a.UsageDate).Scan(&seq)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation && pgErr.ConstraintName == "attempts_one_open" {
		return 0, ErrAttemptOpen
	}
	if err != nil {
		return 0, fmt.Errorf("insert attempt: %w", err)
	}
	return seq, nil
}

// Enqueue writes envelopes to the outbox for topic.
func (x *Tx) Enqueue(ctx context.Context, topic string, events ...contract.Envelope) error {
	for _, ev := range events {
		msg, err := contract.Encode(ev)
		if err != nil {
			return err
		}
		headers, err := json.Marshal(msg.Headers)
		if err != nil {
			return err
		}
		if _, err := x.tx.Exec(ctx, `INSERT INTO outbox (event_id, topic, msg_key, payload, headers) VALUES ($1, $2, $3, $4, $5)`,
			msg.EventID, topic, msg.Key, msg.Value, headers); err != nil {
			return fmt.Errorf("enqueue %s: %w", ev.EventType, err)
		}
		x.wrote = true
	}
	return nil
}

// MarkProcessed records that a consumed event was handled. first is false
// when it already was: the caller skips it.
func (x *Tx) MarkProcessed(ctx context.Context, eventID, topic string) (first bool, err error) {
	tag, err := x.tx.Exec(ctx, `INSERT INTO processed_events (event_id, topic) VALUES ($1, $2) ON CONFLICT (event_id) DO NOTHING`, eventID, topic)
	if err != nil {
		return false, fmt.Errorf("mark processed: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func nullJSON(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// ListInState returns up to limit transfer ids in state, oldest change
// first. A worker then locks each one and re-checks its state.
func (s *Store) ListInState(ctx context.Context, state transfer.State, limit int) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT transfer_id::text FROM transfers WHERE state = $1 ORDER BY updated_at LIMIT $2`, string(state), limit)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", state, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list %s: %w", state, err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// TryLockTransfer reads a transfer FOR UPDATE SKIP LOCKED: ok is false when
// another worker holds it.
func (x *Tx) TryLockTransfer(ctx context.Context, id string) (t Transfer, ok bool, err error) {
	t, err = scanTransfer(x.tx.QueryRow(ctx, `SELECT `+transferColumns+` FROM transfers WHERE transfer_id = $1 FOR UPDATE SKIP LOCKED`, id))
	switch {
	case errors.Is(err, ErrNotFound):
		return Transfer{}, false, nil
	case err != nil:
		return Transfer{}, false, fmt.Errorf("lock transfer: %w", err)
	}
	return t, true, nil
}

// SetRouting stores the routing decision that acts (P§3.1), the one the
// other engine made in shadow mode (shadow, nil otherwise), and the mode
// (orchestrator O2.3).
func (x *Tx) SetRouting(ctx context.Context, id string, routing, shadow json.RawMessage, mode string) error {
	if _, err := x.tx.Exec(ctx, `UPDATE transfers SET routing = $2, routing_shadow = $3, routing_mode = $4, updated_at = now()
		WHERE transfer_id = $1`, id, routing, shadow, mode); err != nil {
		return fmt.Errorf("set routing: %w", err)
	}
	return nil
}

// ListRoutedBetween are the transfers received in [from, to) that were
// routed, oldest first (routing simulate --replay, orchestrator O2.5).
func (s *Store) ListRoutedBetween(ctx context.Context, from, to time.Time) ([]Transfer, error) {
	rows, err := s.db.Query(ctx, `SELECT `+transferColumns+` FROM transfers
		WHERE created_at >= $1 AND created_at < $2 AND routing IS NOT NULL ORDER BY created_at, transfer_id`, from, to)
	if err != nil {
		return nil, fmt.Errorf("list routed transfers: %w", err)
	}
	defer rows.Close()
	var out []Transfer
	for rows.Next() {
		t, err := scanTransfer(rows)
		if err != nil {
			return nil, fmt.Errorf("list routed transfers: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// AppendReroute appends one re-ranking at failover (orchestrator O2.4) to
// the transfer's reroutes and points the next attempt at its first route:
// candidate index from, no same-node retry, no wait.
func (x *Tx) AppendReroute(ctx context.Context, id string, entry json.RawMessage, from int) error {
	if _, err := x.tx.Exec(ctx, `UPDATE transfers SET reroutes = coalesce(reroutes, '[]'::jsonb) || jsonb_build_array($2::jsonb),
		candidate_index = $3, same_node_retries = 0, next_dispatch_at = NULL, updated_at = now() WHERE transfer_id = $1`, id, entry, from); err != nil {
		return fmt.Errorf("append reroute: %w", err)
	}
	return nil
}

// Attempts are the transfer's attempts, in order, inside the transaction.
func (x *Tx) Attempts(ctx context.Context, transferID string) ([]Attempt, error) {
	rows, err := x.tx.Query(ctx, `SELECT `+attemptColumns+` FROM attempts WHERE transfer_id = $1 ORDER BY attempt_no`, transferID)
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

// SetCoreAckDone records the core's acknowledgement of a pending result.
// It reports false if the ack wasn't pending (already done, or no result).
func (x *Tx) SetCoreAckDone(ctx context.Context, id, entry, coreTransactionID string) (bool, error) {
	tag, err := x.tx.Exec(ctx, `UPDATE transfers SET core_ack = 'done', core_ack_entry = $2, core_ack_transaction_id = $3,
		core_acked_at = now(), updated_at = now() WHERE transfer_id = $1 AND core_ack = 'pending'`, id, entry, coreTransactionID)
	if err != nil {
		return false, fmt.Errorf("set core_ack done: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// SetCoreAckPending marks that a terminal result went to the core and its
// acknowledgement is awaited (P§3.4a #4).
func (x *Tx) SetCoreAckPending(ctx context.Context, id string) error {
	if _, err := x.tx.Exec(ctx, `UPDATE transfers SET core_ack = 'pending', updated_at = now() WHERE transfer_id = $1 AND core_ack = 'none'`, id); err != nil {
		return fmt.Errorf("set core_ack: %w", err)
	}
	return nil
}

// ListDispatchable returns up to limit transfers waiting for an attempt
// (ROUTED, or ATTEMPT_FAILED with a next candidate or a retry due).
func (s *Store) ListDispatchable(ctx context.Context, now time.Time, limit int) ([]string, error) {
	return s.ids(ctx, `SELECT transfer_id::text FROM transfers WHERE state IN ('ROUTED', 'ATTEMPT_FAILED')
		AND (next_dispatch_at IS NULL OR next_dispatch_at <= $1) ORDER BY updated_at LIMIT $2`, now, limit)
}

// Overdue is a transfer past its deadline with an attempt open (O5.2).
type Overdue struct {
	TransferID, ServiceClass, ClientID, State, BankMiddleware, Rail string
	AttemptNo                                                       int
	SLADeadline, CreatedAt                                          time.Time
}

// MarkOverdueOpen marks up to limit transfers past their sla_deadline with
// an attempt open (DISPATCHING, ACCEPTED, PROCESSING, UNKNOWN), not marked
// before, and returns them: each is returned once (orchestrator O5.2).
func (s *Store) MarkOverdueOpen(ctx context.Context, now time.Time, limit int) ([]Overdue, error) {
	rows, err := s.db.Query(ctx, `WITH due AS (
			SELECT transfer_id FROM transfers WHERE sla_overdue_at IS NULL AND sla_deadline < $1
			AND state IN ('DISPATCHING', 'ACCEPTED', 'PROCESSING', 'UNKNOWN') ORDER BY sla_deadline LIMIT $2 FOR UPDATE SKIP LOCKED)
		UPDATE transfers t SET sla_overdue_at = $1 FROM due WHERE t.transfer_id = due.transfer_id
		RETURNING t.transfer_id::text, coalesce(t.service_class, ''), coalesce(t.client_id, ''), t.state, t.current_attempt,
			coalesce((SELECT a.bank_middleware FROM attempts a WHERE a.transfer_id = t.transfer_id AND a.attempt_no = t.current_attempt), ''),
			coalesce((SELECT a.rail FROM attempts a WHERE a.transfer_id = t.transfer_id AND a.attempt_no = t.current_attempt), ''),
			t.sla_deadline, t.created_at`, now, limit)
	if err != nil {
		return nil, fmt.Errorf("mark overdue: %w", err)
	}
	defer rows.Close()
	var out []Overdue
	for rows.Next() {
		var o Overdue
		if err := rows.Scan(&o.TransferID, &o.ServiceClass, &o.ClientID, &o.State, &o.AttemptNo, &o.BankMiddleware, &o.Rail,
			&o.SLADeadline, &o.CreatedAt); err != nil {
			return nil, fmt.Errorf("mark overdue: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// AttemptRef names an attempt.
type AttemptRef struct {
	TransferID string
	AttemptNo  int
}

// ListInquiriesDue returns up to limit current, open attempts whose next
// inquiry is due, on transfers still in flight.
func (s *Store) ListInquiriesDue(ctx context.Context, now time.Time, limit int) ([]AttemptRef, error) {
	rows, err := s.db.Query(ctx, `SELECT a.transfer_id::text, a.attempt_no FROM attempts a JOIN transfers t USING (transfer_id)
		WHERE a.status IN ('DISPATCHING', 'ACCEPTED', 'PROCESSING', 'UNKNOWN') AND a.next_inquiry_at <= $1
		AND t.current_attempt = a.attempt_no AND t.state IN ('DISPATCHING', 'ACCEPTED', 'PROCESSING', 'UNKNOWN')
		ORDER BY a.next_inquiry_at LIMIT $2`, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list inquiries: %w", err)
	}
	defer rows.Close()
	var out []AttemptRef
	for rows.Next() {
		var r AttemptRef
		if err := rows.Scan(&r.TransferID, &r.AttemptNo); err != nil {
			return nil, fmt.Errorf("list inquiries: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ids(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// AttemptByRequestID finds an attempt by the request_id a bank event names.
func (s *Store) AttemptByRequestID(ctx context.Context, requestID string) (Attempt, error) {
	a, err := scanAttempt(s.db.QueryRow(ctx, `SELECT `+attemptColumns+` FROM attempts WHERE request_id = $1`, requestID))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Attempt{}, fmt.Errorf("attempt by request_id: %w", err)
	}
	return a, err
}

// GetAttempt reads one attempt; the caller holds the transfer's lock.
func (x *Tx) GetAttempt(ctx context.Context, transferID string, attemptNo int) (Attempt, error) {
	a, err := scanAttempt(x.tx.QueryRow(ctx, `SELECT `+attemptColumns+` FROM attempts WHERE transfer_id = $1 AND attempt_no = $2`, transferID, attemptNo))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Attempt{}, fmt.Errorf("get attempt: %w", err)
	}
	return a, err
}

// UpdateAttempt writes an attempt's status, result and inquiry schedule.
func (x *Tx) UpdateAttempt(ctx context.Context, a Attempt) error {
	_, err := x.tx.Exec(ctx, `UPDATE attempts SET status = $3, reason = nullif($4, ''), retry_elsewhere = $5, reached_bank = $6,
		bank_reference = nullif($7, ''), bank_raw_code = nullif($8, ''), next_inquiry_at = $9, inquiry_deadline = $10, updated_at = now(),
		first_answer_at = coalesce(first_answer_at, $11), final_at = coalesce(final_at, $12),
		unknown_at = coalesce(unknown_at, CASE WHEN $3 = 'UNKNOWN' THEN coalesce($13, now()) END),
		actual_fee = $14, fee_currency = nullif($15, '')
		WHERE transfer_id = $1 AND attempt_no = $2`, a.TransferID, a.AttemptNo, a.Status, a.Reason, a.RetryElsewhere, a.ReachedBank,
		a.BankReference, a.BankRawCode, a.NextInquiryAt, a.InquiryDeadline, a.FirstAnswerAt, a.FinalAt, a.UnknownAt,
		a.ActualFee, a.FeeCurrency)
	if err != nil {
		return fmt.Errorf("update attempt: %w", err)
	}
	return nil
}

// SetCurrentAttempt points the transfer at its new attempt and clears the
// dispatch schedule.
func (x *Tx) SetCurrentAttempt(ctx context.Context, transferID string, attemptNo int) error {
	if _, err := x.tx.Exec(ctx, `UPDATE transfers SET current_attempt = $2, next_dispatch_at = NULL, updated_at = now() WHERE transfer_id = $1`,
		transferID, attemptNo); err != nil {
		return fmt.Errorf("set current attempt: %w", err)
	}
	return nil
}

// SetDispatchPlan records which candidate goes next, its retry count and
// when (P§3.3).
func (x *Tx) SetDispatchPlan(ctx context.Context, transferID string, candidateIndex, retries int, at *time.Time) error {
	if _, err := x.tx.Exec(ctx, `UPDATE transfers SET candidate_index = $2, same_node_retries = $3, next_dispatch_at = $4, updated_at = now()
		WHERE transfer_id = $1`, transferID, candidateIndex, retries, at); err != nil {
		return fmt.Errorf("set dispatch plan: %w", err)
	}
	return nil
}

// SetReviewReason records why a transfer is parked; late_event is never
// replaced by inquiry_deadline.
func (x *Tx) SetReviewReason(ctx context.Context, transferID, reason string) error {
	if _, err := x.tx.Exec(ctx, `UPDATE transfers SET review_reason = CASE WHEN review_reason = 'late_event' THEN review_reason ELSE $2 END,
		updated_at = now() WHERE transfer_id = $1`, transferID, reason); err != nil {
		return fmt.Errorf("set review reason: %w", err)
	}
	return nil
}
