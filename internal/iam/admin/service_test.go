package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/iam/admin"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
)

// Ids: users must be UUIDs (the audit row's actor_user_id).
const (
	adminA = "00000000-0000-4000-8000-00000000000a" // in iam-admins and operations
	adminB = "00000000-0000-4000-8000-00000000000b" // in iam-admins
	userU  = "00000000-0000-4000-8000-0000000000aa" // a customer
	rootR  = "00000000-0000-4000-8000-0000000000ee" // the only super admin
	reason = "ticket IAM-42: access review"
)

type env struct {
	t        *testing.T
	svc      *admin.Service
	st       *fakeStore
	cache    *fakeCache
	sessions *fakeSessions
	logs     *bytes.Buffer
	ctx      context.Context
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st := newFakeStore()
	s := st.state
	for _, g := range []store.Group{{ID: "g-customers", Code: "customers", Name: "Customers"}, {ID: "g-operations", Code: "operations", Name: "Operations"},
		{ID: "g-auditors", Code: "auditors", Name: "Auditors"}, {ID: "g-iam-admins", Code: "iam-admins", Name: "IAM admins"},
		{ID: "g-super-admins", Code: "super-admins", Name: "Super admins"}} {
		s.groups[g.ID] = g
	}
	for _, r := range []store.Role{{ID: "r-customer", Code: "customer"}, {ID: "r-ops-viewer", Code: "ops-viewer"}, {ID: "r-auditor", Code: "auditor"},
		{ID: "r-iam-admin", Code: "iam-admin", Privileged: true}, {ID: "r-super-admin", Code: "super-admin", Privileged: true}} {
		s.roles[r.ID] = r
	}
	s.access["a-monitor"] = store.Access{ID: "a-monitor", Code: "console.ops.monitor.read"}
	s.access["a-audit"] = store.Access{ID: "a-audit", Code: "iam.audit.list"}
	s.access["a-gone"] = store.Access{ID: "a-gone", Code: "old.thing", Retired: true}
	for k := range map[[2]string]bool{{"g-customers", "r-customer"}: true, {"g-operations", "r-ops-viewer"}: true, {"g-auditors", "r-auditor"}: true,
		{"g-iam-admins", "r-iam-admin"}: true, {"g-super-admins", "r-super-admin"}: true} {
		s.groupRoles[k] = true
	}
	s.roleAccess[[2]string{"r-ops-viewer", "a-monitor"}] = true
	for _, u := range []string{adminA, adminB, userU, rootR} {
		s.users[u] = "active"
		s.members[[2]string{"g-customers", u}] = nil
	}
	s.members[[2]string{"g-iam-admins", adminA}] = nil
	s.members[[2]string{"g-iam-admins", adminB}] = nil
	s.members[[2]string{"g-operations", adminA}] = nil
	s.members[[2]string{"g-super-admins", rootR}] = nil
	s.history[userU] = 3

	logs := &bytes.Buffer{}
	cache := &fakeCache{}
	sessions := &fakeSessions{cache: cache}
	return &env{t: t, svc: admin.New(st, cache, sessions), st: st, cache: cache, sessions: sessions, logs: logs,
		ctx: logger.WithContext(context.Background(), logger.New(logs, slog.LevelDebug, "iam-api"))}
}

func actor(id string) admin.Actor {
	return admin.Actor{UserID: id, IP: "203.0.113.9", UserAgent: "admin-test/1.0", RequestID: "req-1"}
}

// events returns the log lines with this event name.
func (e *env) events(name string) []map[string]any {
	e.t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["event"] == name {
			out = append(out, m)
		}
	}
	return out
}

// lastChange is the one iam.change event since the buffer was reset.
func (e *env) lastChange() map[string]any {
	e.t.Helper()
	ev := e.events("iam.change")
	if len(ev) != 1 {
		e.t.Fatalf("%d iam.change events, want 1:\n%s", len(ev), e.logs)
	}
	return ev[0]
}

