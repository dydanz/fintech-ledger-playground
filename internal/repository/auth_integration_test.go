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

// GetByID and UpdateProfile return the codes of the user's unexpired
// memberships, sorted: the profile's groups (IAM M2.4, replacing
// users.role). user_role_changes stays, frozen and append-only.
func TestUserGroups(t *testing.T) {
	pool := pgtest.New(t)
	ctx := context.Background()
	users := repository.NewUserRepo(pool)
	u, err := users.Create(ctx, "groups@example.com", "h")
	if err != nil {
		t.Fatal(err)
	}
	got, err := users.GetByID(ctx, u.ID)
	if err != nil || got.Groups == nil || len(got.Groups) != 0 {
		t.Fatalf("groups of a user without memberships = %#v, %v; want an empty list", got.Groups, err)
	}
	join := func(group, expires string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason, expires_at)
			SELECT $1, id, 'test', 'membership for the test', `+expires+` FROM iam.groups WHERE code = $2`, u.ID, group); err != nil {
			t.Fatal(err)
		}
	}
	join("operations", "NULL")
	join("customers", "now() + interval '1 day'")
	join("auditors", "now() - interval '1 second'")
	if got, err := users.GetByID(ctx, u.ID); err != nil || strings.Join(got.Groups, ",") != "customers,operations" {
		t.Fatalf("GetByID groups = %v, %v; want customers,operations (sorted, the expired one left out)", got.Groups, err)
	}
	name := "G"
	if got, err := users.UpdateProfile(ctx, u.ID, repository.ProfileUpdate{FullName: &name}); err != nil || strings.Join(got.Groups, ",") != "customers,operations" {
		t.Fatalf("UpdateProfile groups = %v, %v", got.Groups, err)
	}
	// A row as grant-role wrote them, so the row triggers have one to guard.
	if _, err := pool.Exec(ctx, `INSERT INTO user_role_changes (user_id, role, previous_role, changed_by) VALUES ($1, 'ops', 'user', 'x')`, u.ID); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`UPDATE user_role_changes SET changed_by = 'mallory'`, `DELETE FROM user_role_changes`, `TRUNCATE user_role_changes`} {
		if _, err := pool.Exec(ctx, stmt); err == nil {
			t.Fatalf("%s: allowed on the append-only role history", stmt)
		}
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
