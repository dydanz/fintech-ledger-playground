package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/repository"
)

// The first super admin (TRD §4.4): `iam-api bootstrap-superadmin`, for
// testing by hand and break-glass. Further super admins come from the admin
// API (M3), under the §7.2 rules.

const (
	superAdminsGroup = "super-admins"
	// bootstrapLockKey serialises two bootstraps, so only one can find
	// super-admins empty (pg_advisory_xact_lock; other keys: syncLockKey,
	// audit's lockKey).
	bootstrapLockKey = 0x1A4D0003
)

// ErrSuperAdminExists: super-admins already has an active member, so
// bootstrapping is refused.
var ErrSuperAdminExists = errors.New("super-admins already has an active member")

// Bootstrap is one run of bootstrap-superadmin. PasswordHash is the new
// user's bcrypt hash, or "" when the email belongs to an existing user,
// whose password is left alone.
type Bootstrap struct {
	Email, PasswordHash string
	By                  string // the operator: user_groups.granted_by
	Reason              string // 10-500 characters (TRD §7.2)
}

type BootstrapResult struct {
	UserID  string
	Created bool // the user was registered by this run
}

// activeSuperAdmin: an unexpired membership of an active user.
const activeSuperAdmin = `SELECT EXISTS (SELECT 1 FROM iam.user_groups ug
	JOIN iam.groups g ON g.id = ug.group_id
	JOIN users u      ON u.id = ug.user_id
	WHERE g.code = '` + superAdminsGroup + `' AND u.status = 'active'
	  AND (ug.expires_at IS NULL OR ug.expires_at > now()))`

// SuperAdminExists reports whether super-admins has an active member.
func (s *Store) SuperAdminExists(ctx context.Context) (bool, error) {
	var ok bool
	if err := s.db.QueryRow(ctx, activeSuperAdmin).Scan(&ok); err != nil {
		return false, fmt.Errorf("super admin exists: %w", err)
	}
	return ok, nil
}

// UserExists reports whether a user has this email (any case).
func (s *Store) UserExists(ctx context.Context, email string) (bool, error) {
	var ok bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE lower(email) = lower($1))`, email).Scan(&ok); err != nil {
		return false, fmt.Errorf("user exists: %w", err)
	}
	return ok, nil
}

// BootstrapSuperAdmin adds the user with b.Email to super-admins, first
// registering them (in customers, audited user.registered) when
// b.PasswordHash is set. The membership is audited group.member_added; both
// rows have actor cli and neither holds the email. One transaction.
//
// ErrSuperAdminExists if super-admins has an active member;
// repository.ErrEmailTaken if b.PasswordHash is set but the email is taken
// (registered since the caller looked: it must not become a super admin
// with a password nobody here chose); repository.ErrNotFound if it isn't
// set and there's no such user.
//
// With a Refresher, a logged-in user's access set is rebuilt once the
// change commits (the database first, TRD §6.4); if that fails, the
// bootstrap stands and the error wraps ErrCacheStale.
func (s *Store) BootstrapSuperAdmin(ctx context.Context, b Bootstrap) (BootstrapResult, error) {
	var res BootstrapResult
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, bootstrapLockKey); err != nil {
			return fmt.Errorf("bootstrap: lock: %w", err)
		}
		var exists bool
		if err := tx.QueryRow(ctx, activeSuperAdmin).Scan(&exists); err != nil {
			return fmt.Errorf("bootstrap: check super-admins: %w", err)
		}
		if exists {
			return ErrSuperAdminExists
		}
		err := tx.QueryRow(ctx, `SELECT id FROM users WHERE lower(email) = lower($1)`, b.Email).Scan(&res.UserID)
		switch {
		case errors.Is(err, pgx.ErrNoRows) && b.PasswordHash == "":
			return repository.ErrNotFound
		case errors.Is(err, pgx.ErrNoRows):
			u, err := createCustomer(ctx, tx, b.Email, b.PasswordHash)
			if err != nil {
				return err
			}
			res.UserID, res.Created = u.ID, true
			if err := s.append(ctx, tx, audit.Event{ActorKind: audit.ActorCLI, Action: "user.registered",
				TargetType: "user", TargetID: u.ID}); err != nil {
				return err
			}
		case err != nil:
			return fmt.Errorf("bootstrap: find user: %w", err)
		case b.PasswordHash != "":
			return repository.ErrEmailTaken
		}
		// An expired membership is renewed rather than duplicated.
		tag, err := tx.Exec(ctx, `INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason)
			SELECT $1, id, $2, $3 FROM iam.groups WHERE code = $4
			ON CONFLICT (user_id, group_id) DO UPDATE
			SET granted_by = EXCLUDED.granted_by, reason = EXCLUDED.reason, granted_at = now(), expires_at = NULL`,
			res.UserID, b.By, b.Reason, superAdminsGroup)
		if err != nil {
			return fmt.Errorf("bootstrap: join %s: %w", superAdminsGroup, err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("bootstrap: no group %q", superAdminsGroup)
		}
		return s.append(ctx, tx, audit.Event{ActorKind: audit.ActorCLI, Action: "group.member_added",
			TargetType: "user", TargetID: res.UserID, After: map[string]any{"group": superAdminsGroup}, Reason: b.Reason})
	})
	if err != nil {
		return BootstrapResult{}, err
	}
	if s.refresh != nil {
		if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			return s.refresh.Refresh(ctx, tx, []string{res.UserID})
		}); err != nil {
			return res, fmt.Errorf("%w: %v", ErrCacheStale, err)
		}
	}
	return res, nil
}