func wantEvent(t *testing.T, ev map[string]any, level, outcome, reason string) {
	t.Helper()
	if ev["level"] != level || ev["outcome"] != outcome || (reason != "" && ev["reason"] != reason) {
		t.Fatalf("event = %v, want %s/%s/%s", ev, level, outcome, reason)
	}
}

// Every admin change takes a reason of 10-500 characters (TRD §7.2): 9 are
// refused before anything is read or written.
func TestReasonRequired(t *testing.T) {
	cases := map[string]func(e *env, r string) error{
		"AddMember": func(e *env, r string) error {
			_, err := e.svc.AddMember(e.ctx, actor(adminA), "g-auditors", userU, nil, r)
			return err
		},
		"RemoveMember": func(e *env, r string) error { return e.svc.RemoveMember(e.ctx, actor(adminA), "g-customers", userU, r) },
		"RemoveGroupRole": func(e *env, r string) error {
			return e.svc.RemoveGroupRole(e.ctx, actor(adminB), "g-operations", "r-ops-viewer", r)
		},
		"AddRoleAccess": func(e *env, r string) error {
			_, err := e.svc.AddRoleAccess(e.ctx, actor(adminB), "r-auditor", "a-audit", r)
			return err
		},
		"CreateGroup": func(e *env, r string) error {
			_, err := e.svc.CreateGroup(e.ctx, actor(adminA), store.Group{Code: "support", Name: "Support"}, r)
			return err
		},
		"DisableUser":    func(e *env, r string) error { return e.svc.DisableUser(e.ctx, actor(adminA), userU, r) },
		"RevokeSessions": func(e *env, r string) error { return e.svc.RevokeSessions(e.ctx, actor(adminA), userU, r) },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			if err := call(e, "123456789"); !errors.Is(err, admin.ErrReasonRequired) {
				t.Fatalf("9 characters: err = %v, want ErrReasonRequired", err)
			}
			if e.st.commits != 0 || len(e.sessions.revoked) != 0 {
				t.Fatal("a refused change wrote something")
			}
			wantEvent(t, e.lastChange(), "warn", "denied", "reason_required")
			if err := call(e, " 1234567890 "); err != nil {
				t.Fatalf("10 characters: %v", err)
			}
		})
	}
}

// Nobody changes their own access (TRD §7.2): their own memberships, their
// own account, a role they hold.
func TestSelfChangeRefused(t *testing.T) {
	cases := map[string]func(e *env) error{
		"join a group": func(e *env) error {
			_, err := e.svc.AddMember(e.ctx, actor(adminA), "g-auditors", adminA, nil, reason)
			return err
		},
		"leave a group":    func(e *env) error { return e.svc.RemoveMember(e.ctx, actor(adminA), "g-operations", adminA, reason) },
		"disable self":     func(e *env) error { return e.svc.DisableUser(e.ctx, actor(adminA), adminA, reason) },
		"enable self":      func(e *env) error { return e.svc.EnableUser(e.ctx, actor(adminA), adminA, reason) },
		"end own sessions": func(e *env) error { return e.svc.RevokeSessions(e.ctx, actor(adminA), adminA, reason) },
		"grow a held role": func(e *env) error {
			_, err := e.svc.AddRoleAccess(e.ctx, actor(adminA), "r-ops-viewer", "a-audit", reason)
			return err
		},
		"shrink a held role": func(e *env) error {
			return e.svc.RemoveRoleAccess(e.ctx, actor(adminA), "r-ops-viewer", "a-monitor", reason)
		},
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			if err := call(e); !errors.Is(err, admin.ErrSelfChange) {
				t.Fatalf("err = %v, want ErrSelfChange", err)
			}
			if e.st.commits != 0 || len(e.sessions.revoked) != 0 {
				t.Fatal("a refused change wrote something")
			}
			wantEvent(t, e.lastChange(), "warn", "denied", "self_change")
		})
	}
}

