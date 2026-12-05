//go:build integration

package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/testutil/pgtest"
	"fintech-ledger-playground/internal/token"
)

type bootEnv struct {
	t    *testing.T
	ctx  context.Context
	db   *pgxpool.Pool
	rdb  *redis.Client
	logs *bytes.Buffer
}

func newBootEnv(t *testing.T) *bootEnv {
	t.Helper()
	db := pgtest.New(t)
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { rdb.Close() })
	e := &bootEnv{t: t, ctx: context.Background(), db: db, rdb: rdb, logs: &bytes.Buffer{}}
	// As at iam-api's startup: super-admin then holds every entry.
	if _, err := store.New(db, audit.NewWriter()).SyncCatalog(e.ctx, catalog.All()); err != nil {
		t.Fatal(err)
	}
	return e
}

// run is `iam-api bootstrap-superadmin <args>` with stdin; it returns what
// was printed and the error.
func (e *bootEnv) run(stdin string, args ...string) (string, error) {
	e.t.Helper()
	var out bytes.Buffer
	log := logger.New(e.logs, slog.LevelDebug, "iam-api")
	err := runBootstrap(e.ctx, log, e.db, e.rdb, bcrypt.MinCost, args, strings.NewReader(stdin), &out, io.Discard)
	return out.String(), err
}

