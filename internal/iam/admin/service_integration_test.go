//go:build integration

package admin_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/admin"
	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/testutil/pgtest"
	"fintech-ledger-playground/internal/token"
)

type ienv struct {
	t     *testing.T
	ctx   context.Context
	db    *pgxpool.Pool
	rdb   *redis.Client
	st    *store.Store
	svc   *admin.Service
	admin string // an iam admin: the actor
}

func newIEnv(t *testing.T) *ienv {
	t.Helper()
	db := pgtest.New(t)
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { rdb.Close() })
	ctx := logger.WithContext(context.Background(), logger.New(io.Discard, slog.LevelDebug, "iam-api"))
	st := store.New(db, audit.NewWriter())
	if _, err := st.SyncCatalog(ctx, catalog.All()); err != nil {
		t.Fatal(err)
	}
	e := &ienv{t: t, ctx: ctx, db: db, rdb: rdb, st: st,
		svc: admin.New(admin.PG(st), access.New(rdb), session.NewRedisStore(rdb))}
	e.admin = e.user("admin")
	e.exec(`INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason) VALUES ($1, $2, 'test', 'the actor of the tests')`,
		e.admin, e.group("iam-admins"))
	return e
}

func (e *ienv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *ienv) scan(sql string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.db.QueryRow(e.ctx, sql, args...).Scan(&s); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

func (e *ienv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// user registers name@example.com (in customers) and returns the id.
func (e *ienv) user(name string) string {
	e.t.Helper()
	u, err := e.st.Register(e.ctx, name+"@example.com", "x", audit.Event{Action: "user.registered", TargetType: "user"})
	if err != nil {
		e.t.Fatal(err)
	}
	return u.ID
}

func (e *ienv) group(code string) string {
	return e.scan(`SELECT id FROM iam.groups WHERE code = $1`, code)
}
func (e *ienv) role(code string) string {
	return e.scan(`SELECT id FROM iam.roles WHERE code = $1`, code)
}
func (e *ienv) access(code string) string {
	return e.scan(`SELECT id FROM iam.access WHERE code = $1`, code)
}

// login gives userID a session, with its access set built from Postgres.
func (e *ienv) login(userID string) string {
	e.t.Helper()
	tok, _ := token.Generate()
	if err := session.NewRedisStore(e.rdb).Create(e.ctx, token.Hash(tok), userID, time.Hour); err != nil {
		e.t.Fatal(err)
	}
	if err := access.New(e.rdb).Build(e.ctx, e.db, userID, 0); err != nil {
		e.t.Fatal(err)
	}
	return tok
}

func (e *ienv) a() admin.Actor {
	return admin.Actor{UserID: e.admin, IP: "203.0.113.9", UserAgent: "admin-itest/1.0", RequestID: "req-itest"}
}

// cachedEqualsDB fails unless userID's Redis set is their effective access.
func (e *ienv) cachedEqualsDB(userID, when string) {
	e.t.Helper()
	got, err := e.rdb.SMembers(e.ctx, access.KeyPrefix+userID).Result()
	if err != nil {
		e.t.Fatal(err)
	}
	got = slices.DeleteFunc(got, func(s string) bool { return s == access.Empty })
	slices.Sort(got)
	want, err := store.EffectiveAccess(e.ctx, e.db, userID)
	if err != nil {
		e.t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		e.t.Fatalf("%s: Redis %v, database %v", when, got, want)
	}
}

// The guard sees a removal on the very next request (TRD §6.4).
func TestRemoveMemberTakesEffectNextRequest(t *testing.T) {
	e := newIEnv(t)
	u := e.user("ops-person")
	tok := e.login(u)
	gin.SetMode(gin.TestMode)
	r, err := api.NewBaseEngine(logger.New(io.Discard, slog.LevelInfo, "test"), nil, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	r.GET("/monitor", guard.New(e.rdb).Require("console.ops.monitor.read"), func(c *gin.Context) { c.Status(http.StatusOK) })
	get := func() int {
		req := httptest.NewRequest(http.MethodGet, "/monitor", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	if s := get(); s != http.StatusForbidden {
		t.Fatalf("before joining operations: %d, want 403", s)
	}
	if res, err := e.svc.AddMember(e.ctx, e.a(), e.group("operations"), u, nil, "ops on-call rotation"); err != nil || res.CacheStale {
		t.Fatalf("AddMember = %+v, %v", res, err)
	}
	if s := get(); s != http.StatusOK {
		t.Fatalf("after joining operations: %d, want 200", s)
	}
	if err := e.svc.RemoveMember(e.ctx, e.a(), e.group("operations"), u, "rotation ended today"); err != nil {
		t.Fatal(err)
	}
	if s := get(); s != http.StatusForbidden {
		t.Fatalf("on the next request after the removal: %d, want 403", s)
	}
}

// Disabling ends every session at once, and the user is disabled with the
// token history stamped.
func TestDisableEndsSessions(t *testing.T) {
	e := newIEnv(t)
	u := e.user("leaver")
	tok1, tok2 := e.login(u), e.login(u)
	if err := e.svc.DisableUser(e.ctx, e.a(), u, "left the company, HR-77"); err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{tok1, tok2} {
		if n := e.rdb.Exists(e.ctx, session.KeyPrefix+token.Hash(tok)).Val(); n != 0 {
			t.Fatal("a session survived the disable")
		}
	}
	if n := e.rdb.Exists(e.ctx, access.KeyPrefix+u).Val(); n != 0 {
		t.Fatal("the access set survived the disable")
	}
	if s := e.scan(`SELECT status FROM users WHERE id = $1`, u); s != "disabled" {
		t.Fatalf("status = %s", s)
	}
	if err := e.svc.EnableUser(e.ctx, e.a(), u, "rehired, HR-78 approved"); err != nil {
		t.Fatal(err)
	}
	if s := e.scan(`SELECT status FROM users WHERE id = $1`, u); s != "active" {
		t.Fatalf("status after enable = %s", s)
	}
}

// Every change writes exactly one audit row (TRD §7.1): the actor with IP,
// user agent and request id, the reason, before/after, never an email.
func TestEveryChangeWritesOneAuditRow(t *testing.T) {
	e := newIEnv(t)
	u := e.user("target")
	e.login(u)
	var g, r string
	name := "Support desk"
	desc := "front-line support"
	steps := []struct {
		action, targetType string
		call               func(reason string) (string, error) // returns the target id
	}{
		{"group.created", "group", func(rs string) (string, error) {
			x, err := e.svc.CreateGroup(e.ctx, e.a(), store.Group{Code: "support", Name: "Support"}, rs)
			g = x.ID
			return g, err
		}},
		{"group.updated", "group", func(rs string) (string, error) {
			_, err := e.svc.UpdateGroup(e.ctx, e.a(), g, admin.Update{Name: &name, Description: &desc}, rs)
			return g, err
		}},
		{"role.created", "role", func(rs string) (string, error) {
			x, err := e.svc.CreateRole(e.ctx, e.a(), store.Role{Code: "support-agent", Name: "Support agent"}, rs)
			r = x.ID
			return r, err
		}},
		{"role.updated", "role", func(rs string) (string, error) {
			_, err := e.svc.UpdateRole(e.ctx, e.a(), r, admin.Update{Description: &desc}, rs)
			return r, err
		}},
		{"role.access_added", "role", func(rs string) (string, error) {
			_, err := e.svc.AddRoleAccess(e.ctx, e.a(), r, e.access("console.ops.monitor.read"), rs)
			return r, err
		}},
		{"group.role_added", "group", func(rs string) (string, error) {
			_, err := e.svc.AddGroupRole(e.ctx, e.a(), g, r, rs)
			return g, err
		}},
		{"group.member_added", "user", func(rs string) (string, error) {
			exp := time.Now().Add(30 * 24 * time.Hour)
			_, err := e.svc.AddMember(e.ctx, e.a(), g, u, &exp, rs)
			return u, err
		}},
		{"session.revoked", "user", func(rs string) (string, error) { return u, e.svc.RevokeSessions(e.ctx, e.a(), u, rs) }},
		{"role.access_removed", "role", func(rs string) (string, error) {
			return r, e.svc.RemoveRoleAccess(e.ctx, e.a(), r, e.access("console.ops.monitor.read"), rs)
		}},
		{"group.role_removed", "group", func(rs string) (string, error) { return g, e.svc.RemoveGroupRole(e.ctx, e.a(), g, r, rs) }},
		{"group.member_removed", "user", func(rs string) (string, error) { return u, e.svc.RemoveMember(e.ctx, e.a(), g, u, rs) }},
		{"user.disabled", "user", func(rs string) (string, error) { return u, e.svc.DisableUser(e.ctx, e.a(), u, rs) }},
		{"user.enabled", "user", func(rs string) (string, error) { return u, e.svc.EnableUser(e.ctx, e.a(), u, rs) }},
	}
	for i, s := range steps {
		before := e.count(`SELECT count(*) FROM iam.audit_log`)
		rs := fmt.Sprintf("step %02d of the audit test, %s", i, s.action)
		target, err := s.call(rs)
		if err != nil {
			t.Fatalf("%s: %v", s.action, err)
		}
		if n := e.count(`SELECT count(*) FROM iam.audit_log`); n != before+1 {
			t.Fatalf("%s wrote %d audit rows, want 1", s.action, n-before)
		}
		row := e.count(`SELECT count(*) FROM iam.audit_log WHERE id = (SELECT max(id) FROM iam.audit_log)
			AND action = $1 AND actor_kind = 'user' AND actor_user_id = $2 AND actor_ip = '203.0.113.9'
			AND user_agent = 'admin-itest/1.0' AND request_id = 'req-itest' AND reason = $3
			AND target_type = $4 AND target_id = $5 AND (before IS NOT NULL OR after IS NOT NULL)`,
			s.action, e.admin, rs, s.targetType, target)
		if row != 1 {
			t.Fatalf("%s: the audit row doesn't record actor, reason, target and before/after: %s", s.action,
				e.scan(`SELECT row_to_json(a)::text FROM iam.audit_log a ORDER BY id DESC LIMIT 1`))
		}
	}
	if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE concat_ws(' ', before::text, after::text, reason) ILIKE '%example.com%'`); n != 0 {
		t.Fatal("an email is in the audit log")
	}
	if _, err := audit.Verify(e.ctx, e.db, 0); err != nil {
		t.Fatalf("audit chain: %v", err)
	}
	// session.revoked and user.disabled ended the user's sessions, so no
	// set is kept: nothing stale survives the removals that came after.
	if n := e.rdb.Exists(e.ctx, access.KeyPrefix+u).Val(); n != 0 {
		t.Fatalf("a user without a session still has an access set: %v", e.rdb.SMembers(e.ctx, access.KeyPrefix+u).Val())
	}
}

// Review Focus 1: two admins change one logged-in user at once, one adding
// a group and one removing another. Afterwards Redis equals the database.
func TestConcurrentChangesLeaveCacheEqualToDatabase(t *testing.T) {
	e := newIEnv(t)
	second := e.user("admin2")
	e.exec(`INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason) VALUES ($1, $2, 'test', 'the second actor')`,
		second, e.group("iam-admins"))
	a2 := admin.Actor{UserID: second, IP: "203.0.113.10", UserAgent: "admin-itest/1.0", RequestID: "req-2"}
	u := e.user("busy")
	g1, g2 := e.group("operations"), e.group("auditors")
	if _, err := e.svc.AddMember(e.ctx, e.a(), g2, u, nil, "starts as an auditor"); err != nil {
		t.Fatal(err)
	}
	e.login(u)
	for round := range 20 {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, errs[0] = e.svc.AddMember(e.ctx, e.a(), g1, u, nil, "round add, concurrent")
		}()
		go func() { defer wg.Done(); errs[1] = e.svc.RemoveMember(e.ctx, a2, g2, u, "round remove, concurrent") }()
		wg.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatalf("round %d: %v", round, errs)
		}
		e.cachedEqualsDB(u, fmt.Sprintf("round %d, after the concurrent pair", round))
		// Back to the start, also concurrently, the other way round.
		wg.Add(2)
		go func() { defer wg.Done(); errs[0] = e.svc.RemoveMember(e.ctx, a2, g1, u, "round reset, concurrent") }()
		go func() {
			defer wg.Done()
			_, errs[1] = e.svc.AddMember(e.ctx, e.a(), g2, u, nil, "round reset, concurrent")
		}()
		wg.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatalf("round %d reset: %v", round, errs)
		}
		e.cachedEqualsDB(u, fmt.Sprintf("round %d, after the reset", round))
	}
}

// Review Focus 5: a role added to a group of 1,000 members, 200 of them
// logged in, finishes within the 5 s request timeout and writes only the
// 200 logged-in users' sets.
func TestRoleChangeRefreshesOnlyActiveMembers(t *testing.T) {
	e := newIEnv(t)
	g, err := e.svc.CreateGroup(e.ctx, e.a(), store.Group{Code: "big-group", Name: "Big group"}, "load test of the refresh")
	if err != nil {
		t.Fatal(err)
	}
	e.exec(`WITH u AS (INSERT INTO users (email, password_hash)
			SELECT 'bulk' || i || '@example.com', 'x' FROM generate_series(1, 1000) i RETURNING id)
		INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason) SELECT id, $1, 'test', 'bulk member for the test' FROM u`, g.ID)
	rows, err := e.db.Query(e.ctx, `SELECT user_id::text FROM iam.user_groups WHERE group_id = $1 ORDER BY user_id LIMIT 200`, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	var active []string
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		active = append(active, id)
	}
	rows.Close()
	sessions := session.NewRedisStore(e.rdb)
	for _, id := range active {
		tok, _ := token.Generate()
		if err := sessions.Create(e.ctx, token.Hash(tok), id, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	keysBefore := len(e.rdb.Keys(e.ctx, access.KeyPrefix+"*").Val())

	start := time.Now()
	ctx, cancel := context.WithTimeout(e.ctx, 5*time.Second)
	defer cancel()
	res, err := e.svc.AddGroupRole(ctx, e.a(), g.ID, e.role("auditor"), "auditors for the whole group")
	took := time.Since(start)
	if err != nil || res.CacheStale {
		t.Fatalf("AddGroupRole = %+v, %v after %v", res, err, took)
	}
	if took > 5*time.Second {
		t.Fatalf("took %v, over the 5 s request timeout", took)
	}
	keys := e.rdb.Keys(e.ctx, access.KeyPrefix+"*").Val()
	if len(keys)-keysBefore != 200 {
		t.Fatalf("%d access sets written, want 200 (the logged-in members only)", len(keys)-keysBefore)
	}
	for _, k := range keys {
		id := strings.TrimPrefix(k, access.KeyPrefix)
		if id != e.admin && !slices.Contains(active, id) {
			t.Fatalf("a set was written for %s, who isn't logged in", id)
		}
	}
	t.Logf("AddGroupRole over 1,000 members, 200 logged in: %v", took)
}
