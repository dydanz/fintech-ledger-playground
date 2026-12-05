//go:build integration

package store_test

import (
	"slices"
	"testing"

	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/iam/store"
)

// M2.1: effective access (TRD §4.3) and the queries that find the users a
// change affects (§6.4), against the seed and the synced catalog.

// codesFor lists the catalog's stored codes that the given roles are granted
// when first synced.
func codesFor(roles ...string) []string {
	var out []string
	for _, e := range catalog.All() {
		if !e.Stored() {
			continue
		}
		for _, r := range e.Roles {
			if slices.Contains(roles, r) {
				out = append(out, e.Code)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}

func (e *env) join(userID, group string) {
	e.t.Helper()
	e.exec(`INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason)
		SELECT $1, id, 'test', 'membership for the test' FROM iam.groups WHERE code = $2`, userID, group)
}

func (e *env) effective(userID string) []string {
	e.t.Helper()
	codes, err := store.EffectiveAccess(e.ctx, e.pool, userID)
	if err != nil {
		e.t.Fatal(err)
	}
	return codes
}

func (e *env) id(sql string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.pool.QueryRow(e.ctx, sql, args...).Scan(&s); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

func TestEffectiveAccessFromSeed(t *testing.T) {
	e := newEnv(t)
	e.sync(catalog.All())
	u := e.register("ops@example.com") // joins customers
	e.join(u.ID, "operations")

	want := codesFor("customer", "ops-viewer")
	if got := e.effective(u.ID); !slices.Equal(got, want) {
		t.Fatalf("operations member holds\n%v\nwant\n%v", got, want)
	}

	// An expired membership takes its group's codes with it.
	e.exec(`UPDATE iam.user_groups SET expires_at = now() - interval '1 second'
		WHERE user_id = $1 AND group_id = (SELECT id FROM iam.groups WHERE code = 'operations')`, u.ID)
	if got, want := e.effective(u.ID), codesFor("customer"); !slices.Equal(got, want) {
		t.Fatalf("after the operations membership expired: %v, want %v", got, want)
	}

	// A retired entry is no one's.
	e.exec(`UPDATE iam.access SET retired_at = now() WHERE code = 'iam.profile.read'`)
	if slices.Contains(e.effective(u.ID), "iam.profile.read") {
		t.Fatal("a retired entry is still held")
	}

	// A disabled user holds nothing.
	e.exec(`UPDATE users SET status = 'disabled', disabled_at = now() WHERE id = $1`, u.ID)
	if got := e.effective(u.ID); len(got) != 0 {
		t.Fatalf("disabled user holds %v", got)
	}
}

func TestSuperAdminHoldsEveryLiveEntry(t *testing.T) {
	e := newEnv(t)
	e.sync(catalog.All())
	u := e.register("root@example.com")
	e.join(u.ID, "super-admins")
	if got, want := len(e.effective(u.ID)), e.count(`SELECT count(*) FROM iam.access WHERE retired_at IS NULL`); got != want {
		t.Fatalf("super admin holds %d codes, want all %d", got, want)
	}
}

func TestAffectedUsers(t *testing.T) {
	e := newEnv(t)
	e.sync(catalog.All())
	a := e.register("a@example.com")
	b := e.register("b@example.com")
	e.join(b.ID, "operations")
	opsGroup := e.id(`SELECT id::text FROM iam.groups WHERE code = 'operations'`)
	customersGroup := e.id(`SELECT id::text FROM iam.groups WHERE code = 'customers'`)

	members, err := store.MembersOfGroups(e.ctx, e.pool, []string{opsGroup})
	if err != nil || !slices.Equal(members, []string{b.ID}) {
		t.Fatalf("MembersOfGroups(operations) = %v %v, want [b]", members, err)
	}
	members, _ = store.MembersOfGroups(e.ctx, e.pool, []string{opsGroup, customersGroup})
	if want := sorted(a.ID, b.ID); !slices.Equal(members, want) {
		t.Fatalf("MembersOfGroups(both) = %v, want %v", members, want)
	}

	groups, err := store.GroupsWithRole(e.ctx, e.pool, e.id(`SELECT id::text FROM iam.roles WHERE code = 'ops-viewer'`))
	if err != nil || !slices.Equal(groups, []string{opsGroup}) {
		t.Fatalf("GroupsWithRole(ops-viewer) = %v %v, want [operations]", groups, err)
	}

	holders, err := store.HoldersOfAccess(e.ctx, e.pool, e.id(`SELECT id::text FROM iam.access WHERE code = 'console.ops.monitor.read'`))
	if err != nil || !slices.Equal(holders, []string{b.ID}) {
		t.Fatalf("HoldersOfAccess(monitor) = %v %v, want [b]", holders, err)
	}
	holders, _ = store.HoldersOfAccess(e.ctx, e.pool, e.id(`SELECT id::text FROM iam.access WHERE code = 'iam.profile.read'`))
	if want := sorted(a.ID, b.ID); !slices.Equal(holders, want) {
		t.Fatalf("HoldersOfAccess(profile) = %v, want %v", holders, want)
	}
}

func sorted(s ...string) []string { slices.Sort(s); return s }
