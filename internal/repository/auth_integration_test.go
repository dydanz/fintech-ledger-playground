//go:build integration

package repository_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/testutil/pgtest"
)

func TestSetPasswordHashTx(t *testing.T) {
	pool := pgtest.New(t)
	ctx := context.Background()
	users := repository.NewUserRepo(pool)
	u, err := users.Create(ctx, "hash@example.com", "old-hash")
	if err != nil {
		t.Fatal(err)
	}
	set := func(id, hash string) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return repository.SetPasswordHashTx(ctx, tx, id, hash) })
	}
	if err := set(u.ID, "new-hash"); err != nil {
		t.Fatal(err)
	}
	got, err := users.GetByID(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PasswordHash != "new-hash" || !got.UpdatedAt.After(u.UpdatedAt) || got.Status != "active" {
		t.Fatalf("hash = %q, status %q, updated_at %v (was %v)", got.PasswordHash, got.Status, got.UpdatedAt, u.UpdatedAt)
	}
	var stamped bool
	if err := pool.QueryRow(ctx, `SELECT password_changed_at = updated_at FROM users WHERE id = $1`, u.ID).Scan(&stamped); err != nil || !stamped {
		t.Fatalf("password_changed_at not stamped: %v %v", stamped, err)
	}
	if err := set("00000000-0000-0000-0000-000000000000", "x"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown user: %v, want ErrNotFound", err)
	}
}

// A new user is a plain user; SetRole changes the role by email (any case)
// and returns the previous one. The database refuses any other role.
func TestUserRole(t *testing.T) {
	pool := pgtest.New(t)
	ctx := context.Background()
	users := repository.NewUserRepo(pool)
	u, err := users.Create(ctx, "Role@Example.com", "h")
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != "user" {
		t.Fatalf("new user role = %q, want user", u.Role)
	}
	prev, got, err := users.SetRole(ctx, "role@example.com", "ops", "alice-admin")
	if err != nil || prev != "user" || got.Role != "ops" || got.ID != u.ID || !got.UpdatedAt.After(u.UpdatedAt) {
		t.Fatalf("SetRole = %q %+v %v", prev, got, err)
	}
	if again, err := users.GetByID(ctx, u.ID); err != nil || again.Role != "ops" {
		t.Fatalf("GetByID after SetRole = %+v %v", again, err)
	}
	if _, _, err := users.SetRole(ctx, "nobody@example.com", "ops", "alice-admin"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown email: %v, want ErrNotFound", err)
	}
	// Every change is recorded in the same statement, append-only: who ran
	// it, the role before and after.
	if _, _, err := users.SetRole(ctx, "role@example.com", "user", "bob-admin"); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `SELECT role, previous_role, changed_by FROM user_role_changes WHERE user_id = $1 ORDER BY id`, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	var history []string
	for rows.Next() {
		var role, prev, by string
		if err := rows.Scan(&role, &prev, &by); err != nil {
			t.Fatal(err)
		}
		history = append(history, prev+"->"+role+" by "+by)
	}
	if strings.Join(history, ", ") != "user->ops by alice-admin, ops->user by bob-admin" {
		t.Fatalf("role history = %v", history)
	}
	for _, stmt := range []string{`UPDATE user_role_changes SET changed_by = 'mallory'`, `DELETE FROM user_role_changes`, `TRUNCATE user_role_changes`} {
		if _, err := pool.Exec(ctx, stmt); err == nil {
			t.Fatalf("%s: allowed on the append-only role history", stmt)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET role = 'admin' WHERE id = $1`, u.ID); err == nil {
		t.Fatal("the database accepted role 'admin'")
	}
}

// RevokeAllForUser stamps every open, unexpired row of one user, once, and
// leaves expired rows and other users' rows alone. The append-only trigger
// allows exactly this update.
func TestRevokeAllForUser(t *testing.T) {
	pool := pgtest.New(t)
	ctx := context.Background()
	users := repository.NewUserRepo(pool)
	history := repository.NewTokenHistoryRepo(pool)
	a, _ := users.Create(ctx, "a@example.com", "h")
	b, _ := users.Create(ctx, "b@example.com", "h")

	ip := netip.MustParseAddr("127.0.0.1")
	// token_hash must be a SHA-256 hex digest (auth_token_history_hash_format).
	hashOf := func(label string) string { sum := sha256.Sum256([]byte(label)); return hex.EncodeToString(sum[:]) }
	label := map[string]string{}
	insert := func(user, name string, expires time.Time) {
		t.Helper()
		label[hashOf(name)] = name
		if err := history.Insert(ctx, repository.TokenRecord{UserID: user, TokenHash: hashOf(name), LoginIP: ip, UserAgent: "t", ExpiresAt: expires}); err != nil {
			t.Fatal(err)
		}
	}
	hour := time.Now().Add(time.Hour)
	insert(a.ID, "a1", hour)
	insert(a.ID, "a2", hour)
	insert(a.ID, "a-expired", time.Now().Add(-time.Minute))
	insert(b.ID, "b1", hour)
	if _, err := history.Revoke(ctx, hashOf("a2")); err != nil { // already revoked by a logout
		t.Fatal(err)
	}

	n, err := history.RevokeAllForUser(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("RevokeAllForUser stamped %d rows, want 1 (a1)", n)
	}
	open := map[string]bool{}
	rows, err := pool.Query(ctx, `SELECT token_hash FROM auth_token_history WHERE revoked_at IS NULL`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var h string
		_ = rows.Scan(&h)
		open[label[h]] = true
	}
	if len(open) != 2 || !open["a-expired"] || !open["b1"] {
		t.Fatalf("open rows after RevokeAllForUser = %v, want a-expired and b1", open)
	}
	if n, err := history.RevokeAllForUser(ctx, a.ID); err != nil || n != 0 {
		t.Fatalf("second RevokeAllForUser = %d, %v, want 0", n, err)
	}
}
