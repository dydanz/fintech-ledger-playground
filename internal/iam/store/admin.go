package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/repository"
)

// The statements of the admin service (internal/iam/admin, TRD §7.2), each
// inside one AdminTx. The service decides the rules and the order; these
// only read and write.

var (
	// ErrNotFound: no such group, role, entry, user or link.
	ErrNotFound = repository.ErrNotFound
	// ErrConflict: a group or role with that code exists.
	ErrConflict = errors.New("already exists")
)

// adminLockKey serialises the changes that could leave iam-admins or
// super-admins without an active member; structureLockKey orders removals
// that reach users through a group or role against every other change
// (other keys: syncLockKey, bootstrapLockKey, audit's lockKey).
const (
	adminLockKey     = 0x1A4D0004
	structureLockKey = 0x1A4D0005
)

type Group struct {
	ID, Code, Name, Description string
}

type Role struct {
	ID, Code, Name, Description string
	Privileged                  bool
}

type Access struct {
	ID, Code string
	Retired  bool
}

type UserState struct {
	ID, Status string
}

type Membership struct {
	ExpiresAt *time.Time // nil: permanent
}

// AdminTx is one admin change's transaction.
type AdminTx struct {
	tx pgx.Tx
	s  *Store
}

// BeginAdmin opens an admin transaction.
func (s *Store) BeginAdmin(ctx context.Context) (*AdminTx, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("admin: begin: %w", err)
	}
	return &AdminTx{tx: tx, s: s}, nil
}

func (t *AdminTx) Raw() pgx.Tx                        { return t.tx }
func (t *AdminTx) Commit(ctx context.Context) error   { return t.tx.Commit(ctx) }
func (t *AdminTx) Rollback(ctx context.Context) error { return t.tx.Rollback(ctx) }

func (t *AdminTx) LockAdmins(ctx context.Context) error {
	if _, err := t.tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(adminLockKey)); err != nil {
		return fmt.Errorf("admin: lock: %w", err)
	}
	return nil
}

// LockStructure takes the structure lock, shared or exclusive. A removal of
// a role from a group, or of an entry from a role, takes it exclusively:
// it works out the affected users before it changes anything, so no
// membership or grant may commit meanwhile, or that user's set could keep
// what was removed. Every other change takes it shared.
func (t *AdminTx) LockStructure(ctx context.Context, exclusive bool) error {
	q := `SELECT pg_advisory_xact_lock_shared($1)`
	if exclusive {
		q = `SELECT pg_advisory_xact_lock($1)`
	}
	if _, err := t.tx.Exec(ctx, q, int64(structureLockKey)); err != nil {
		return fmt.Errorf("admin: structure lock: %w", err)
	}
	return nil
}

