package repository

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TokenRecord is one row of the append-only auth_token_history audit trail.
type TokenRecord struct {
	UserID    string
	TokenHash string
	LoginIP   netip.Addr // zero value is stored as NULL
	UserAgent string
	ExpiresAt time.Time
}

type TokenHistoryRepo struct {
	db *pgxpool.Pool
}

func NewTokenHistoryRepo(db *pgxpool.Pool) *TokenHistoryRepo { return &TokenHistoryRepo{db: db} }

func (r *TokenHistoryRepo) Insert(ctx context.Context, rec TokenRecord) error {
	return insertToken(ctx, r.db, rec)
}

// InsertTx is Insert inside tx (iam/store's login, with its audit row).
func InsertTx(ctx context.Context, tx pgx.Tx, rec TokenRecord) error {
	return insertToken(ctx, tx, rec)
}

func insertToken(ctx context.Context, q dbtx, rec TokenRecord) error {
	var ip any
	if rec.LoginIP.IsValid() {
		ip = rec.LoginIP
	}
	_, err := q.Exec(ctx,
		`INSERT INTO auth_token_history (user_id, token_hash, login_ip, user_agent, expires_at)
		 VALUES ($1, $2, $3, $4, $5)`,
		rec.UserID, rec.TokenHash, ip, rec.UserAgent, rec.ExpiresAt)
	if err != nil {
		return fmt.Errorf("insert token history: %w", err)
	}
	return nil
}

// RevokeAllForUser stamps revoked_at on every open record of userID that
// hasn't expired yet (expired tokens keep revoked_at NULL, see README). It
// returns how many records it stamped.
func (r *TokenHistoryRepo) RevokeAllForUser(ctx context.Context, userID string) (int64, error) {
	tag, err := r.db.Exec(ctx,
		`UPDATE auth_token_history SET revoked_at = now()
		  WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()`, userID)
	if err != nil {
		return 0, fmt.Errorf("revoke all token history: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Revoke stamps revoked_at on the record for tokenHash. It reports whether
// a not-yet-revoked record was found.
func (r *TokenHistoryRepo) Revoke(ctx context.Context, tokenHash string) (bool, error) {
	return revokeToken(ctx, r.db, tokenHash)
}

// RevokeTx is Revoke inside tx (iam/store's logout, with its audit row).
func RevokeTx(ctx context.Context, tx pgx.Tx, tokenHash string) (bool, error) {
	return revokeToken(ctx, tx, tokenHash)
}

func revokeToken(ctx context.Context, q dbtx, tokenHash string) (bool, error) {
	tag, err := q.Exec(ctx,
		`UPDATE auth_token_history SET revoked_at = now()
		  WHERE token_hash = $1 AND revoked_at IS NULL`, tokenHash)
	if err != nil {
		return false, fmt.Errorf("revoke token history: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
