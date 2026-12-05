//go:build integration

package store_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/catalog"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/testutil/pgtest"
)

type env struct {
	t    *testing.T
	ctx  context.Context
	pool *pgxpool.Pool
	s    *store.Store
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := pgtest.New(t)
	return &env{t: t, ctx: context.Background(), pool: pool, s: store.New(pool, audit.NewWriter())}
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *env) sync(entries []catalog.Entry) store.SyncResult {
	e.t.Helper()
	r, err := e.s.SyncCatalog(e.ctx, entries)
	if err != nil {
		e.t.Fatalf("sync: %v", err)
	}
	return r
}

func (e *env) held(role, code string) bool {
	return e.count(`SELECT count(*) FROM iam.role_access ra JOIN iam.roles r ON r.id = ra.role_id
		JOIN iam.access a ON a.id = ra.access_id WHERE r.code = $1 AND a.code = $2`, role, code) == 1
}

func stored(entries []catalog.Entry) []catalog.Entry {
	var out []catalog.Entry
	for _, e := range entries {
		if e.Stored() {
			out = append(out, e)
		}
	}
	return out
}

func without(entries []catalog.Entry, code string) []catalog.Entry {
	return slices.DeleteFunc(slices.Clone(entries), func(e catalog.Entry) bool { return e.Code == code })
}