// Review Focus 3: giving a role to a group you're in is a self-change by
// the side door; so is taking one away.
func TestAddRoleToOwnGroupRefused(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.AddGroupRole(e.ctx, actor(adminA), "g-operations", "r-auditor", reason); !errors.Is(err, admin.ErrSelfChange) {
		t.Fatalf("add to own group: err = %v, want ErrSelfChange", err)
	}
	if err := e.svc.RemoveGroupRole(e.ctx, actor(adminA), "g-operations", "r-ops-viewer", reason); !errors.Is(err, admin.ErrSelfChange) {
		t.Fatalf("remove from own group: err = %v, want ErrSelfChange", err)
	}
	if e.st.commits != 0 {
		t.Fatal("a refused change was committed")
	}
	// adminB isn't in operations: allowed.
	if _, err := e.svc.AddGroupRole(e.ctx, actor(adminB), "g-operations", "r-auditor", reason); err != nil {
		t.Fatalf("another admin: %v", err)
	}
}

// The last active member of iam-admins or super-admins can't be removed,
// disabled, or given an expiry (TRD §7.2).
func TestLastAdminProtected(t *testing.T) {
	e := newEnv(t)
	// Two iam admins: one may go.
	if err := e.svc.RemoveMember(e.ctx, actor(adminA), "g-iam-admins", adminB, reason); err != nil {
		t.Fatalf("remove one of two iam admins: %v", err)
	}
	e.logs.Reset()
	if err := e.svc.RemoveMember(e.ctx, actor(rootR), "g-iam-admins", adminA, reason); !errors.Is(err, admin.ErrLastAdmin) {
		t.Fatalf("remove the last iam admin: err = %v, want ErrLastAdmin", err)
	}
	wantEvent(t, e.lastChange(), "warn", "denied", "last_admin")
	if err := e.svc.DisableUser(e.ctx, actor(adminB), adminA, reason); !errors.Is(err, admin.ErrLastAdmin) {
		t.Fatalf("disable the last iam admin: err = %v, want ErrLastAdmin", err)
	}
	if len(e.sessions.revoked) != 0 {
		t.Fatal("sessions ended before the last-admin check")
	}
	if err := e.svc.DisableUser(e.ctx, actor(adminA), rootR, reason); !errors.Is(err, admin.ErrLastAdmin) {
		t.Fatalf("disable the only super admin: err = %v, want ErrLastAdmin", err)
	}
	soon := time.Now().Add(24 * time.Hour)
	if _, err := e.svc.AddMember(e.ctx, actor(adminA), "g-super-admins", rootR, &soon, reason); !errors.Is(err, admin.ErrLastAdmin) {
		t.Fatalf("an expiry on the only super admin: err = %v, want ErrLastAdmin", err)
	}
	// A disabled member doesn't count as active.
	s := e.st.snapshot()
	if s.users[adminA] != "active" || s.members[[2]string{"g-iam-admins", adminA}] != nil {
		t.Fatal("the last admin was changed")
	}
}

