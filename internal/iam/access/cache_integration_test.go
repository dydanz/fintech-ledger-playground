//go:build integration

package access_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/testutil/pgtest"
)

// M2.1: the per-user access set iam:access:<user_id> (TRD §6.4), built at
// login and refreshed for users with sessions when access changes.

type env struct {
	t        *testing.T
	ctx      context.Context
	pool     *pgxpool.Pool
	mr       *miniredis.Miniredis
	rdb      *redis.Client
	cache    *access.Cache
	sessions *session.RedisStore
	st       *store.Store
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := pgtest.New(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	c := access.New(rdb)
	e := &env{t: t, ctx: context.Background(), pool: pool, mr: mr, rdb: rdb, cache: c,
		sessions: session.NewRedisStore(rdb), st: store.New(pool, audit.NewWriter()).WithRefresher(c)}
	if _, err := e.st.SyncCatalog(e.ctx, catalog.All()); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) user(email string, groups ...string) string {
	e.t.Helper()
	m := audit.Event{Action: "user.registered", TargetType: "user"}
	u, err := e.st.Register(e.ctx, email, "hash", m)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, g := range groups {
		if _, err := e.pool.Exec(e.ctx, `INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason)
			SELECT $1, id, 'test', 'membership for the test' FROM iam.groups WHERE code = $2`, u.ID, g); err != nil {
			e.t.Fatal(err)
		}
	}
	return u.ID
}

func (e *env) login(userID, hash string, ttl time.Duration) {
	e.t.Helper()
	if err := e.sessions.Create(e.ctx, hash, userID, ttl); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) set(userID string) []string {
	e.t.Helper()
	m, err := e.mr.Members(access.KeyPrefix + userID)
	if err != nil {
		return nil
	}
	slices.Sort(m)
	return m
}

func (e *env) refresh(userIDs ...string) {
	e.t.Helper()
	if err := pgx.BeginFunc(e.ctx, e.pool, func(tx pgx.Tx) error { return e.cache.Refresh(e.ctx, tx, userIDs) }); err != nil {
		e.t.Fatal(err)
	}
}

func TestBuildAtLoginBeforeTheSession(t *testing.T) {
	e := newEnv(t)
	u := e.user("first@example.com")
	// The first login builds the set before any session exists: it lives
	// for the session's TTL.
	if err := access.NewLoginBuilder(e.cache, e.pool).BuildAtLogin(e.ctx, u, 6*time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := e.set(u); !slices.Contains(got, "iam.profile.read") || slices.Contains(got, "console.ops.monitor.read") {
		t.Fatalf("customer set = %v", got)
	}
	if ttl := e.mr.TTL(access.KeyPrefix + u); ttl != 6*time.Hour {
		t.Fatalf("set TTL = %v, want 6h", ttl)
	}
}

func TestReplaceTTLFollowsNewestSession(t *testing.T) {
	e := newEnv(t)
	u := e.user("ttl@example.com")
	e.login(u, "h1", time.Hour)
	e.mr.FastForward(10 * time.Minute)
	e.login(u, "h2", 2*time.Hour) // the index now lives 2 h
	if err := e.cache.Replace(e.ctx, u, []string{"a.b"}, 0); err != nil {
		t.Fatal(err)
	}
	idx, set := e.mr.TTL(session.UserIndexPrefix+u), e.mr.TTL(access.KeyPrefix+u)
	if d := idx - set; d < -time.Second || d > time.Second || set <= 0 {
		t.Fatalf("set TTL %v, index TTL %v: want equal within 1 s", set, idx)
	}
	// A minimum longer than the index wins.
	if err := e.cache.Replace(e.ctx, u, []string{"a.b"}, 6*time.Hour); err != nil {
		t.Fatal(err)
	}
	if set := e.mr.TTL(access.KeyPrefix + u); set != 6*time.Hour {
		t.Fatalf("set TTL = %v, want 6h", set)
	}
}

// Redis can't hold an empty set: a user with no access gets the single
// member "-", so the key exists and reads as "built, nothing granted".
func TestReplaceEmptyStoresPlaceholder(t *testing.T) {
	e := newEnv(t)
	u := e.user("none@example.com")
	e.login(u, "h1", time.Hour)
	if err := e.cache.Replace(e.ctx, u, nil, 0); err != nil {
		t.Fatal(err)
	}
	if got := e.set(u); !slices.Equal(got, []string{access.Empty}) {
		t.Fatalf("empty set = %v, want [%s]", got, access.Empty)
	}
}

func TestReplaceWithoutSessionLeavesNoKey(t *testing.T) {
	e := newEnv(t)
	u := e.user("gone@example.com")
	if err := e.cache.Replace(e.ctx, u, []string{"a.b"}, 0); err != nil {
		t.Fatal(err)
	}
	if e.mr.Exists(access.KeyPrefix + u) {
		t.Fatal("a set was kept for a user with no session")
	}
}

func TestRefreshSkipsInactive(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.user("a@example.com", "operations"), e.user("b@example.com", "operations"), e.user("c@example.com", "operations")
	e.login(b, "hb", time.Hour)
	active, err := e.cache.Active(e.ctx, []string{a, b, c})
	if err != nil || !slices.Equal(active, []string{b}) {
		t.Fatalf("Active = %v %v, want [b]", active, err)
	}
	e.refresh(a, b, c)
	if e.mr.Exists(access.KeyPrefix+a) || e.mr.Exists(access.KeyPrefix+c) {
		t.Fatal("a set was built for a user without a session")
	}
	if !slices.Contains(e.set(b), "console.ops.monitor.read") {
		t.Fatalf("b's set = %v", e.set(b))
	}
}

func TestRefreshReflectsRemovedMembership(t *testing.T) {
	e := newEnv(t)
	u := e.user("ops@example.com", "operations")
	e.login(u, "h1", time.Hour)
	e.refresh(u)
	e.exec(`DELETE FROM iam.user_groups WHERE user_id = $1 AND group_id = (SELECT id FROM iam.groups WHERE code = 'operations')`, u)
	e.refresh(u)
	if slices.Contains(e.set(u), "console.ops.monitor.read") {
		t.Fatalf("set after leaving operations = %v", e.set(u))
	}
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func without(code string) []catalog.Entry {
	var out []catalog.Entry
	for _, en := range catalog.All() {
		if en.Code != code {
			out = append(out, en)
		}
	}
	return out
}

// From M1.3: an entry retired by a sync leaves the sets of users who are
// logged in, inside the sync's transaction.
func TestSyncRetiredEntryLeavesActiveSessions(t *testing.T) {
	e := newEnv(t)
	u := e.user("cust@example.com")
	e.login(u, "h1", time.Hour)
	e.refresh(u)
	const code = "ledger.my_transactions.get"
	if !slices.Contains(e.set(u), code) {
		t.Fatalf("set before = %v", e.set(u))
	}
	if _, err := e.st.SyncCatalog(e.ctx, without(code)); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(e.set(u), code) {
		t.Fatalf("retired %s still in the set %v", code, e.set(u))
	}
}

// A new entry reaches the users who are logged in once the sync commits, so
// a deploy that adds a route doesn't answer 403 until everyone logs in again.
func TestSyncAddedEntryReachesActiveSessions(t *testing.T) {
	e := newEnv(t)
	u := e.user("cust@example.com")
	e.login(u, "h1", time.Hour)
	e.refresh(u)
	extra := catalog.Entry{Code: "ledger.my_statements.list", Kind: catalog.API, Service: "ledger-api", Method: "GET",
		Path: "/api/v1/ledger/statements", Description: "test", Roles: []string{"customer"}}
	if _, err := e.st.SyncCatalog(e.ctx, append(catalog.All(), extra)); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(e.set(u), extra.Code) {
		t.Fatalf("new entry not in the set %v", e.set(u))
	}
}

type failingRefresher struct{}

func (failingRefresher) Refresh(context.Context, pgx.Tx, []string) error {
	return errors.New("redis: connection refused")
}

// Retiring with Redis down rolls the sync back (the cache may only ever hold
// less than the database); adding with Redis down commits and reports the
// cache as stale.
func TestSyncWithRedisDown(t *testing.T) {
	e := newEnv(t)
	u := e.user("cust@example.com")
	e.login(u, "h1", time.Hour)
	down := store.New(e.pool, audit.NewWriter()).WithRefresher(failingRefresher{})
	const code = "ledger.my_transactions.get"
	if _, err := down.SyncCatalog(e.ctx, without(code)); err == nil || errors.Is(err, store.ErrCacheStale) {
		t.Fatalf("retire with Redis down: %v, want a failed sync", err)
	}
	var retired bool
	if err := e.pool.QueryRow(e.ctx, `SELECT retired_at IS NOT NULL FROM iam.access WHERE code = $1`, code).Scan(&retired); err != nil || retired {
		t.Fatalf("retired = %v %v: the sync should have rolled back", retired, err)
	}

	extra := catalog.Entry{Code: "ledger.my_statements.list", Kind: catalog.API, Service: "ledger-api", Method: "GET",
		Path: "/api/v1/ledger/statements", Description: "test", Roles: []string{"customer"}}
	r, err := down.SyncCatalog(e.ctx, append(catalog.All(), extra))
	if !errors.Is(err, store.ErrCacheStale) || !slices.Equal(r.Added, []string{extra.Code}) {
		t.Fatalf("add with Redis down = %+v %v, want Added and ErrCacheStale", r, err)
	}
}

// The Lua against a real Redis. Skipped unless TEST_REDIS_ADDR is set.
func TestReplaceAgainstRedis(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR not set")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, Username: os.Getenv("TEST_REDIS_USERNAME"), Password: os.Getenv("TEST_REDIS_PASSWORD")})
	t.Cleanup(func() { rdb.Close() })
	ctx := context.Background()
	u := "itest-access-" + time.Now().Format("150405.000000000")
	t.Cleanup(func() { rdb.Del(ctx, access.KeyPrefix+u, session.UserIndexPrefix+u, session.KeyPrefix+u+"-h") })
	if err := session.NewRedisStore(rdb).Create(ctx, u+"-h", u, time.Minute); err != nil {
		t.Fatal(err)
	}
	c := access.New(rdb)
	if err := c.Replace(ctx, u, []string{"b.c", "a.b"}, 0); err != nil {
		t.Fatal(err)
	}
	got, _ := rdb.SMembers(ctx, access.KeyPrefix+u).Result()
	slices.Sort(got)
	if !slices.Equal(got, []string{"a.b", "b.c"}) {
		t.Fatalf("set = %v", got)
	}
	if ttl := rdb.PTTL(ctx, access.KeyPrefix+u).Val(); ttl <= 0 || ttl > time.Minute {
		t.Fatalf("set TTL = %v, want (0, 1m]", ttl)
	}
	if err := c.Replace(ctx, u, nil, 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := rdb.SMembers(ctx, access.KeyPrefix+u).Result(); !slices.Equal(got, []string{access.Empty}) {
		t.Fatalf("empty set = %v", got)
	}
}

// A login's build waits for a change's refresh to commit: otherwise it could
// read the access as it was before the change and write it after the
// refresh, undoing a removal until the next change.
func TestLoginBuildWaitsForRefresh(t *testing.T) {
	e := newEnv(t)
	u := e.user("ops@example.com", "operations")
	e.login(u, "h1", time.Hour)

	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx)
	if _, err := tx.Exec(e.ctx, `DELETE FROM iam.user_groups WHERE user_id = $1
		AND group_id = (SELECT id FROM iam.groups WHERE code = 'operations')`, u); err != nil {
		t.Fatal(err)
	}
	if err := e.cache.Refresh(e.ctx, tx, []string{u}); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- access.NewLoginBuilder(e.cache, e.pool).BuildAtLogin(e.ctx, u, time.Hour) }()
	select {
	case err := <-done:
		t.Fatalf("the login build didn't wait for the change (err %v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if slices.Contains(e.set(u), "console.ops.monitor.read") {
		t.Fatalf("the login build restored removed access: %v", e.set(u))
	}
}
