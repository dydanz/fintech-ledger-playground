//go:build integration

// Integration tests for migrations/008_iam, 009_iam_seed,
// 010_iam_memberships, 011_iam_audit_anonymous and 012_drop_user_role: the
// IAM schema (spec/2026-12-05 TRD - IAM §4, Development Plan M1.2, M2.4). They run against a throwaway database per test.
package migrations_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"fintech-ledger-playground/internal/testutil/pgtest"
)

type iamDB struct {
	t    *testing.T
	pool *pgxpool.Pool
	ctx  context.Context
}

func newIAMDB(t *testing.T) *iamDB {
	t.Helper()
	return &iamDB{t: t, pool: pgtest.New(t), ctx: context.Background()}
}

func (d *iamDB) scan(sql string, args ...any) string {
	d.t.Helper()
	var s string
	if err := d.pool.QueryRow(d.ctx, sql, args...).Scan(&s); err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

func (d *iamDB) exec(sql string, args ...any) error {
	_, err := d.pool.Exec(d.ctx, sql, args...)
	return err
}

func (d *iamDB) mustExec(sql string, args ...any) {
	d.t.Helper()
	if err := d.exec(sql, args...); err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
}

func (d *iamDB) count(sql string, args ...any) int {
	d.t.Helper()
	var n int
	if err := d.pool.QueryRow(d.ctx, sql, args...).Scan(&n); err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (d *iamDB) user(email string) string {
	d.t.Helper()
	return d.scan(`INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`, email)
}

func (d *iamDB) groupID(code string) string {
	d.t.Helper()
	return d.scan(`SELECT id FROM iam.groups WHERE code = $1`, code)
}

func (d *iamDB) roleID(code string) string {
	d.t.Helper()
	return d.scan(`SELECT id FROM iam.roles WHERE code = $1`, code)
}

func (d *iamDB) groupsOf(userID string) []string {
	d.t.Helper()
	rows, err := d.pool.Query(d.ctx, `SELECT g.code FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id
		WHERE ug.user_id = $1 ORDER BY g.code`, userID)
	if err != nil {
		d.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			d.t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func TestIAMTablesAndConstraints(t *testing.T) {
	d := newIAMDB(t)

	wantErr(t, "group code with a space", d.exec(`INSERT INTO iam.groups (code, name, created_by) VALUES ('Bad Code', 'x', 'test')`), "groups_code_format")
	wantErr(t, "role code with a capital", d.exec(`INSERT INTO iam.roles (code, name, created_by) VALUES ('Admin', 'x', 'test')`), "roles_code_format")
	wantErr(t, "access code without a dot", d.exec(`INSERT INTO iam.access (code, kind, service, path) VALUES ('nodot', 'page', 'web', '/x')`), "access_code_format")
	wantErr(t, "access kind", d.exec(`INSERT INTO iam.access (code, kind, service, path) VALUES ('a.b', 'menu', 'web', '/x')`), "access_kind_valid")
	wantErr(t, "api entry without a method", d.exec(`INSERT INTO iam.access (code, kind, service, path) VALUES ('a.b', 'api', 'svc', '/x')`), "access_method_for_api")

	acc := d.scan(`INSERT INTO iam.access (code, kind, service, method, path) VALUES ('test.thing.read', 'api', 'svc', 'GET', '/thing') RETURNING id`)
	wantErr(t, "same route twice", d.exec(`INSERT INTO iam.access (code, kind, service, method, path) VALUES ('test.thing.again', 'api', 'svc', 'GET', '/thing')`), "access_route_key")

	role := d.roleID("customer")
	d.mustExec(`INSERT INTO iam.role_access (role_id, access_id, granted_by) VALUES ($1, $2, 'test')`, role, acc)
	wantErr(t, "duplicate role_access", d.exec(`INSERT INTO iam.role_access (role_id, access_id, granted_by) VALUES ($1, $2, 'test')`, role, acc), "role_access_pkey")

	u := d.user("member@example.com")
	g := d.scan(`INSERT INTO iam.groups (code, name, created_by) VALUES ('temp-group', 'Temp', 'test') RETURNING id`)
	d.mustExec(`INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason) VALUES ($1, $2, 'test', 'membership for the test')`, u, g)
	wantErr(t, "delete a group with members", d.exec(`DELETE FROM iam.groups WHERE id = $1`, g), "foreign key")
	wantErr(t, "delete a user with memberships", d.exec(`DELETE FROM users WHERE id = $1`, u), "foreign key")

	if s := d.scan(`SELECT status FROM users WHERE id = $1`, u); s != "active" {
		t.Fatalf("users.status defaults to %q, want active", s)
	}
	wantErr(t, "users.status gone", d.exec(`UPDATE users SET status = 'gone' WHERE id = $1`, u), "users_status_valid")
	wantErr(t, "disabled without disabled_at", d.exec(`UPDATE users SET status = 'disabled' WHERE id = $1`, u), "users_disabled_at")
	d.mustExec(`UPDATE users SET status = 'disabled', disabled_at = now() WHERE id = $1`, u)
	wantErr(t, "membership reason too short", d.exec(`INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason) VALUES ($1, $2, 'test', 'short')`,
		d.user("other@example.com"), g), "user_groups_reason_len")
}

func TestAuditLogAppendOnly(t *testing.T) {
	d := newIAMDB(t)
	d.mustExec(`INSERT INTO iam.audit_log (occurred_at, actor_kind, action, target_type, target_id, prev_hash, hash)
		VALUES (now(), 'system', 'test.event', 'test', 'x', repeat('0', 64), repeat('a', 64))`)

	wantErr(t, "UPDATE", d.exec(`UPDATE iam.audit_log SET action = 'other'`), "audit_log is append-only")
	wantErr(t, "DELETE", d.exec(`DELETE FROM iam.audit_log`), "audit_log is append-only")
	wantErr(t, "TRUNCATE", d.exec(`TRUNCATE iam.audit_log`), "audit_log is append-only")
	wantErr(t, "malformed hash", d.exec(`INSERT INTO iam.audit_log (occurred_at, actor_kind, action, target_type, target_id, prev_hash, hash)
		VALUES (now(), 'system', 'test.event', 'test', 'x', repeat('0', 64), 'nothex')`), "audit_log_hash_format")
	wantErr(t, "unknown actor kind", d.exec(`INSERT INTO iam.audit_log (occurred_at, actor_kind, action, target_type, target_id, prev_hash, hash)
		VALUES (now(), 'robot', 'test.event', 'test', 'x', repeat('0', 64), repeat('b', 64))`), "audit_log_actor_kind_valid")
	wantErr(t, "user actor without a user id", d.exec(`INSERT INTO iam.audit_log (occurred_at, actor_kind, action, target_type, target_id, prev_hash, hash)
		VALUES (now(), 'user', 'test.event', 'test', 'x', repeat('0', 64), repeat('c', 64))`), "audit_log_actor_user")
	if n := d.count(`SELECT count(*) FROM iam.audit_log`); n != 1 {
		t.Fatalf("audit_log rows: %d, want 1", n)
	}
}

// 011: a failed login is recorded before anyone is authenticated, so its
// actor is anonymous: no user id (TRD §8).
func TestAuditLogAnonymousActor(t *testing.T) {
	d := newIAMDB(t)
	d.mustExec(`INSERT INTO iam.audit_log (occurred_at, actor_kind, action, target_type, target_id, prev_hash, hash)
		VALUES (now(), 'anonymous', 'auth.login_failed', 'user', 'x', repeat('0', 64), repeat('a', 64))`)
	u := d.user("anon@example.com")
	wantErr(t, "anonymous actor with a user id", d.exec(`INSERT INTO iam.audit_log (occurred_at, actor_user_id, actor_kind, action,
		target_type, target_id, prev_hash, hash) VALUES (now(), $1, 'anonymous', 'auth.login_failed', 'user', 'x', repeat('a', 64), repeat('b', 64))`, u),
		"audit_log_actor_user")
	wantErr(t, "unknown actor kind", d.exec(`INSERT INTO iam.audit_log (occurred_at, actor_kind, action, target_type, target_id, prev_hash, hash)
		VALUES (now(), 'robot', 'test.event', 'test', 'x', repeat('a', 64), repeat('c', 64))`), "audit_log_actor_kind_valid")
}

func TestSeedAndMembershipMigration(t *testing.T) {
	d := newIAMDB(t)

	// The seed (009).
	wantGroups := map[string][]string{
		"customers":    {"customer"},
		"operations":   {"customer", "ops-viewer"},
		"auditors":     {"auditor", "customer"},
		"iam-admins":   {"customer", "iam-admin"},
		"super-admins": {"super-admin"},
	}
	for g, roles := range wantGroups {
		got := d.scan(`SELECT coalesce(string_agg(r.code, ',' ORDER BY r.code), '') FROM iam.group_roles gr
			JOIN iam.roles r ON r.id = gr.role_id WHERE gr.group_id = $1`, d.groupID(g))
		if want := joinComma(roles); got != want {
			t.Errorf("group %s roles = %q, want %q", g, got, want)
		}
	}
	if got := d.scan(`SELECT string_agg(code, ',' ORDER BY code) FROM iam.roles WHERE privileged`); got != "iam-admin,super-admin" {
		t.Errorf("privileged roles = %q, want iam-admin,super-admin", got)
	}

	// The membership migration (010), replayed over users with each role:
	// users.role comes back first (012 down).
	pgtest.ExecMigration(t, d.pool, "012_drop_user_role.down.sql")
	pgtest.ExecMigration(t, d.pool, "010_iam_memberships.down.sql")
	a := d.user("a@example.com")
	b := d.user("b@example.com")
	d.mustExec(`UPDATE users SET role = 'ops' WHERE id = $1`, b)
	pgtest.ExecMigration(t, d.pool, "010_iam_memberships.up.sql")

	if got := joinComma(d.groupsOf(a)); got != "customers" {
		t.Errorf("user a groups = %q, want customers", got)
	}
	if got := joinComma(d.groupsOf(b)); got != "customers,operations" {
		t.Errorf("user b (ops) groups = %q, want customers,operations", got)
	}
	if n := d.count(`SELECT count(*) FROM iam.user_groups WHERE granted_by <> 'migration' OR reason <> 'migrated from users.role'`); n != 0 {
		t.Errorf("%d memberships without the migration's granted_by/reason", n)
	}
}

// 012: users.role is gone; membership in operations replaced it. Down puts
// it back, 'ops' for the members of operations.
func TestDropUserRoleMigration(t *testing.T) {
	d := newIAMDB(t)
	if n := d.count(`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'users'
		AND column_name = 'role'`); n != 0 {
		t.Fatal("users.role still exists after 012")
	}
	if n := d.count(`SELECT count(*) FROM information_schema.tables WHERE table_name = 'user_role_changes'`); n != 1 {
		t.Fatal("user_role_changes is gone: it stays, frozen")
	}
	a := d.user("plain@example.com")
	b := d.user("ops@example.com")
	d.mustExec(`INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason) VALUES ($1, $2, 'test', 'operations for the test')`,
		b, d.groupID("operations"))

	pgtest.ExecMigration(t, d.pool, "012_drop_user_role.down.sql")
	if r := d.scan(`SELECT role FROM users WHERE id = $1`, a); r != "user" {
		t.Errorf("plain user's role after 012 down = %q, want user", r)
	}
	if r := d.scan(`SELECT role FROM users WHERE id = $1`, b); r != "ops" {
		t.Errorf("operations member's role after 012 down = %q, want ops", r)
	}
	wantErr(t, "role after 012 down", d.exec(`UPDATE users SET role = 'admin' WHERE id = $1`, a), "users_role_valid")
}

func TestIAMDownMigrations(t *testing.T) {
	d := newIAMDB(t)
	for _, m := range []string{"012_drop_user_role.down.sql", "011_iam_audit_anonymous.down.sql", "010_iam_memberships.down.sql", "009_iam_seed.down.sql", "008_iam.down.sql"} {
		pgtest.ExecMigration(t, d.pool, m)
	}
	if n := d.count(`SELECT count(*) FROM information_schema.schemata WHERE schema_name = 'iam'`); n != 0 {
		t.Fatal("schema iam still exists after the down migrations")
	}
	if n := d.count(`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'users'
		AND column_name IN ('status', 'disabled_at', 'password_changed_at')`); n != 0 {
		t.Fatalf("users still has %d of the IAM columns", n)
	}
}

func joinComma(s []string) string {
	out := ""
	for i, v := range s {
		if i > 0 {
			out += ","
		}
		out += v
	}
	return out
}