// A removal refreshes Redis inside its transaction, before the commit. If
// Redis fails, nothing is committed and the caller gets ErrUnavailable
// (503): the cache never holds access the database has taken away.
func TestRemovalRedisFailureRollsBack(t *testing.T) {
	e := newEnv(t)
	e.cache.err = errors.New("redis down")
	err := e.svc.RemoveMember(e.ctx, actor(adminB), "g-operations", adminA, reason)
	if !errors.Is(err, admin.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	s := e.st.snapshot()
	if _, ok := s.members[[2]string{"g-operations", adminA}]; !ok || e.st.commits != 0 || len(s.audit) != 0 {
		t.Fatal("the removal was committed although Redis wasn't updated")
	}
	if len(e.cache.locked) != 1 || e.cache.locked[0][0] != adminA {
		t.Fatalf("locked %v, want the affected user locked first", e.cache.locked)
	}
	wantEvent(t, e.lastChange(), "error", "failure", "session_store_error")
	if c := e.events("iam.cache"); len(c) != 1 || c[0]["level"] != "error" || c[0]["reason"] != "refresh_failed" {
		t.Fatalf("iam.cache events = %v, want one refresh_failed", c)
	}
}

// An addition commits first, then refreshes Redis. If Redis fails, the
// change stands, the result says the cache is stale, and iam.cache logs
// stale_grant: the user gets the access at their next login.
func TestAdditionRedisFailureMarksStale(t *testing.T) {
	e := newEnv(t)
	e.cache.err = errors.New("redis down")
	res, err := e.svc.AddMember(e.ctx, actor(adminA), "g-auditors", userU, nil, reason)
	if err != nil || !res.CacheStale {
		t.Fatalf("AddMember = %+v, %v; want CacheStale and no error", res, err)
	}
	s := e.st.snapshot()
	if _, ok := s.members[[2]string{"g-auditors", userU}]; !ok || len(s.audit) != 1 {
		t.Fatal("the addition wasn't committed with its audit row")
	}
	ev := e.lastChange()
	wantEvent(t, ev, "info", "success", "")
	if c := e.events("iam.cache"); len(c) != 1 || c[0]["level"] != "error" || c[0]["outcome"] != "failure" || c[0]["reason"] != "stale_grant" {
		t.Fatalf("iam.cache events = %v, want one stale_grant", c)
	}

	// With Redis back, the next addition refreshes the affected users.
	e.cache.err = nil
	if res, err := e.svc.AddGroupRole(e.ctx, actor(adminA), "g-auditors", "r-ops-viewer", reason); err != nil || res.CacheStale {
		t.Fatalf("AddGroupRole = %+v, %v", res, err)
	}
	if got := e.cache.refreshed[len(e.cache.refreshed)-1]; len(got) != 1 || got[0] != userU {
		t.Fatalf("refreshed %v, want the auditors' members", got)
	}
}

// Disabling ends the sessions first (Redis), then marks the user disabled
// and stamps their token history, with one audit row.
func TestDisableOrder(t *testing.T) {
	e := newEnv(t)
	e.sessions.err = errors.New("redis down")
	if err := e.svc.DisableUser(e.ctx, actor(adminA), userU, reason); !errors.Is(err, admin.ErrUnavailable) {
		t.Fatalf("Redis down: err = %v, want ErrUnavailable", err)
	}
	if e.st.snapshot().users[userU] != "active" {
		t.Fatal("disabled although the sessions weren't ended")
	}
	e.sessions.err = nil
	if err := e.svc.DisableUser(e.ctx, actor(adminA), userU, reason); err != nil {
		t.Fatal(err)
	}
	s := e.st.snapshot()
	if s.users[userU] != "disabled" || s.history[userU] != 0 || len(e.sessions.revoked) != 1 {
		t.Fatalf("status %s, open history %d, revoked %v", s.users[userU], s.history[userU], e.sessions.revoked)
	}
	if a := s.audit[len(s.audit)-1]; a.Action != "user.disabled" || a.TargetID != userU || a.Reason != reason {
		t.Fatalf("audit = %+v", a)
	}
}

// Ending a user's sessions also drops their access set, under their lock:
// with no session, Refresh no longer rebuilds the set, so a later removal
// would leave it holding access the database took away. If the set can't
// be dropped, nothing is written (the sessions are already gone).
func TestEndingSessionsDropsAccessSet(t *testing.T) {
	for _, tc := range []struct {
		name   string
		call   func(e *env) error
		action string
	}{
		{"disable", func(e *env) error { return e.svc.DisableUser(e.ctx, actor(adminA), userU, reason) }, "user.disabled"},
		{"revoke sessions", func(e *env) error { return e.svc.RevokeSessions(e.ctx, actor(adminA), userU, reason) }, "session.revoked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.cache.dropErr = errors.New("redis down")
			if err := tc.call(e); !errors.Is(err, admin.ErrUnavailable) {
				t.Fatalf("drop fails: err = %v, want ErrUnavailable", err)
			}
			if s := e.st.snapshot(); e.st.commits != 0 || len(s.audit) != 0 || s.history[userU] != 3 {
				t.Fatalf("drop failed but %d commits, %d audit rows, history %d", e.st.commits, len(s.audit), s.history[userU])
			}
			e.cache.dropErr, e.cache.order = nil, nil
			if err := tc.call(e); err != nil {
				t.Fatal(err)
			}
			if want := []string{"lock", "revoke", "drop"}; !slices.Equal(e.cache.order, want) {
				t.Fatalf("order = %v, want %v", e.cache.order, want)
			}
			if len(e.cache.dropped) != 1 || !slices.Equal(e.cache.dropped[0], []string{userU}) {
				t.Fatalf("dropped = %v", e.cache.dropped)
			}
			a := e.st.snapshot().audit
			if len(a) != 1 || a[0].Action != tc.action {
				t.Fatalf("audit = %+v", a)
			}
			// The fake ends 2 sessions.
			if tc.action == "session.revoked" && a[0].After["sessions_ended"] != 2 {
				t.Fatalf("session.revoked after = %v, want sessions_ended 2", a[0].After)
			}
		})
	}
}

