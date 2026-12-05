// Package audit writes and verifies iam.audit_log, the append-only,
// hash-chained record of every identity and access change (spec/2026-12-05
// TRD - IAM §7).
//
// Each row's hash is sha256(prev_hash ‖ canonical JSON of the row), where
// the row is every column except id and hash. Appends take one advisory
// lock, so the chain never forks. Verify recomputes the hashes from what is
// stored, so an edited or deleted row is found.
//
// The package doesn't log: callers log their own events.
package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ZeroHash is the prev_hash of the first row.
const ZeroHash = "0000000000000000000000000000000000000000000000000000000000000000"

// lockKey serialises appends (pg_advisory_xact_lock), so each row reads the
// hash of the row committed just before it.
const lockKey = 0x1A4D0002

// timeFormat is how occurred_at enters the hash: UTC, microseconds, the
// precision Postgres stores.
const timeFormat = "2006-01-02T15:04:05.000000Z07:00"

type ActorKind string

const (
	ActorUser   ActorKind = "user"
	ActorSystem ActorKind = "system"
	ActorCLI    ActorKind = "cli"
	// ActorAnonymous is a caller not yet authenticated: a failed login.
	ActorAnonymous ActorKind = "anonymous"
)

// forbidden keys may not appear anywhere in Before or After (observability
// rules §6): the audit log outlives logs and must never hold a secret or PII.
var forbidden = map[string]bool{"password": true, "password_hash": true, "token": true, "token_hash": true, "email": true}

// Event is one audit row as a caller describes it.
type Event struct {
	ActorUserID          *string // required for ActorUser, absent otherwise
	ActorKind            ActorKind
	ActorIP, UserAgent   string // "" when unknown
	RequestID            string
	Action               string // e.g. group.member_added
	TargetType, TargetID string
	Before, After        map[string]any // the changed fields only
	Reason               string         // required by callers for admin changes; "" otherwise
}

// Row is an audit row as hashed: every column except id and hash.
type Row struct {
	OccurredAt           time.Time
	ActorUserID          *string
	ActorKind            ActorKind
	ActorIP, UserAgent   string
	RequestID            string
	Action               string
	TargetType, TargetID string
	Before, After        any
	Reason               string
}

// canonicalRow fixes the field order and spelling of the hashed form.
type canonicalRow struct {
	OccurredAt  string          `json:"occurred_at"`
	ActorUserID *string         `json:"actor_user_id"`
	ActorKind   ActorKind       `json:"actor_kind"`
	ActorIP     string          `json:"actor_ip"`
	UserAgent   string          `json:"user_agent"`
	RequestID   string          `json:"request_id"`
	Action      string          `json:"action"`
	TargetType  string          `json:"target_type"`
	TargetID    string          `json:"target_id"`
	Before      json.RawMessage `json:"before"`
	After       json.RawMessage `json:"after"`
	Reason      string          `json:"reason"`
	PrevHash    string          `json:"prev_hash"`
}

// Validate checks an event before it's written.
func (e Event) Validate() error {
	switch e.ActorKind {
	case ActorUser:
		if e.ActorUserID == nil {
			return errors.New("audit: a user actor needs actor_user_id")
		}
		if _, err := uuid.Parse(*e.ActorUserID); err != nil {
			return fmt.Errorf("audit: actor_user_id: %w", err)
		}
	case ActorSystem, ActorCLI, ActorAnonymous:
		if e.ActorUserID != nil {
			return fmt.Errorf("audit: a %s actor has no actor_user_id", e.ActorKind)
		}
	default:
		return fmt.Errorf("audit: unknown actor kind %q", e.ActorKind)
	}
	if e.Action == "" || len(e.Action) > 100 {
		return errors.New("audit: action must be 1-100 characters")
	}
	if e.TargetType == "" || e.TargetID == "" || len(e.TargetType) > 50 || len(e.TargetID) > 200 {
		return errors.New("audit: target_type (1-50) and target_id (1-200) are required")
	}
	if e.ActorIP != "" {
		if _, err := netip.ParseAddr(e.ActorIP); err != nil {
			return fmt.Errorf("audit: actor_ip: %w", err)
		}
	}
	if len([]rune(e.Reason)) > 500 || len([]rune(e.UserAgent)) > 512 || len(e.RequestID) > 100 {
		return errors.New("audit: reason (500), user_agent (512) or request_id (100) too long")
	}
	for _, m := range []map[string]any{e.Before, e.After} {
		if k := forbiddenKey(m); k != "" {
			return fmt.Errorf("audit: %q may not be recorded", k)
		}
	}
	return nil
}