// GroupPrivileged: the group has a privileged role.
func (t *AdminTx) GroupPrivileged(ctx context.Context, groupID string) (bool, error) {
	var ok bool
	err := t.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM iam.group_roles gr JOIN iam.roles r ON r.id = gr.role_id
		WHERE gr.group_id = $1 AND r.privileged)`, groupID).Scan(&ok)
	return ok, one(err, "group privileged")
}

// one scans a single row, mapping no row (or a malformed uuid) to
// ErrNotFound.
func one(err error, what string) error {
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case errors.As(err, &pgErr) && pgErr.Code == "22P02": // invalid_text_representation: not a uuid
		return ErrNotFound
	case err != nil:
		return fmt.Errorf("admin: %s: %w", what, err)
	}
	return nil
}

func (t *AdminTx) Group(ctx context.Context, id string) (Group, error) {
	var g Group
	err := t.tx.QueryRow(ctx, `SELECT id, code, name, description FROM iam.groups WHERE id = $1`, id).Scan(&g.ID, &g.Code, &g.Name, &g.Description)
	return g, one(err, "group")
}

func (t *AdminTx) GroupByCode(ctx context.Context, code string) (Group, error) {
	var g Group
	err := t.tx.QueryRow(ctx, `SELECT id, code, name, description FROM iam.groups WHERE code = $1`, code).Scan(&g.ID, &g.Code, &g.Name, &g.Description)
	return g, one(err, "group by code")
}

func (t *AdminTx) Role(ctx context.Context, id string) (Role, error) {
	var r Role
	err := t.tx.QueryRow(ctx, `SELECT id, code, name, description, privileged FROM iam.roles WHERE id = $1`, id).
		Scan(&r.ID, &r.Code, &r.Name, &r.Description, &r.Privileged)
	return r, one(err, "role")
}

func (t *AdminTx) Access(ctx context.Context, id string) (Access, error) {
	var a Access
	err := t.tx.QueryRow(ctx, `SELECT id, code, retired_at IS NOT NULL FROM iam.access WHERE id = $1`, id).Scan(&a.ID, &a.Code, &a.Retired)
	return a, one(err, "access")
}

func (t *AdminTx) User(ctx context.Context, id string) (UserState, error) {
	var u UserState
	err := t.tx.QueryRow(ctx, `SELECT id, status FROM users WHERE id = $1`, id).Scan(&u.ID, &u.Status)
	return u, one(err, "user")
}

// Membership returns the user's membership of the group, expired or not;
// nil if there's none.
func (t *AdminTx) Membership(ctx context.Context, groupID, userID string) (*Membership, error) {
	var m Membership
	err := t.tx.QueryRow(ctx, `SELECT expires_at FROM iam.user_groups WHERE group_id = $1 AND user_id = $2`, groupID, userID).Scan(&m.ExpiresAt)
	if err := one(err, "membership"); errors.Is(err, ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return &m, nil
}

// ActiveMembers: active users with an unexpired membership of the group.
func (t *AdminTx) ActiveMembers(ctx context.Context, groupID string) ([]string, error) {
	return strings(ctx, t.tx, "active members", `SELECT ug.user_id::text FROM iam.user_groups ug JOIN users u ON u.id = ug.user_id
		WHERE ug.group_id = $1 AND u.status = 'active' AND (ug.expires_at IS NULL OR ug.expires_at > now()) ORDER BY 1`, groupID)
}

func (t *AdminTx) MembersOf(ctx context.Context, groupIDs []string) ([]string, error) {
	return MembersOfGroups(ctx, t.tx, groupIDs)
}

func (t *AdminTx) GroupsWithRole(ctx context.Context, roleID string) ([]string, error) {
	return GroupsWithRole(ctx, t.tx, roleID)
}

// HoldsRole: the user has an unexpired membership of a group with the role.
func (t *AdminTx) HoldsRole(ctx context.Context, userID, roleID string) (bool, error) {
	var ok bool
	err := t.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM iam.user_groups ug JOIN iam.group_roles gr ON gr.group_id = ug.group_id
		WHERE ug.user_id = $1 AND gr.role_id = $2 AND (ug.expires_at IS NULL OR ug.expires_at > now()))`, userID, roleID).Scan(&ok)
	return ok, one(err, "holds role")
}

func (t *AdminTx) HasGroupRole(ctx context.Context, groupID, roleID string) (bool, error) {
	var ok bool
	err := t.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM iam.group_roles WHERE group_id = $1 AND role_id = $2)`, groupID, roleID).Scan(&ok)
	return ok, one(err, "group role")
}

func (t *AdminTx) HasRoleAccess(ctx context.Context, roleID, accessID string) (bool, error) {
	var ok bool
	err := t.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM iam.role_access WHERE role_id = $1 AND access_id = $2)`, roleID, accessID).Scan(&ok)
	return ok, one(err, "role access")
}

func conflict(err error, what string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrConflict
	}
	return fmt.Errorf("admin: %s: %w", what, err)
}

func (t *AdminTx) CreateGroup(ctx context.Context, g Group, by string) (Group, error) {
	err := t.tx.QueryRow(ctx, `INSERT INTO iam.groups (code, name, description, created_by) VALUES ($1, $2, $3, $4) RETURNING id`,
		g.Code, g.Name, g.Description, by).Scan(&g.ID)
	if err != nil {
		return Group{}, conflict(err, "create group")
	}
	return g, nil
}

func (t *AdminTx) UpdateGroup(ctx context.Context, g Group) error {
	_, err := t.tx.Exec(ctx, `UPDATE iam.groups SET name = $2, description = $3, updated_at = now() WHERE id = $1`, g.ID, g.Name, g.Description)
	return wrap(err, "update group")
}

