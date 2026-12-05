// Package repository holds the PostgreSQL data access layer.
package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound   = errors.New("not found")
	ErrEmailTaken = errors.New("email already registered")
)

const pgUniqueViolation = "23505"

type User struct {
	ID           string
	Email        string
	PasswordHash string
	FullName     string
	Bio          string
	Groups       []string // codes of the user's unexpired memberships, sorted; never nil from the database
	Status       string   // active or disabled (migration 008)
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// ProfileUpdate holds optional profile fields; nil leaves a field unchanged.
type ProfileUpdate struct {
	FullName *string
	Bio      *string
}

type UserRepo struct {
	db *pgxpool.Pool
}

func NewUserRepo(db *pgxpool.Pool) *UserRepo { return &UserRepo{db: db} }

// userColumns ends with the user's groups (IAM M2.4: the profile's groups,
// which replaced users.role). An expired membership isn't listed; ARRAY()
// of no rows is '{}', so Groups is empty, not nil.
const userColumns = `id, email, password_hash, full_name, bio, status, created_at, updated_at,
	ARRAY(SELECT g.code FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
	      WHERE ug.user_id = users.id AND (ug.expires_at IS NULL OR ug.expires_at > now()) ORDER BY g.code)`

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.FullName, &u.Bio, &u.Status, &u.CreatedAt, &u.UpdatedAt, &u.Groups)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (r *UserRepo) Create(ctx context.Context, email, passwordHash string) (User, error) {
	return createUser(ctx, r.db, email, passwordHash)
}

// CreateUserTx is Create inside tx (iam/store's registration, which adds
// the membership and the audit row in the same transaction).
func CreateUserTx(ctx context.Context, tx pgx.Tx, email, passwordHash string) (User, error) {
	return createUser(ctx, tx, email, passwordHash)
}

func createUser(ctx context.Context, q dbtx, email, passwordHash string) (User, error) {
	u, err := scanUser(q.QueryRow(ctx,
		`INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING `+userColumns,
		email, passwordHash))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
			return User{}, ErrEmailTaken
		}
		return User{}, fmt.Errorf("insert user: %w", err)
	}
	return u, nil
}

func (r *UserRepo) GetByEmail(ctx context.Context, email string) (User, error) {
	u, err := scanUser(r.db.QueryRow(ctx,
		`SELECT `+userColumns+` FROM users WHERE lower(email) = lower($1)`, email))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return User{}, fmt.Errorf("get user by email: %w", err)
	}
	return u, err
}

func (r *UserRepo) GetByID(ctx context.Context, id string) (User, error) {
	u, err := scanUser(r.db.QueryRow(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = $1`, id))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return User{}, fmt.Errorf("get user by id: %w", err)
	}
	return u, err
}

// SetPasswordHashTx replaces the user's bcrypt hash and stamps
// password_changed_at, inside tx. ErrNotFound if there's no such user.
func SetPasswordHashTx(ctx context.Context, tx pgx.Tx, id, hash string) error {
	tag, err := tx.Exec(ctx,
		`UPDATE users SET password_hash = $2, password_changed_at = now(), updated_at = now() WHERE id = $1`, id, hash)
	if err != nil {
		return fmt.Errorf("update password hash: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *UserRepo) UpdateProfile(ctx context.Context, id string, p ProfileUpdate) (User, error) {
	u, err := scanUser(r.db.QueryRow(ctx,
		`UPDATE users
		    SET full_name  = COALESCE($2, full_name),
		        bio        = COALESCE($3, bio),
		        updated_at = now()
		  WHERE id = $1
		RETURNING `+userColumns,
		id, p.FullName, p.Bio))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return User{}, fmt.Errorf("update profile: %w", err)
	}
	return u, err
}