func (e *bootEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (e *bootEnv) superAdmins() int {
	return e.count(`SELECT count(*) FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id WHERE g.code = 'super-admins'`)
}

// TRD §4.4, plan M2.4: the first run registers the user (password from
// stdin), adds them to super-admins and writes two audit rows; the second
// run refuses. With an existing email, only the membership is added and the
// password is left alone.
func TestBootstrapSuperAdminOnce(t *testing.T) {
	const pw = "a-good-password-2026"
	args := func(email string) []string {
		return []string{"--email", email, "--by", "dandi", "--reason", "first super admin, for testing"}
	}

	t.Run("new user, then refused", func(t *testing.T) {
		e := newBootEnv(t)
		out, err := e.run(pw+"\n", args("Root@Example.com")...)
		if err != nil {
			t.Fatalf("first run: %v (%s)", err, out)
		}
		if strings.Contains(strings.ToLower(out), "example.com") {
			t.Fatalf("the email was printed: %q", out)
		}
		u, err := repository.NewUserRepo(e.db).GetByEmail(e.ctx, "root@example.com")
		if err != nil {
			t.Fatal(err)
		}
		if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(pw)) != nil {
			t.Fatal("the stored hash isn't the password read from stdin")
		}
		if !strings.Contains(out, u.ID) {
			t.Fatalf("output %q doesn't name the user id", out)
		}
		if n := e.count(`SELECT count(*) FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
			WHERE ug.user_id = $1 AND g.code = 'super-admins' AND ug.granted_by = 'dandi'
			AND ug.reason = 'first super admin, for testing' AND ug.expires_at IS NULL`, u.ID); n != 1 {
			t.Fatalf("super-admins memberships = %d, want 1", n)
		}
		if n := e.count(`SELECT count(*) FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
			WHERE ug.user_id = $1 AND g.code = 'customers'`, u.ID); n != 1 {
			t.Fatalf("customers memberships = %d, want 1 (registration joins customers)", n)
		}
		for _, action := range []string{"user.registered", "group.member_added"} {
			if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE action = $1 AND actor_kind = 'cli' AND actor_user_id IS NULL
				AND target_type = 'user' AND target_id = $2::text`, action, u.ID); n != 1 {
				t.Errorf("%s rows (actor cli, target the user) = %d, want 1", action, n)
			}
		}
		if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE action = 'group.member_added'
			AND reason = 'first super admin, for testing' AND after->>'group' = 'super-admins'`); n != 1 {
			t.Errorf("group.member_added doesn't record the group and reason")
		}
		if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE concat_ws(' ', before::text, after::text, reason, target_id)
			ILIKE '%example.com%' OR concat_ws(' ', before::text, after::text, reason) LIKE '%' || $1 || '%'`, pw); n != 0 {
			t.Fatal("the email or password is in the audit log")
		}
		if _, err := audit.Verify(e.ctx, e.db, 0); err != nil {
			t.Fatalf("audit chain: %v", err)
		}
		codes, err := store.EffectiveAccess(e.ctx, e.db, u.ID)
		if err != nil || len(codes) != len(storedCodes()) {
			t.Fatalf("super admin holds %d codes, want all %d stored entries (%v)", len(codes), len(storedCodes()), err)
		}

		users, audits := e.count(`SELECT count(*) FROM users`), e.count(`SELECT count(*) FROM iam.audit_log`)
		if _, err := e.run(pw+"\n", args("second@example.com")...); err == nil || !strings.Contains(err.Error(), "already") {
			t.Fatalf("second run: err = %v, want a refusal (super-admins already has a member)", err)
		}
		if e.count(`SELECT count(*) FROM users`) != users || e.count(`SELECT count(*) FROM iam.audit_log`) != audits || e.superAdmins() != 1 {
			t.Fatal("the refused run changed something")
		}
	})

	t.Run("existing user keeps their password, and a session gets the access", func(t *testing.T) {
		e := newBootEnv(t)
		hash, _ := bcrypt.GenerateFromPassword([]byte("their-own-password"), bcrypt.MinCost)
		m := audit.Event{Action: "user.registered", TargetType: "user"}
		u, err := store.New(e.db, audit.NewWriter()).Register(e.ctx, "existing@example.com", string(hash), m)
		if err != nil {
			t.Fatal(err)
		}
		// They're logged in, with a customer's access set.
		tok, _ := token.Generate()
		if err := session.NewRedisStore(e.rdb).Create(e.ctx, token.Hash(tok), u.ID, time.Hour); err != nil {
			t.Fatal(err)
		}
		if err := access.New(e.rdb).Build(e.ctx, e.db, u.ID, 0); err != nil {
			t.Fatal(err)
		}

		// Nothing on stdin: it must not be read.
		if out, err := e.run("", args("EXISTING@example.com")...); err != nil {
			t.Fatalf("run: %v (%s)", err, out)
		}
		again, _ := repository.NewUserRepo(e.db).GetByID(e.ctx, u.ID)
		if again.PasswordHash != string(hash) {
			t.Fatal("the existing user's password changed")
		}
		if e.superAdmins() != 1 {
			t.Fatal("no super-admins membership")
		}
		if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE action = 'user.registered' AND actor_kind = 'cli'`); n != 0 {
			t.Fatalf("user.registered by cli = %d, want 0 for an existing user", n)
		}
		if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE action = 'group.member_added' AND actor_kind = 'cli'`); n != 1 {
			t.Fatalf("group.member_added = %d, want 1", n)
		}
		held, _ := e.rdb.SMembers(e.ctx, access.KeyPrefix+u.ID).Result()
		if len(held) < len(storedCodes()) || !slices.Contains(held, "iam.profile.read") {
			t.Fatalf("the logged-in user's access set has %d codes after the bootstrap, want all %d", len(held), len(storedCodes()))
		}
	})

	t.Run("bad input changes nothing", func(t *testing.T) {
		e := newBootEnv(t)
		for name, c := range map[string]struct {
			stdin string
			args  []string
		}{
			"short password": {"short\n", args("new@example.com")},
			"no password":    {"", args("new@example.com")},
			"no email":       {pw + "\n", []string{"--by", "dandi", "--reason", "first super admin, for testing"}},
			"short reason":   {pw + "\n", []string{"--email", "new@example.com", "--by", "dandi", "--reason", "testing"}},
			"no by":          {pw + "\n", []string{"--email", "new@example.com", "--reason", "first super admin, for testing"}},
			"password flag":  {"", append(args("new@example.com"), "--password", pw)},
		} {
			if _, err := e.run(c.stdin, c.args...); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
		if e.count(`SELECT count(*) FROM users`) != 0 || e.superAdmins() != 0 {
			t.Fatal("a refused run changed something")
		}
	})
}

func storedCodes() []string {
	var out []string
	for _, e := range catalog.All() {
		if e.Stored() {
			out = append(out, e.Code)
		}
	}
	return out
}
