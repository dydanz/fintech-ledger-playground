//go:build integration

package store_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/service"
	"fintech-ledger-playground/internal/session"
)

// M1.5: each AuthN write and its audit row commit together (TRD §5.3, §8).

func meta() audit.Event {
	return audit.Event{ActorIP: "203.0.113.7", UserAgent: "store-test/1.0", RequestID: "req-1", TargetType: "user"}
}

func (e *env) auditRows(action string) int {
	return e.count(`SELECT count(*) FROM iam.audit_log WHERE action = $1`, action)
}

func (e *env) verify() {
	e.t.Helper()
	if _, err := audit.Verify(e.ctx, e.pool, 0); err != nil {
		e.t.Fatalf("audit chain: %v", err)
	}
}

func (e *env) register(email string) repository.User {
	e.t.Helper()
	m := meta()
	m.Action = "user.registered"
	u, err := e.s.Register(e.ctx, email, "hash", m)
	if err != nil {
		e.t.Fatalf("register: %v", err)
	}
	return u
}

func TestRegisterJoinsCustomers(t *testing.T) {
	e := newEnv(t)
	u := e.register("New.User@example.com")
	if u.Status != "active" || u.Email != "New.User@example.com" {
		t.Fatalf("user = %+v", u)
	}
	if n := e.count(`SELECT count(*) FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
		WHERE ug.user_id = $1 AND g.code = 'customers' AND ug.granted_by = 'self-registration'`, u.ID); n != 1 {
		t.Fatalf("customers memberships = %d, want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE action = 'user.registered' AND actor_kind = 'user'
		AND actor_user_id = $1 AND target_type = 'user' AND target_id = $1::text AND actor_ip = '203.0.113.7'
		AND user_agent = 'store-test/1.0' AND request_id = 'req-1'`, u.ID); n != 1 {
		t.Fatalf("user.registered rows for the user = %d, want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE coalesce(after::text, '') ILIKE '%example.com%'
		OR coalesce(before::text, '') ILIKE '%example.com%'`); n != 0 {
		t.Fatal("the email is in the audit log")
	}
	e.verify()
}

func TestRegisterDuplicateLeavesNoTrace(t *testing.T) {
	e := newEnv(t)
	e.register("dup@example.com")
	m := meta()
	m.Action = "user.registered"
	if _, err := e.s.Register(e.ctx, "DUP@example.com", "hash", m); !errors.Is(err, repository.ErrEmailTaken) {
		t.Fatalf("duplicate: %v, want ErrEmailTaken", err)
	}
	if n := e.auditRows("user.registered"); n != 1 {
		t.Fatalf("user.registered rows = %d, want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM iam.user_groups`); n != 1 {
		t.Fatalf("memberships = %d, want 1", n)
	}
}

func userEvent(u repository.User, action string) audit.Event {
	m := meta()
	m.Action, m.ActorKind, m.ActorUserID, m.TargetID = action, audit.ActorUser, &u.ID, u.ID
	return m
}

func TestLoginHistoryAndAuditCommitTogether(t *testing.T) {
	e := newEnv(t)
	u := e.register("login@example.com")
	rec := repository.TokenRecord{UserID: u.ID, TokenHash: strings.Repeat("a", 64), LoginIP: netip.MustParseAddr("203.0.113.7"),
		UserAgent: "store-test/1.0", ExpiresAt: time.Now().Add(6 * time.Hour)}
	if err := e.s.Login(e.ctx, rec, userEvent(u, "auth.login")); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM auth_token_history WHERE user_id = $1`, u.ID); n != 1 {
		t.Fatalf("history rows = %d", n)
	}
	if n := e.auditRows("auth.login"); n != 1 {
		t.Fatalf("auth.login rows = %d", n)
	}

	// An audit row that can't be written takes the history row with it.
	bad := userEvent(u, "auth.login")
	bad.After = map[string]any{"token": "x"}
	rec.TokenHash = strings.Repeat("b", 64)
	if err := e.s.Login(e.ctx, rec, bad); err == nil {
		t.Fatal("login with an invalid audit event succeeded")
	}
	if n := e.count(`SELECT count(*) FROM auth_token_history WHERE user_id = $1`, u.ID); n != 1 {
		t.Fatalf("history rows after the failed audit = %d, want 1", n)
	}
	e.verify()
}

func TestLogoutRevokesAndAudits(t *testing.T) {
	e := newEnv(t)
	u := e.register("logout@example.com")
	hash := strings.Repeat("c", 64)
	if err := e.s.Login(e.ctx, repository.TokenRecord{UserID: u.ID, TokenHash: hash, ExpiresAt: time.Now().Add(time.Hour)},
		userEvent(u, "auth.login")); err != nil {
		t.Fatal(err)
	}
	ok, err := e.s.Logout(e.ctx, hash, userEvent(u, "auth.logout"))
	if err != nil || !ok {
		t.Fatalf("logout = %v %v", ok, err)
	}
	if n := e.count(`SELECT count(*) FROM auth_token_history WHERE token_hash = $1 AND revoked_at IS NOT NULL`, hash); n != 1 {
		t.Fatal("history row not revoked")
	}
	// A second logout of the same token finds no open row, and is still audited.
	if ok, err := e.s.Logout(e.ctx, hash, userEvent(u, "auth.logout")); err != nil || ok {
		t.Fatalf("second logout = %v %v", ok, err)
	}
	if n := e.auditRows("auth.logout"); n != 2 {
		t.Fatalf("auth.logout rows = %d, want 2", n)
	}
	e.verify()
}

func TestSetPasswordStampsAndAudits(t *testing.T) {
	e := newEnv(t)
	u := e.register("pw@example.com")
	if err := e.s.SetPassword(e.ctx, u.ID, "new-hash", userEvent(u, "user.password_changed")); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM users WHERE id = $1 AND password_hash = 'new-hash'
		AND password_changed_at IS NOT NULL AND updated_at = password_changed_at`, u.ID); n != 1 {
		t.Fatal("hash or password_changed_at not set")
	}
	if n := e.auditRows("user.password_changed"); n != 1 {
		t.Fatalf("user.password_changed rows = %d", n)
	}
	ghost := repository.User{ID: "00000000-0000-4000-8000-000000000000"}
	if err := e.s.SetPassword(e.ctx, ghost.ID, "x", userEvent(u, "user.password_changed")); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown user: %v, want ErrNotFound", err)
	}
	if n := e.auditRows("user.password_changed"); n != 1 {
		t.Fatalf("user.password_changed rows after the unknown user = %d, want 1", n)
	}
	e.verify()
}