// Each refusal has its reason on iam.change, and a successful change says
// what changed and flags privileged grants; the reason text is never
// logged.
func TestChangeEvents(t *testing.T) {
	cases := []struct {
		name                   string
		call                   func(e *env) error
		level, outcome, reason string
		want                   error
	}{
		{"unknown group", func(e *env) error { return e.svc.RemoveMember(e.ctx, actor(adminA), "g-nope", userU, reason) }, "warn", "denied", "not_found", admin.ErrNotFound},
		{"not a member", func(e *env) error { return e.svc.RemoveMember(e.ctx, actor(adminA), "g-auditors", userU, reason) }, "warn", "denied", "not_found", admin.ErrNotFound},
		{"duplicate group", func(e *env) error {
			_, err := e.svc.CreateGroup(e.ctx, actor(adminA), store.Group{Code: "operations", Name: "Ops"}, reason)
			return err
		}, "warn", "denied", "conflict", admin.ErrConflict},
		{"bad group code", func(e *env) error {
			_, err := e.svc.CreateGroup(e.ctx, actor(adminA), store.Group{Code: "Bad Code", Name: "x"}, reason)
			return err
		}, "warn", "denied", "invalid_input", admin.ErrInvalid},
		{"retired entry", func(e *env) error {
			_, err := e.svc.AddRoleAccess(e.ctx, actor(adminB), "r-auditor", "a-gone", reason)
			return err
		}, "warn", "denied", "invalid_input", admin.ErrInvalid},
		{"super-admin's grants", func(e *env) error {
			return e.svc.RemoveRoleAccess(e.ctx, actor(adminA), "r-super-admin", "a-monitor", reason)
		}, "warn", "denied", "invalid_input", admin.ErrInvalid},
		{"expiry in the past", func(e *env) error {
			past := time.Now().Add(-time.Minute)
			_, err := e.svc.AddMember(e.ctx, actor(adminA), "g-auditors", userU, &past, reason)
			return err
		}, "warn", "denied", "invalid_input", admin.ErrInvalid},
		{"expiry past 90 days", func(e *env) error {
			far := time.Now().Add(91 * 24 * time.Hour)
			_, err := e.svc.AddMember(e.ctx, actor(adminA), "g-auditors", userU, &far, reason)
			return err
		}, "warn", "denied", "invalid_input", admin.ErrInvalid},
		{"pg down", func(e *env) error {
			e.st.failOn = "PutMember"
			_, err := e.svc.AddMember(e.ctx, actor(adminA), "g-auditors", userU, nil, reason)
			return err
		}, "error", "failure", "pg_error", errPG},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			if err := c.call(e); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			wantEvent(t, e.lastChange(), c.level, c.outcome, c.reason)
			if e.st.commits != 0 {
				t.Fatal("committed")
			}
		})
	}

	e := newEnv(t)
	if _, err := e.svc.AddMember(e.ctx, actor(adminA), "g-iam-admins", userU, nil, reason); err != nil {
		t.Fatal(err)
	}
	ev := e.lastChange()
	wantEvent(t, ev, "info", "success", "")
	if ev["action"] != "group.member_added" || ev["target_type"] != "user" || ev["target_id"] != userU || ev["actor"] != adminA || ev["privileged"] != true {
		t.Fatalf("success event = %v", ev)
	}
	if strings.Contains(e.logs.String(), "IAM-42") {
		t.Fatal("the reason is in the log")
	}
}
