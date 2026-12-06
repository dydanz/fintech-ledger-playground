//go:build integration

package jobs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/admin"
	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/iam/jobs"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/session"
	"fintech-ledger-playground/internal/testutil/pgtest"
	"fintech-ledger-playground/internal/token"
)

type env struct {
	t    *testing.T
	ctx  context.Context
	db   *pgxpool.Pool
	rdb  *redis.Client
	st   *store.Store
	logs *bytes.Buffer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := pgtest.New(t)
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { rdb.Close() })
	logs := &bytes.Buffer{}
	ctx := logger.WithContext(context.Background(), logger.New(logs, slog.LevelDebug, "iam-api"))
	st := store.New(db, audit.NewWriter())
	if _, err := st.SyncCatalog(ctx, catalog.All()); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, ctx: ctx, db: db, rdb: rdb, st: st, logs: logs}
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (e *env) events(name string) []map[string]any {
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["event"] == name {
			out = append(out, m)
		}
	}
	return out
}

// A membership expiring in 1 s is gone after one job run; the user's
// access set in Redis no longer has the group's access; one audit row has
// actor system (TRD §6.4).
func TestExpiryJobRemovesAndAudits(t *testing.T) {
	e := newEnv(t)
	u, err := e.st.Register(e.ctx, "temp-auditor@example.com", "x", audit.Event{Action: "user.registered", TargetType: "user"})
	if err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason, expires_at)
		SELECT $1, id, 'test', 'temporary audit access', now() + interval '1 second' FROM iam.groups WHERE code = 'auditors'`, u.ID)

	// Logged in while the membership is live: the set holds the auditor's codes.
	tok, _ := token.Generate()
	if err := session.NewRedisStore(e.rdb).Create(e.ctx, token.Hash(tok), u.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := access.New(e.rdb).Build(e.ctx, e.db, u.ID, 0); err != nil {
		t.Fatal(err)
	}
	key := access.KeyPrefix + u.ID
	if ok, _ := e.rdb.SIsMember(e.ctx, key, "iam.audit.list").Result(); !ok {
		t.Fatal("setup: the auditor's set lacks iam.audit.list")
	}

	time.Sleep(1100 * time.Millisecond)
	svc := admin.New(admin.PG(e.st), access.New(e.rdb), session.NewRedisStore(e.rdb))
	if err := jobs.Expiry(svc)(e.ctx); err != nil {
		t.Fatal(err)
	}

	if n := e.count(`SELECT count(*) FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
		WHERE ug.user_id = $1 AND g.code = 'auditors'`, u.ID); n != 0 {
		t.Fatalf("%d auditors memberships left, want 0", n)
	}
	got, err := e.rdb.SMembers(e.ctx, key).Result()
	if err != nil {
		t.Fatal(err)
	}
	got = slices.DeleteFunc(got, func(s string) bool { return s == access.Empty })
	slices.Sort(got)
	want, err := store.EffectiveAccess(e.ctx, e.db, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) || slices.Contains(got, "iam.audit.list") {
		t.Fatalf("Redis set %v, want the database's %v without iam.audit.list", got, want)
	}
	if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE action = 'group.member_expired' AND actor_kind = 'system'
		AND actor_user_id IS NULL AND target_id = $1 AND before->>'group' = 'auditors'`, u.ID); n != 1 {
		t.Fatalf("%d group.member_expired rows by system, want 1", n)
	}
	if _, err := audit.Verify(e.ctx, e.db, 0); err != nil {
		t.Fatalf("chain after the expiry: %v", err)
	}
	ev := e.events("iam.expiry")
	if len(ev) != 1 || ev[0]["outcome"] != "success" || ev[0]["removed"] != float64(1) {
		t.Fatalf("iam.expiry events = %v, want one success with removed 1", ev)
	}

	// Nothing left: the next run removes and logs nothing.
	e.logs.Reset()
	if err := jobs.Expiry(svc)(e.ctx); err != nil {
		t.Fatal(err)
	}
	if ev := e.events("iam.expiry"); len(ev) != 0 {
		t.Fatalf("an empty run logged %v", ev)
	}
}

// After a row is edited behind the trigger's back, the job logs
// iam.audit_verify failure chain_broken with that row's id, and keeps
// reporting it on every run.
func TestVerifyJobLogsBreak(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"a", "b", "c"} {
		if _, err := e.st.Register(e.ctx, name+"@example.com", "x", audit.Event{Action: "user.registered", TargetType: "user"}); err != nil {
			t.Fatal(err)
		}
	}
	v := jobs.NewVerifier(e.db)
	if err := v.Run(e.ctx); err != nil {
		t.Fatalf("clean chain: %v", err)
	}
	ok := e.events("iam.audit_verify")
	if len(ok) != 1 || ok[0]["outcome"] != "success" || ok[0]["level"] != "INFO" && ok[0]["level"] != "info" {
		t.Fatalf("clean run events = %v, want one success", ok)
	}
	verified := v.Last()
	if verified == 0 {
		t.Fatal("nothing verified")
	}

	// A new row, then an edit to it.
	if _, err := e.st.Register(e.ctx, "d@example.com", "x", audit.Event{Action: "user.registered", TargetType: "user"}); err != nil {
		t.Fatal(err)
	}
	var edited int64
	if err := e.db.QueryRow(e.ctx, `SELECT max(id) FROM iam.audit_log`).Scan(&edited); err != nil {
		t.Fatal(err)
	}
	e.exec(`ALTER TABLE iam.audit_log DISABLE TRIGGER audit_log_guard_row`)
	e.exec(`UPDATE iam.audit_log SET reason = 'edited after the fact' WHERE id = $1`, edited)
	e.exec(`ALTER TABLE iam.audit_log ENABLE TRIGGER audit_log_guard_row`)

	for run := 1; run <= 2; run++ {
		e.logs.Reset()
		if err := v.Run(e.ctx); err == nil {
			t.Fatalf("run %d: no error on a broken chain", run)
		}
		ev := e.events("iam.audit_verify")
		if len(ev) != 1 || ev[0]["outcome"] != "failure" || ev[0]["reason"] != "chain_broken" || ev[0]["id"] != float64(edited) ||
			strings.ToLower(ev[0]["level"].(string)) != "error" {
			t.Fatalf("run %d: events = %v, want one error chain_broken at id %d", run, ev, edited)
		}
		if ev[0]["from_id"] != float64(verified) {
			t.Fatalf("run %d: from_id = %v, want the last verified %d (incremental)", run, ev[0]["from_id"], verified)
		}
	}
}