func TestSyncCatalog(t *testing.T) {
	e := newEnv(t)
	all := catalog.All()

	first := e.sync(all)
	if len(first.Added) != len(stored(all)) {
		t.Fatalf("first sync added %d, want %d stored entries", len(first.Added), len(stored(all)))
	}
	if n := e.count(`SELECT count(*) FROM iam.access`); n != len(stored(all)) {
		t.Fatalf("iam.access rows %d, want %d (public and proxied entries aren't stored)", n, len(stored(all)))
	}
	if !e.held("customer", "ledger.my_account.read") || !e.held("ops-viewer", "page.monitor") || e.held("customer", "page.monitor") {
		t.Fatal("first sync didn't grant each entry's Roles exactly")
	}
	if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE action = 'catalog.synced' AND actor_kind = 'system'`); n != 1 {
		t.Fatalf("catalog.synced rows after the first sync: %d, want 1", n)
	}

	if again := e.sync(all); !again.Empty() {
		t.Fatalf("second sync changed something: %+v", again)
	}
	if n := e.count(`SELECT count(*) FROM iam.audit_log`); n != 1 {
		t.Fatalf("a no-op sync wrote an audit row (%d rows)", n)
	}

	const code = "ledger.my_transactions.get" // no page needs it, so it can go
	retired := e.sync(without(all, code))
	if !slices.Equal(retired.Retired, []string{code}) || e.count(`SELECT count(*) FROM iam.access WHERE code = $1 AND retired_at IS NOT NULL`, code) != 1 {
		t.Fatalf("removing %s: %+v", code, retired)
	}

	// An admin revokes the grant while it's retired; restoring the entry
	// must not grant its Roles again.
	e.exec(`DELETE FROM iam.role_access WHERE role_id = (SELECT id FROM iam.roles WHERE code = 'customer')
		AND access_id = (SELECT id FROM iam.access WHERE code = $1)`, code)
	revived := e.sync(all)
	if !slices.Equal(revived.Revived, []string{code}) || e.count(`SELECT count(*) FROM iam.access WHERE code = $1 AND retired_at IS NULL`, code) != 1 {
		t.Fatalf("restoring %s: %+v", code, revived)
	}
	if e.held("customer", code) {
		t.Fatal("restoring an entry granted its Roles again")
	}
	if n := e.count(`SELECT count(*) FROM iam.audit_log WHERE action = 'catalog.synced'`); n != 3 {
		t.Fatalf("catalog.synced rows: %d, want 3 (first, retire, revive)", n)
	}
	if _, err := audit.Verify(e.ctx, e.pool, 0); err != nil {
		t.Fatalf("audit chain: %v", err)
	}
}

func TestSyncGrantsSuperAdminEverything(t *testing.T) {
	e := newEnv(t)
	all := catalog.All()
	e.sync(all)
	superMissing := `SELECT count(*) FROM iam.access a WHERE a.retired_at IS NULL AND NOT EXISTS (
		SELECT 1 FROM iam.role_access ra JOIN iam.roles r ON r.id = ra.role_id WHERE r.code = 'super-admin' AND ra.access_id = a.id)`
	if n := e.count(superMissing); n != 0 {
		t.Fatalf("super-admin lacks %d entries after the first sync", n)
	}

	extra := catalog.Entry{Code: "ledger.test_new.read", Kind: catalog.API, Service: "ledger-api", Method: "GET", Path: "/api/v1/ledger/test-new"}
	r := e.sync(append(all, extra))
	if !slices.Equal(r.Added, []string{extra.Code}) || !e.held("super-admin", extra.Code) || e.held("customer", extra.Code) {
		t.Fatalf("a new entry with no Roles: %+v; super-admin must hold it, customer must not", r)
	}

	// A super-admin grant removed by hand comes back on the next sync.
	e.exec(`DELETE FROM iam.role_access WHERE role_id = (SELECT id FROM iam.roles WHERE code = 'super-admin')
		AND access_id = (SELECT id FROM iam.access WHERE code = 'page.monitor')`)
	r = e.sync(append(all, extra))
	if !slices.Equal(r.Regranted, []string{"page.monitor"}) || e.count(superMissing) != 0 {
		t.Fatalf("super-admin's missing grant: %+v", r)
	}
}

func TestSyncUpdatesChangedEntry(t *testing.T) {
	e := newEnv(t)
	all := catalog.All()
	e.sync(all)
	changed := slices.Clone(all)
	for i := range changed {
		if changed[i].Code == "page.profile" {
			changed[i].Description = "Your profile"
		}
	}
	r := e.sync(changed)
	if !slices.Equal(r.Updated, []string{"page.profile"}) || len(r.Added)+len(r.Retired)+len(r.Revived) != 0 {
		t.Fatalf("description change: %+v", r)
	}
	if n := e.count(`SELECT count(*) FROM iam.access WHERE code = 'page.profile' AND description = 'Your profile'`); n != 1 {
		t.Fatal("the description wasn't updated")
	}
}

func TestCatalogDiffWritesNothing(t *testing.T) {
	e := newEnv(t)
	all := catalog.All()
	d, err := e.s.CatalogDiff(e.ctx, all)
	if err != nil || len(d.Added) != len(stored(all)) {
		t.Fatalf("diff on an empty catalog = %+v, %v", d, err)
	}
	if n := e.count(`SELECT count(*) FROM iam.access`) + e.count(`SELECT count(*) FROM iam.audit_log`); n != 0 {
		t.Fatalf("CatalogDiff wrote %d rows", n)
	}
	e.sync(all)
	if d, err := e.s.CatalogDiff(e.ctx, all); err != nil || !d.Empty() {
		t.Fatalf("diff after a sync = %+v, %v", d, err)
	}
	if d, _ := e.s.CatalogDiff(e.ctx, without(all, "page.profile")); !slices.Equal(d.Retired, []string{"page.profile"}) {
		t.Fatalf("diff with an entry removed = %+v", d)
	}
}

// Two replicas starting at once: one inserts, the other finds nothing to do.
func TestConcurrentSyncs(t *testing.T) {
	e := newEnv(t)
	all := catalog.All()
	var wg sync.WaitGroup
	results := make([]store.SyncResult, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = e.s.SyncCatalog(e.ctx, all)
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("errors: %v, %v", errs[0], errs[1])
	}
	if len(results[0].Added)+len(results[1].Added) != len(stored(all)) || (!results[0].Empty() && !results[1].Empty()) {
		t.Fatalf("one sync should add everything and the other nothing: %d, %d", len(results[0].Added), len(results[1].Added))
	}
}