func forbiddenKey(v any) string {
	switch t := v.(type) {
	case map[string]any:
		for k, sub := range t {
			if forbidden[strings.ToLower(k)] {
				return k
			}
			if f := forbiddenKey(sub); f != "" {
				return f
			}
		}
	case []any:
		for _, sub := range t {
			if f := forbiddenKey(sub); f != "" {
				return f
			}
		}
	}
	return ""
}

// canonicalJSON is v marshalled, decoded with numbers kept as written, and
// marshalled again: the same bytes whether v came from Go or back out of
// jsonb, which reorders keys and drops whitespace.
func canonicalJSON(v any) (json.RawMessage, error) {
	if v == nil {
		return json.RawMessage("null"), nil
	}
	b, ok := v.([]byte)
	if !ok {
		var err error
		if b, err = json.Marshal(v); err != nil {
			return nil, err
		}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	generic = normaliseNumbers(generic)
	return json.Marshal(generic)
}

// normaliseNumbers writes every number in one exact decimal form: integers
// without a fraction or exponent (2.0, 2e0 → 2), others with the fewest
// digits that are exact (2.50 → 2.5). jsonb rewrites numbers the same way,
// so a value hashes alike before and after the round trip.
func normaliseNumbers(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, sub := range t {
			t[k] = normaliseNumbers(sub)
		}
	case []any:
		for i, sub := range t {
			t[i] = normaliseNumbers(sub)
		}
	case json.Number:
		if d, ok := exactDecimal(t.String()); ok {
			return json.Number(d)
		}
	}
	return v
}

// exactDecimal formats the decimal number s exactly, without an exponent.
func exactDecimal(s string) (string, bool) {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return "", false
	}
	if r.IsInt() {
		return r.Num().String(), true
	}
	// A decimal string's denominator is 2^a·5^b; max(a, b) digits are exact.
	d := new(big.Int).Set(r.Denom())
	digits := 0
	for _, p := range []int64{2, 5} {
		n, pb, mod := 0, big.NewInt(p), new(big.Int)
		for {
			q, m := new(big.Int).QuoRem(d, pb, mod)
			if m.Sign() != 0 {
				break
			}
			d, n = q, n+1
		}
		digits = max(digits, n)
	}
	if d.Cmp(big.NewInt(1)) != 0 {
		return "", false // not a terminating decimal; leave as written
	}
	return r.FloatString(digits), true
}