func (t *AdminTx) CreateRole(ctx context.Context, r Role, by string) (Role, error) {
	err := t.tx.QueryRow(ctx, `INSERT INTO iam.roles (code, name, description, privileged, created_by) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		r.Code, r.Name, r.Description, r.Privileged, by).Scan(&r.ID)
	if err != nil {
		return Role{}, conflict(err, "create role")
	}
	return r, nil
}

func (t *AdminTx) UpdateRole(ctx context.Context, r Role) error {
	_, err := t.tx.Exec(ctx, `UPDATE iam.roles SET name = $2, description = $3, updated_at = now() WHERE id = $1`, r.ID, r.Name, r.Description)
	return wrap(err, "update role")
}

// PutMember adds the membership, or replaces an existing one's expiry,
// grantor and reason.
func (t *AdminTx) PutMember(ctx context.Context, groupID, userID, by, reason string, expiresAt *time.Time) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason, expires_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (user_id, group_id) DO UPDATE
		SET granted_by = EXCLUDED.granted_by, reason = EXCLUDED.reason, expires_at = EXCLUDED.expires_at, granted_at = now()`,
		userID, groupID, by, reason, expiresAt)
	return wrap(err, "put member")
}

func (t *AdminTx) DeleteMember(ctx context.Context, groupID, userID string) error {
	return deleted(t.tx.Exec(ctx, `DELETE FROM iam.user_groups WHERE group_id = $1 AND user_id = $2`, groupID, userID))
}

func (t *AdminTx) AddGroupRole(ctx context.Context, groupID, roleID, by string) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO iam.group_roles (group_id, role_id, granted_by) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, groupID, roleID, by)
	return wrap(err, "add group role")
}

func (t *AdminTx) DeleteGroupRole(ctx context.Context, groupID, roleID string) error {
	return deleted(t.tx.Exec(ctx, `DELETE FROM iam.group_roles WHERE group_id = $1 AND role_id = $2`, groupID, roleID))
}

func (t *AdminTx) AddRoleAccess(ctx context.Context, roleID, accessID, by string) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO iam.role_access (role_id, access_id, granted_by) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, roleID, accessID, by)
	return wrap(err, "add role access")
}

func (t *AdminTx) DeleteRoleAccess(ctx context.Context, roleID, accessID string) error {
	return deleted(t.tx.Exec(ctx, `DELETE FROM iam.role_access WHERE role_id = $1 AND access_id = $2`, roleID, accessID))
}

// SetUserStatus sets active or disabled, with disabled_at to match.
func (t *AdminTx) SetUserStatus(ctx context.Context, userID, status string) error {
	return deleted(t.tx.Exec(ctx, `UPDATE users SET status = $2,
		disabled_at = CASE WHEN $2 = 'disabled' THEN now() END, updated_at = now() WHERE id = $1`, userID, status))
}

// RevokeTokenHistory stamps the user's open, unexpired history rows.
func (t *AdminTx) RevokeTokenHistory(ctx context.Context, userID string) (int64, error) {
	tag, err := t.tx.Exec(ctx, `UPDATE auth_token_history SET revoked_at = now()
		WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()`, userID)
	if err != nil {
		return 0, fmt.Errorf("admin: revoke token history: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (t *AdminTx) Append(ctx context.Context, e audit.Event) error { return t.s.append(ctx, t.tx, e) }

func wrap(err error, what string) error {
	if err != nil {
		return fmt.Errorf("admin: %s: %w", what, err)
	}
	return nil
}

func deleted(tag pgconn.CommandTag, err error) error {
	if err != nil {
		return fmt.Errorf("admin: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ExpiredMembership is a membership past its expires_at, still in the table.
type ExpiredMembership struct {
	GroupID, UserID string
	ExpiresAt       time.Time
}

// ExpiredMemberships lists up to limit memberships whose expiry has passed,
// oldest first (the expiry job, TRD §6.4).
func (t *AdminTx) ExpiredMemberships(ctx context.Context, limit int) ([]ExpiredMembership, error) {
	rows, err := t.tx.Query(ctx, `SELECT group_id::text, user_id::text, expires_at FROM iam.user_groups
		WHERE expires_at IS NOT NULL AND expires_at <= now() ORDER BY expires_at, group_id, user_id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("admin: expired memberships: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ExpiredMembership, error) {
		var m ExpiredMembership
		err := r.Scan(&m.GroupID, &m.UserID, &m.ExpiresAt)
		return m, err
	})
	if err != nil {
		return nil, fmt.Errorf("admin: expired memberships: %w", err)
	}
	return out, nil
}
