package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/policy"
)

// PolicyChannel is the NOTIFY channel a policy change announces itself on,
// at its commit; every instance's policy.Cache LISTENs (orchestrator T§7.2).
const PolicyChannel = "policy_changed"

// ErrPolicyNotFound is a retire of a policy_id client_policies doesn't have.
var ErrPolicyNotFound = errors.New("money-out: policy not found")

const policyColumns = `policy_id::text, client_id, kind, coalesce(mode, ''), bank_middlewares, rails, match, coalesce(on_unavailable, ''),
	valid_from, valid_until, reason, created_by, created_at, coalesce(retired_at, 'epoch'), coalesce(retired_by, ''),
	coalesce(retire_reason, ''), version`

func scanPolicy(row pgx.Row) (policy.Policy, error) {
	var (
		p     policy.Policy
		match []byte
	)
	err := row.Scan(&p.ID, &p.ClientID, &p.Kind, &p.Mode, &p.BankMiddlewares, &p.Rails, &match, &p.OnUnavailable,
		&p.ValidFrom, &p.ValidUntil, &p.Reason, &p.CreatedBy, &p.CreatedAt, &p.RetiredAt, &p.RetiredBy, &p.RetireReason, &p.Version)
	if err != nil {
		return policy.Policy{}, err
	}
	if p.RetiredAt.Unix() == 0 {
		p.RetiredAt = time.Time{}
	}
	if err := json.Unmarshal(match, &p.Match); err != nil {
		return policy.Policy{}, fmt.Errorf("policy %s match: %w", p.ID, err)
	}
	return p, nil
}

func collectPolicies(rows pgx.Rows, what string) ([]policy.Policy, error) {
	defer rows.Close()
	var out []policy.Policy
	for rows.Next() {
		p, err := scanPolicy(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

// LivePolicies returns every policy that isn't retired and hasn't expired
// at now, including those not valid yet: what each instance's cache holds.
func (s *Store) LivePolicies(ctx context.Context, now time.Time) ([]policy.Policy, error) {
	rows, err := s.db.Query(ctx, `SELECT `+policyColumns+` FROM client_policies
		WHERE retired_at IS NULL AND valid_until > $1 ORDER BY created_at, policy_id`, now)
	if err != nil {
		return nil, fmt.Errorf("live policies: %w", err)
	}
	return collectPolicies(rows, "live policies")
}

// ListPolicies is `policy list`: the client's ("" = every client) live
// policies, or with all every row ever added, newest first.
func (s *Store) ListPolicies(ctx context.Context, clientID string, all bool, now time.Time) ([]policy.Policy, error) {
	rows, err := s.db.Query(ctx, `SELECT `+policyColumns+` FROM client_policies
		WHERE ($1 = '' OR client_id = $1) AND ($2 OR (retired_at IS NULL AND valid_until > $3))
		ORDER BY created_at DESC, policy_id`, clientID, all, now)
	if err != nil {
		return nil, fmt.Errorf("list policies: %w", err)
	}
	return collectPolicies(rows, "list policies")
}

// LockClientPolicies takes the client's advisory lock until the
// transaction ends, so two `policy add` for one client check conflicts one
// after the other, and returns the client's policies that are neither
// retired nor expired at now.
func (x *Tx) LockClientPolicies(ctx context.Context, clientID string, now time.Time) ([]policy.Policy, error) {
	if _, err := x.tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('client_policies:' || $1, 0))`, clientID); err != nil {
		return nil, fmt.Errorf("lock client policies: %w", err)
	}
	rows, err := x.tx.Query(ctx, `SELECT `+policyColumns+` FROM client_policies
		WHERE client_id = $1 AND retired_at IS NULL AND valid_until > $2 ORDER BY created_at, policy_id`, clientID, now)
	if err != nil {
		return nil, fmt.Errorf("lock client policies: %w", err)
	}
	return collectPolicies(rows, "lock client policies")
}

// InsertPolicy adds p at version 1, journals added (stream policy, version
// 1) and announces it on PolicyChannel, all in this transaction.
func (x *Tx) InsertPolicy(ctx context.Context, p policy.Policy, added contract.Envelope) error {
	if added.StreamVersion != 1 {
		return ErrStreamVersion
	}
	match, err := json.Marshal(p.Match)
	if err != nil {
		return err
	}
	if _, err := x.tx.Exec(ctx, `INSERT INTO client_policies (policy_id, client_id, kind, mode, bank_middlewares, rails, match,
		on_unavailable, valid_from, valid_until, reason, created_by, created_at, version)
		VALUES ($1, $2, $3, nullif($4, ''), $5, $6, $7, nullif($8, ''), $9, $10, $11, $12, $13, 1)`,
		p.ID, p.ClientID, p.Kind, p.Mode, nonNil(p.BankMiddlewares), nonNil(p.Rails), match, p.OnUnavailable,
		p.ValidFrom, p.ValidUntil, p.Reason, p.CreatedBy, p.CreatedAt); err != nil {
		return fmt.Errorf("insert policy: %w", err)
	}
	return x.announcePolicy(ctx, p.ID, added)
}

// LockPolicy reads a policy FOR UPDATE; ErrPolicyNotFound when there's no
// such policy_id.
func (x *Tx) LockPolicy(ctx context.Context, id string) (policy.Policy, error) {
	p, err := scanPolicy(x.tx.QueryRow(ctx, `SELECT `+policyColumns+` FROM client_policies WHERE policy_id::text = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return policy.Policy{}, ErrPolicyNotFound
	}
	if err != nil {
		return policy.Policy{}, fmt.Errorf("lock policy: %w", err)
	}
	return p, nil
}

// RetirePolicy marks p (read by LockPolicy, not retired) retired by
// p.RetiredBy at p.RetiredAt, journals retired (version 2) and announces
// it, all in this transaction.
func (x *Tx) RetirePolicy(ctx context.Context, p policy.Policy, retired contract.Envelope) error {
	if retired.StreamVersion != p.Version+1 {
		return ErrStreamVersion
	}
	tag, err := x.tx.Exec(ctx, `UPDATE client_policies SET retired_at = $2, retired_by = $3, retire_reason = $4, version = version + 1
		WHERE policy_id::text = $1 AND retired_at IS NULL AND version = $5`, p.ID, p.RetiredAt, p.RetiredBy, p.RetireReason, p.Version)
	if err != nil {
		return fmt.Errorf("retire policy: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrVersionConflict
	}
	return x.announcePolicy(ctx, p.ID, retired)
}

func (x *Tx) announcePolicy(ctx context.Context, id string, change contract.Envelope) error {
	if err := x.Enqueue(ctx, contract.TopicJournal, change); err != nil {
		return err
	}
	if _, err := x.tx.Exec(ctx, `SELECT pg_notify($1, $2)`, PolicyChannel, id); err != nil { // delivered at commit
		return fmt.Errorf("notify policy change: %w", err)
	}
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ListenPolicies holds a connection LISTENing on PolicyChannel.
func (s *Store) ListenPolicies(ctx context.Context) (policy.Listener, error) {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("listen policies: %w", err)
	}
	if _, err := conn.Exec(ctx, `LISTEN `+PolicyChannel); err != nil {
		conn.Release()
		return nil, fmt.Errorf("listen policies: %w", err)
	}
	return &listener{conn: conn}, nil
}