type downSessions struct{ service.SessionStore }

func (downSessions) Create(context.Context, string, string, time.Duration) error {
	return errors.New("redis: connection refused")
}

// The audit row is committed before the session exists, so no usable token
// is ever unaudited. A session that then fails leaves the audit row and a
// revoked history row, and no session key.
func TestLoginWritesAuditBeforeSession(t *testing.T) {
	e := newEnv(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	users, history := repository.NewUserRepo(e.pool), repository.NewTokenHistoryRepo(e.pool)
	svc, err := service.NewAuthService(users, history, downSessions{session.NewRedisStore(rdb)}, session.NewLockout(rdb), e.s,
		access.NewLoginBuilder(access.New(rdb), e.pool), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Register(e.ctx, "first@example.com", "password123"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Login(e.ctx, service.LoginInput{Email: "first@example.com", Password: "password123"}); err == nil {
		t.Fatal("login succeeded without a session")
	}
	if n := e.auditRows("auth.login"); n != 1 {
		t.Fatalf("auth.login rows = %d, want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM auth_token_history WHERE revoked_at IS NOT NULL`); n != 1 {
		t.Fatalf("revoked history rows = %d, want 1", n)
	}
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, session.KeyPrefix) || strings.HasPrefix(k, session.IdlePrefix) {
			t.Fatalf("session key after the failed login: %s", k)
		}
	}
	e.verify()
}
