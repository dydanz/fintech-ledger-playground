package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/repository"
)

// The AuthN writes (TRD §5.3). Each runs in one transaction with its audit
// row, so the change and its record commit or roll back together. They
// implement service.Recorder.

// selfRegistration is user_groups.granted_by (and reason) for the customers
// membership every registration gets (TRD Q8).
const (
	selfRegistration       = "self-registration"
	selfRegistrationReason = "joined customers on registration"
	customersGroup         = "customers"
)

// Register creates the user, adds them to customers and appends e. The new
// user is e's actor and target: Register sets ActorKind, ActorUserID and
// TargetID. repository.ErrEmailTaken if the email is in use.
func (s *Store) Register(ctx context.Context, email, passwordHash string, e audit.Event) (repository.User, error) {
	var u repository.User
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		if u, err = createCustomer(ctx, tx, email, passwordHash); err != nil {
			return err
		}
		e.ActorKind, e.ActorUserID, e.TargetID = audit.ActorUser, &u.ID, u.ID
		return s.append(ctx, tx, e)
	})
	if err != nil {
		return repository.User{}, err
	}
	return u, nil
}

// createCustomer creates the user in tx and adds them to customers, as
// every registration does (TRD Q8).
func createCustomer(ctx context.Context, tx pgx.Tx, email, passwordHash string) (repository.User, error) {
	u, err := repository.CreateUserTx(ctx, tx, email, passwordHash)
	if err != nil {
		return repository.User{}, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason)
		SELECT $1, id, $2, $3 FROM iam.groups WHERE code = $4`, u.ID, selfRegistration, selfRegistrationReason, customersGroup)
	if err != nil {
		return repository.User{}, fmt.Errorf("register: join %s: %w", customersGroup, err)
	}
	if tag.RowsAffected() != 1 {
		return repository.User{}, fmt.Errorf("register: no group %q", customersGroup)
	}
	u.Groups = []string{customersGroup}
	return u, nil
}

// Login inserts the auth_token_history row and appends e.
func (s *Store) Login(ctx context.Context, rec repository.TokenRecord, e audit.Event) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := repository.InsertTx(ctx, tx, rec); err != nil {
			return err
		}
		return s.append(ctx, tx, e)
	})
}

// Logout stamps revoked_at on the token's history row and appends e. It
// reports whether an open row was found; e is appended either way.
func (s *Store) Logout(ctx context.Context, tokenHash string, e audit.Event) (bool, error) {
	var revoked bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		if revoked, err = repository.RevokeTx(ctx, tx, tokenHash); err != nil {
			return err
		}
		return s.append(ctx, tx, e)
	})
	return revoked, err
}

// SetPassword replaces the user's hash, stamps password_changed_at and
// appends e. repository.ErrNotFound if there's no such user.
func (s *Store) SetPassword(ctx context.Context, userID, passwordHash string, e audit.Event) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := repository.SetPasswordHashTx(ctx, tx, userID, passwordHash); err != nil {
			return err
		}
		return s.append(ctx, tx, e)
	})
}

// Append appends e on its own: a failed login or a lockout.
func (s *Store) Append(ctx context.Context, e audit.Event) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return s.append(ctx, tx, e) })
}

func (s *Store) append(ctx context.Context, tx pgx.Tx, e audit.Event) error {
	if _, err := s.audit.Append(ctx, tx, e); err != nil {
		return fmt.Errorf("audit %s: %w", e.Action, err)
	}
	return nil
}