// Hash returns the row's hash given the previous row's.
func Hash(prev string, r Row) (string, error) {
	before, err := canonicalJSON(r.Before)
	if err != nil {
		return "", fmt.Errorf("audit: before: %w", err)
	}
	after, err := canonicalJSON(r.After)
	if err != nil {
		return "", fmt.Errorf("audit: after: %w", err)
	}
	ip := r.ActorIP
	if ip != "" {
		a, err := netip.ParseAddr(ip)
		if err != nil {
			return "", fmt.Errorf("audit: actor_ip: %w", err)
		}
		ip = a.Unmap().String()
	}
	b, err := json.Marshal(canonicalRow{
		OccurredAt: r.OccurredAt.UTC().Truncate(time.Microsecond).Format(timeFormat), ActorUserID: r.ActorUserID,
		ActorKind: r.ActorKind, ActorIP: ip, UserAgent: r.UserAgent, RequestID: r.RequestID, Action: r.Action,
		TargetType: r.TargetType, TargetID: r.TargetID, Before: before, After: after, Reason: r.Reason, PrevHash: prev,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Writer appends to iam.audit_log.
type Writer struct{ now func() time.Time }

func NewWriter() *Writer { return &Writer{now: time.Now} }

// Append writes e in tx and returns its id. The row is part of tx: it
// commits or rolls back with the change it records.
func (w *Writer) Append(ctx context.Context, tx pgx.Tx, e Event) (int64, error) {
	if err := e.Validate(); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(lockKey)); err != nil {
		return 0, fmt.Errorf("audit: lock: %w", err)
	}
	prev := ZeroHash
	err := tx.QueryRow(ctx, `SELECT hash FROM iam.audit_log ORDER BY id DESC LIMIT 1`).Scan(&prev)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("audit: read last hash: %w", err)
	}
	var userID *string
	if e.ActorUserID != nil {
		s := strings.ToLower(*e.ActorUserID)
		userID = &s
	}
	ip := e.ActorIP
	if ip != "" {
		ip = netip.MustParseAddr(ip).Unmap().String()
	}
	var before, after any
	if e.Before != nil {
		before = e.Before
	}
	if e.After != nil {
		after = e.After
	}
	r := Row{OccurredAt: w.now().UTC().Truncate(time.Microsecond), ActorUserID: userID, ActorKind: e.ActorKind,
		ActorIP: ip, UserAgent: e.UserAgent, RequestID: e.RequestID, Action: e.Action, TargetType: e.TargetType,
		TargetID: e.TargetID, Before: before, After: after, Reason: e.Reason}
	hash, err := Hash(prev, r)
	if err != nil {
		return 0, err
	}
	beforeJSON, _ := canonicalJSON(before)
	afterJSON, _ := canonicalJSON(after)
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO iam.audit_log (occurred_at, actor_user_id, actor_kind, actor_ip, user_agent, request_id,
			action, target_type, target_id, before, after, reason, prev_hash, hash)
		VALUES ($1, $2, $3, nullif($4, '')::inet, nullif($5, ''), nullif($6, ''), $7, $8, $9,
			nullif($10::text, 'null')::jsonb, nullif($11::text, 'null')::jsonb, nullif($12, ''), $13, $14)
		RETURNING id`,
		r.OccurredAt, userID, string(r.ActorKind), ip, r.UserAgent, r.RequestID, r.Action, r.TargetType, r.TargetID,
		string(beforeJSON), string(afterJSON), r.Reason, prev, hash).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("audit: insert: %w", err)
	}
	return id, nil
}

// BreakError is the first row whose prev_hash or hash doesn't match.
type BreakError struct {
	ID     int64
	Reason string // prev_hash_mismatch or hash_mismatch
}

func (e *BreakError) Error() string {
	return fmt.Sprintf("audit chain broken at id %d (%s)", e.ID, e.Reason)
}

// DB is what Verify reads with (*pgxpool.Pool, pgx.Tx).
type DB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Verify checks every row after fromID (0: from the start) and returns the
// last id it verified. On a mismatch the error is a *BreakError and lastID
// is the last good row.
func Verify(ctx context.Context, db DB, fromID int64) (lastID int64, err error) {
	prev := ZeroHash
	if fromID > 0 {
		if err := db.QueryRow(ctx, `SELECT hash FROM iam.audit_log WHERE id = $1`, fromID).Scan(&prev); err != nil {
			return 0, fmt.Errorf("audit: read row %d: %w", fromID, err)
		}
	}
	lastID = fromID
	const batch = 1000
	for {
		rows, err := db.Query(ctx, `SELECT id, occurred_at, actor_user_id::text, actor_kind, coalesce(host(actor_ip), ''),
				coalesce(user_agent, ''), coalesce(request_id, ''), action, target_type, target_id,
				before::text, after::text, coalesce(reason, ''), prev_hash, hash
			FROM iam.audit_log WHERE id > $1 ORDER BY id LIMIT $2`, lastID, batch)
		if err != nil {
			return lastID, fmt.Errorf("audit: read: %w", err)
		}
		n := 0
		for rows.Next() {
			n++
			var (
				id               int64
				r                Row
				kind             string
				before, after    *string
				rowPrev, rowHash string
			)
			if err := rows.Scan(&id, &r.OccurredAt, &r.ActorUserID, &kind, &r.ActorIP, &r.UserAgent, &r.RequestID,
				&r.Action, &r.TargetType, &r.TargetID, &before, &after, &r.Reason, &rowPrev, &rowHash); err != nil {
				rows.Close()
				return lastID, fmt.Errorf("audit: scan: %w", err)
			}
			r.ActorKind = ActorKind(kind)
			if before != nil {
				r.Before = []byte(*before)
			}
			if after != nil {
				r.After = []byte(*after)
			}
			if rowPrev != prev {
				rows.Close()
				return lastID, &BreakError{ID: id, Reason: "prev_hash_mismatch"}
			}
			want, err := Hash(prev, r)
			if err != nil {
				rows.Close()
				return lastID, fmt.Errorf("audit: hash row %d: %w", id, err)
			}
			if want != rowHash {
				rows.Close()
				return lastID, &BreakError{ID: id, Reason: "hash_mismatch"}
			}
			prev, lastID = rowHash, id
		}
		if err := rows.Err(); err != nil {
			return lastID, fmt.Errorf("audit: read: %w", err)
		}
		if n < batch {
			return lastID, nil
		}
	}
}
