# IAM (AuthN, AuthZ and Accountability) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

| | |
| :--- | :--- |
| **Status** | Approved 2026-12-05. TRD §11: all recommendations accepted except Q5 (maker-checker), **postponed**; M5 planned 2026-12-08, awaiting approval. A super admin for manual testing is added (M1.2, M1.3, M2.4). Execution: **native**, with a manual gate after every phase. |
| **Date** | 2026-12-05 |
| **Spec** | [TRD: IAM](<2026-12-05 TRD - IAM (AuthN, AuthZ & Accountability).md>), cited `T§n`; [Auth API Reference, now the IAM API Reference](<2026-12-05 IAM API Reference.md>), cited `A§` |
| **Repo** | `github.com/dydanz/fintech-ledger-playground` |

**Goal:** every user-facing API route and console page is allowed by group → role → access entry, sessions last 6 h (30 min idle), and every identity or access change is in a hash-chained audit log.

**Architecture:**
- auth-api becomes **iam-api**, and keeps its port and paths.
- New tables live in schema `iam`, next to the existing `public.users`.
- A shared Gin guard checks each request against Redis in one round trip: the session, the idle key, and the user's access set.
- iam-api is the only writer of the Redis keys and of the audit log.

**Tech Stack:** Go (module `go 1.26.0`, toolchain 1.27.3), Gin via `api.NewBaseEngine`, pgx v5, golang-migrate (`migrations/`, same database as today), go-redis v9 with Lua scripts, Redis 7.4 ACLs. The repo's `internal/token`, `internal/session`, `internal/logger` and `internal/testutil/pgtest` are reused.

Phases M1–M5 follow T§10.
- **One phase = one GitHub issue.**
- **One issue = one or more PRs**, each leaving `main` green.
- **After each phase:** all tests run, a summary, and a stop for your go-ahead.

### Changes to the TRD made while planning

These are applied to the TRD in the same docs PR as this plan.

1. **`users` and `auth_token_history` stay in `public`** (T§3, T§4.2, T§10 M1). Twenty-odd test files and scripts, and the ledger's foreign key (`REFERENCES public.users`), use `public.users`. Moving it buys nothing, and the `iam` tables can reference it where it is.
2. **iam-api is auth-api renamed and extended, on `:8080`** (T§3). The routes and data are the same, so there's no parallel run: `cmd/api` → `cmd/iam-api`, and the compose service `api` → `iam-api`.
3. **`user_role_changes` is kept, frozen, not copied** into `audit_log` (T§10 M1). Its rows would need hashes computed outside Go's canonical form. The audit chain starts instead with one `iam.migrated` row that counts the memberships created.
4. **One access code per route** (T§8). The TRD's table shared codes such as `iam.profile.self` across routes. The catalog has one row per `(service, method, path)`, so each route gets its own code (Task M1.3).
5. **An idle session isn't deleted by the guard** (T§5.2). The other services' Redis user can't delete keys (T§6.4). A session whose idle key has expired is dead, and its 6 h TTL removes it.

---

## Global Constraints

- **Paths and response shapes of `/api/v1/auth/*` and `/api/v1/users/*` don't change**, except `expires_in`: `21600` (T§2 G5).
- **`TokenTTL = 6 * time.Hour`**, a constant, not configuration. **Idle timeout 30 min**, refreshed when under 29 min left. **Lockout:** the 5th failure within 15 min locks the account for 15 min (T§5.2, Q3, Q9).
- **Default deny, fail closed.** No access code means `403`; Redis unreachable means `503 session_store_unavailable`, never `200` (T§6.2).
- **Ordering rules (T§5.3, T§6.4):**
  - Login: audit and history rows are written before the session key exists.
  - Logout, disable and password change: Redis is changed before the database.
  - Removing access: Redis first.
  - Adding access: the database first.
- **Every admin change takes a `reason` of 10–500 characters** (`400 reason_required`). Nobody changes their own access (`403 self_change`). The last active member of `iam-admins`, and of `super-admins`, can't be removed or disabled (`409 last_admin`) (T§7.2).
- **Never log or store** a token, token hash (in `audit_log`), password, password hash or email in `before`/`after` (`.claude/rules/observability-logging.md` §6).
- **Repo conventions:**
  - layering: handlers → service (logs) → repository (no logs);
  - the error envelope `{"error":{"code","message","request_id"}}`;
  - every new log event added to the catalog in `.claude/rules/observability-logging.md`.
- **Workflow:**
  - a branch `<type>/<desc>` and a PR per piece of work, never pushed to `main`, never merged by the agent;
  - every PR has `## Test evidence` with real output, the commit SHA and the environment;
  - tests run in isolated compose projects only;
  - scripts live under `.local/`, never in temp dirs.

## Review Focus

1. **Two admins change the same user at once** (one adds a group, one removes another). Expected: afterwards the user's Redis set equals the database's effective access. Test in **M3.1**: `TestConcurrentChangesLeaveCacheEqualToDatabase`.
2. **A catalog entry is retired while users holding it are logged in.** Expected: their next request to that route is `403`. Test in **M1.3**: `TestSyncRetiredEntryLeavesActiveSessions`.
3. **An admin gives a role to a group they're in** (self-change by the side door). Expected: `403 self_change`. Test in **M3.1**: `TestAddRoleToOwnGroupRefused`.
4. **`expires_at` in the past, or more than 90 days ahead,** on a membership. Expected: `400 invalid_request`. Test in **M3.2**: `TestMembershipExpiryValidated`.
5. **A role change touching a group with 1,000 members**, 200 of them logged in. Expected: it finishes within the 5 s request timeout and rebuilds only the 200 logged-in users' sets. Test in **M3.1**: `TestRoleChangeRefreshesOnlyActiveMembers`.

---

## 1. Phase overview

| Phase | Issue scope | PRs |
| :--- | :--- | :--- |
| **M1** Schema, catalog, audit, AuthN | T§4, T§5, T§7.1, T§7.3 (CLI) | M1.1 rename; M1.2–M1.4 schema, catalog, audit; M1.5 AuthN |
| **M2** Guard | T§6 | M2.1–M2.2 access cache and guard; M2.3 switch the services; M2.4 Redis ACLs, drop `users.role` |
| **M3** Admin and accountability | T§7.2, T§8, T§9 | M3.1–M3.2 admin service and API; M3.3 jobs, events, alerts, docs; M3.4 load |
| **M4** Console screens | T§10 M4 | M4.1 the revamp (Tailwind + shadcn); M4.2 menu, page access, IAM proxy; M4.3–M4.5 users, groups and roles, audit; M4.6 smoke and docs |
| **M5** Maker-checker | Q5 (postponed 2026-12-05, planned 2026-12-08) | M5.1 schema and catalog; M5.2 the service holds privileged grants; M5.3 API; M5.4 expiry job, break-glass CLI, alerts; M5.5 console; M5.6 smoke and docs |

## 2. Working conventions

- **Tests:**
  - unit: `go test -race -count=1 ./...`;
  - integration: `.local/m13/itest.sh` (isolated Postgres and Kafka; add `TEST_REDIS_*` for an isolated Redis);
  - web: `make test-web`;
  - smoke: `make smoke`, `make smoke-console` on a `docker compose -p iam…` stack.
- **New integration tests** carry `//go:build integration` and use `pgtest.New(t)` (one database per test).
- **Mutation checks** listed in a task are run by hand before the PR. Each is listed in the PR evidence with the failure it produced, then reverted.

---

## 3. Phases

### M1: Schema, catalog, audit, AuthN

#### Task M1.1: Rename auth-api to iam-api

**Files:**
- Move: `cmd/api/` → `cmd/iam-api/` (`git mv`)
- Modify: `docker-compose.yml`:
  - service `api` → `iam-api`, `SERVICE_NAME: iam-api`, `CMD: iam-api`;
  - `CONSOLE_AUTH_API_URL: http://iam-api:8080`;
  - every `depends_on: api`.
- Modify: `Makefile` (`grant-role` target runs `iam-api`), `.local/m15/reg.override.yml`, the scripts that grep finds with `grep -rn -e 'compose.*\bapi\b' -e 'http://api:' scripts deploy`
- Modify: `deploy/grafana/dashboards/auth-api.json` queries `service="auth-api"` → `service="iam-api"`; the `app-panic` alert, if it names the service
- Modify: `spec/2026-11-10 Auth API Reference.md`: a top note that the service is now iam-api

**Interfaces:**
- Produces: binary `iam-api`, compose service `iam-api` on `:8080`, log field `service="iam-api"`.

- [ ] **Step 1:** Move and rename as listed. `go build ./...` succeeds.
- [ ] **Step 2:** Run `go test -race -count=1 ./...` and `.local/m13/itest.sh ./internal/...`. Expected: all `ok`, exactly as on `main`.
- [ ] **Step 3:** On a fresh `docker compose -p iamrename` stack, run `make smoke smoke-console check-alerts`. Expected: all pass. The `auth-api.json` panels return data for `service="iam-api"`.
- [ ] **Step 4:** Commit `refactor(iam): auth-api becomes iam-api (same port, routes and data)`.

#### Task M1.2: Schema `iam`

**Files:**
- Create: `migrations/008_iam.up.sql`, `migrations/008_iam.down.sql`:
  - the tables in T§4.2 (without moving `users`) and the `users` columns `status`, `disabled_at`, `password_changed_at`;
  - the append-only trigger on `iam.audit_log`, written like `auth_token_history_guard` but with no permitted `UPDATE`.
- Create: `migrations/009_iam_seed.up.sql`, `.down.sql`:
  - groups `customers`, `operations`, `auditors`, `iam-admins`, `super-admins`;
  - roles `customer`, `ops-viewer`, `auditor`, `iam-admin` (`privileged = true`), `super-admin` (`privileged = true`);
  - `group_roles` as in T§4.4;
  - `created_by`/`granted_by` = `'migration'`.
- Create: `migrations/010_iam_memberships.up.sql`, `.down.sql`: every user → `customers`; `role = 'ops'` → `operations` too; `granted_by = 'migration'`, `reason = 'migrated from users.role'`.
- Test: `migrations/iam_schema_test.go` (`//go:build integration`, same fixture style as `ledger_schema_test.go`)

**Interfaces:**
- Produces: the tables `iam.groups`, `iam.roles`, `iam.access`, `iam.role_access`, `iam.group_roles`, `iam.user_groups` and `iam.audit_log`, with the columns of T§4.2 and T§7.1. Column names are exactly as written there.

- [ ] **Step 1: Write the failing tests:**
  - `TestIAMTablesAndConstraints`: a group code `Bad Code` is refused (check violation); a duplicate `(role_id, access_id)` is refused; deleting a group with members is refused (FK restrict); `users.status` defaults to `active` and rejects `gone`.
  - `TestAuditLogAppendOnly`: `UPDATE`, `DELETE` and `TRUNCATE` on `iam.audit_log` each raise `audit_log is append-only`.
  - `TestSeedAndMembershipMigration`: on a database with users `a` (`role = 'user'`) and `b` (`role = 'ops'`), migrating from 007 to 010 leaves `a` in `customers`, and `b` in `customers` and `operations`; `iam-admin` and `super-admin` have `privileged = true`; `super-admins` has the single role `super-admin`.
  - `TestIAMDownMigrations`: `down` to 007 leaves no `iam` schema and `users` without the new columns.
- [ ] **Step 2:** Run `.local/m13/itest.sh ./migrations/ -run 'IAM|AuditLog|Seed'`. Expected: FAIL (the relations don't exist).
- [ ] **Step 3:** Write the three migrations.
- [ ] **Step 4:** Rerun. Expected: PASS. Also `TestLedger*` and `TestPayout*` in the same package still pass.
- [ ] **Step 5:** Commit `feat(iam): schema iam, seed groups and roles, migrate users.role to memberships`.

#### Task M1.3: Access catalog and sync

**Files:**
- Create: `internal/iam/catalog/catalog.go` (entries), `catalog_test.go`
- Create: `internal/iam/store/catalog.go` (sync), `catalog_integration_test.go`
- Modify: `cmd/iam-api/main.go`: sync at startup (after migrations are ready, before serving); subcommand `sync-catalog --check`

**Interfaces:**
- Produces:
  ```go
  package catalog
  type Kind string
  const (API Kind = "api"; Page Kind = "page"; Public Kind = "public"; Proxied Kind = "proxied")
  type Entry struct {
      Code, Service, Method, Path, Description string
      Kind  Kind
      Needs []string // Page only: the API codes the page calls
      Roles []string // role codes granted this entry when it is first inserted (super-admin is always added; don't list it)
  }
  func All() []Entry
  func Lookup(code string) (Entry, bool)
  func ForService(service string) []Entry
  func Validate(entries []Entry) error

  package store
  type SyncResult struct{ Added, Retired, Revived []string }
  func (s *Store) SyncCatalog(ctx context.Context, entries []catalog.Entry) (SyncResult, error)
  func (s *Store) CatalogDiff(ctx context.Context, entries []catalog.Entry) (SyncResult, error) // --check
  ```
- **Services:** `iam-api`, `ledger-api`, `console` (the console's Go API) and `web` (pages).
- **Code format:** `^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`.
- **Entries.** One per route; `Roles` on the first insert in brackets:
  - `iam-api`:
    - public: `auth.register`, `auth.login`;
    - `iam.session.logout` [customer], `iam.profile.read` [customer], `iam.profile.update` [customer], `iam.password.change` [customer], `iam.me.read` [customer];
    - the admin codes of Task M3.2 [auditor for `GET`s, iam-admin for all].
  - `ledger-api`: `ledger.my_account.read`, `ledger.my_transactions.list`, `ledger.my_transactions.get` [customer]. The `/internal/v1/*` routes aren't in the catalog: they use service tokens (T§2, Q7).
  - `console`:
    - `console.ops.monitor.read`, `console.ops.transactions.list`, `console.ops.transactions.get`, `console.ops.accounts.list`, `console.ops.accounts.get` [ops-viewer];
    - `console.me.open`, `console.me.credit`, `console.me.debit` [customer];
    - every route registered from `authRoutes` and `meRoutes` as `Proxied`: the upstream service checks it.
  - `web`:
    - `page.monitor` `/`, `page.transactions` `/transactions`, `page.transaction` `/transactions/:id`, `page.accounts` `/accounts`, `page.account` `/accounts/:id` [ops-viewer];
    - `page.my_account` `/me`, `page.profile` `/profile` [customer];
    - `/login`, `/register` and `*` as `Public`.
    - Each page's `Needs` lists the console or ledger codes it calls.

- [ ] **Step 1: Write the failing tests:**
  - `TestCatalogValid`: `Validate(All())` returns nil. `Validate` rejects a duplicate code, a duplicate `(service, method, path)`, a malformed code, a page whose `Needs` names a missing or non-API code, and an unknown role in `Roles`.
  - `TestPageNeedsGrantedTogether`: for every page and every role in its `Roles`, each code in `Needs` also lists that role.
  - `TestWebRoutesHavePages`: reads `../../../web/src/App.tsx`, extracts every `path="…"` (and `index` as `/`), and requires a `web` entry with that path, and none extra.
  - `TestSyncGrantsSuperAdminEverything` (integration): after any sync, `super-admin` holds every non-public, non-retired entry; an entry added later is granted to `super-admin` on its first sync, even with empty `Roles`.
  - `TestSyncCatalog` (integration): the first sync inserts every non-public entry and grants `Roles`. A second sync is a no-op (`SyncResult{}`). Removing an entry sets its `retired_at`; restoring it clears `retired_at` without granting `Roles` again. Each sync that changes anything writes one `catalog.synced` audit row with actor `system` and the codes in `after`.
  - `TestSyncRetiredEntryLeavesActiveSessions` (integration, Review Focus 2): a user with an `iam:access` set holding code X; retire X. Afterwards the set lacks X. This uses `access.Refresh` from M2.1, so the test lands with M2.1 and is listed here so it isn't forgotten.
- [ ] **Step 2:** Run the unit tests and the integration tests. Expected: FAIL (the package doesn't exist).
- [ ] **Step 3:** Implement. Sync runs in one transaction under `pg_advisory_xact_lock(0x1A4D0001)` so two starting replicas don't race. It uses `audit.Writer` (M1.4); if M1.4 lands later, M1.3 and M1.4 share a PR.
- [ ] **Step 4:** Rerun. Expected: PASS. Then run `iam-api sync-catalog --check` against the synced test database. Expected: exit 0. After deleting one row's grant by hand, it still exits 0, because grants aren't checked. After removing an entry from code, it exits 1 with `retired: <code>`.
- [ ] **Step 5:** Commit `feat(iam): access catalog in code, synced at startup`.

#### Task M1.4: Audit writer and verifier

**Files:**
- Create: `internal/iam/audit/audit.go`, `audit_test.go`, `audit_integration_test.go`
- Modify: `cmd/iam-api/main.go`: subcommand `verify-audit [--from N]`

**Interfaces:**
- Produces:
  ```go
  package audit
  const ZeroHash = "0000000000000000000000000000000000000000000000000000000000000000"
  type ActorKind string // "user" | "system" | "cli"
  type Event struct {
      ActorUserID          *string
      ActorKind            ActorKind
      ActorIP, UserAgent   string
      RequestID            string
      Action               string
      TargetType, TargetID string
      Before, After        map[string]any
      Reason               string
  }
  type Writer struct{ now func() time.Time }
  func NewWriter() *Writer
  func (w *Writer) Append(ctx context.Context, tx pgx.Tx, e Event) (id int64, err error)
  func Hash(prev string, r Row) string // Row: every column except hash
  type BreakError struct{ ID int64 }
  func Verify(ctx context.Context, db *pgxpool.Pool, fromID int64) (lastID int64, err error) // err is *BreakError on a mismatch
  ```
- **Canonical form:** `json.Marshal` of `Row` (fixed field order; maps sort their keys). `occurred_at` is set by Go, truncated to the microsecond and formatted as UTC RFC 3339 with 6 fractional digits, and inserted explicitly rather than by `now()`. That way the hashed value and the stored value are identical.
- **Lock:** `Append` takes `pg_advisory_xact_lock(0x1A4D0002)`, reads `SELECT hash FROM iam.audit_log ORDER BY id DESC LIMIT 1`, and inserts.
- **Forbidden keys:** `Before` and `After` are rejected (an error, not a silent drop) if they contain the keys `password`, `password_hash`, `token`, `token_hash` or `email`.

- [ ] **Step 1: Write the failing tests:**
  - `TestHashStable`: the same `Row` gives the same hash twice. Changing any one field changes the hash. A golden value pins the format.
  - `TestAppendRejectsSecrets`: `After: {"password_hash": "x"}` returns an error.
  - `TestChainVerifies` (integration): append 3 rows; `Verify(ctx, db, 0)` returns `lastID == 3`, nil.
  - `TestVerifyFindsEditedRow` (integration): append 3 rows; as the test superuser, disable the trigger, change row 2's `reason` and re-enable the trigger. Expected: `Verify` returns `*BreakError{ID: 2}`.
  - `TestConcurrentAppendsNoFork` (integration): 50 goroutines append concurrently, each in its own transaction. Expected: 50 rows, `Verify` passes, and every `prev_hash` equals the previous row's `hash`.
- [ ] **Step 2:** Run the tests. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun. Expected: PASS. **Mutation check:** drop the advisory lock, and `TestConcurrentAppendsNoFork` must fail.
- [ ] **Step 5:** Commit `feat(iam): hash-chained audit log writer and verifier`.

#### Task M1.5: AuthN: 6 h sessions, idle key, lockout, disabled users, audit

**Files:**
- Modify: `internal/service/auth.go`:
  - `TokenTTL = 6 * time.Hour`; add `IdleTimeout = 30 * time.Minute`, `LockoutFailures = 5`, `LockoutWindow = 15 * time.Minute`;
  - login, logout, register and password change write audit events;
  - register joins `customers`.
- Modify: `internal/session/redis.go`: `Create` also sets `session:idle:<hash>` (TTL `IdleTimeout`) in the same Lua call as the index; `Delete` and `RevokeAll` remove the idle keys too.
- Create: `internal/session/lockout.go`
- Modify: `internal/repository/users.go`: select `status`; `Create` takes a `pgx.Tx`; add `Disable`, `Enable` (used in M3).
- Modify: `internal/repository/token_history.go`: `InsertTx(ctx, tx, rec)`.
- Tests: `internal/service/auth_test.go` (new unit cases), `internal/repository/auth_integration_test.go`, `internal/session/redis_integration_test.go`

**Interfaces:**
- Consumes: `audit.Writer.Append` (M1.4).
- Produces:
  ```go
  // service
  type AuditTx interface { InTx(ctx context.Context, fn func(pgx.Tx) error) error }
  func NewAuthService(users UserStore, history TokenHistory, sessions SessionStore, lockout Lockout, tx AuditTx, aw *audit.Writer, bcryptCost int) (*AuthService, error)
  type Lockout interface {
      Locked(ctx context.Context, userID string) (bool, error)
      Fail(ctx context.Context, userID string) (count int, err error) // INCR; PEXPIRE LockoutWindow on the first failure
      Reset(ctx context.Context, userID string) error
  }
  // session
  const IdlePrefix = "session:idle:"
  const LockoutPrefix = "iam:login_fail:"
  ```
- **Behaviour:**
  - A disabled or locked user gets the same `ErrInvalidCredentials` as a wrong password.
  - The bcrypt compare always runs: against the dummy hash for unknown emails, and also for locked or disabled users, so the timing is equal.
  - Audit actions: `auth.login`, `auth.login_failed` (known users only, `after: {"failures": n}`), `auth.locked`, `auth.logout`, `user.registered`, `user.password_changed`.
- **Login transaction:** history row + `auth.login` audit row → commit → `access.Build` (added in M2.1; until then a no-op hook `func(ctx, userID string) error`) → `sessions.Create`. If `Create` fails, the history row is revoked and the login answers `500`, as today.

- [ ] **Step 1: Write the failing tests:**
  - `TestLoginExpiresIn6h`: `expires_in == 21600`; Redis PTTL of the session is within 1 s of 6 h; the idle key's PTTL is within 1 s of 30 min.
  - `TestLockoutAfterFiveFailures`: 5 wrong passwords, then the right one gives `ErrInvalidCredentials`. With the clock 15 min + 1 s later (using `miniredis`'s `FastForward` in the unit test), the right password works. A success resets the counter.
  - `TestDisabledUserSameErrorAsWrongPassword`: same error and the same log `reason` set; the bcrypt compare is called (counted through a fake hasher).
  - `TestLoginWritesAuditBeforeSession` (integration): make `sessions.Create` fail. Expected: one `auth.login` audit row exists, the history row is revoked, and no session key exists.
  - `TestRegisterJoinsCustomers` (integration): after `Register`, the user is in `customers`, and one `user.registered` row exists with no email in `after`.
  - The existing `auth_test.go` and `auth_integration_test.go` keep passing, with `TokenTTL`-dependent expectations updated to 6 h.
- [ ] **Step 2:** Run the tests. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun the unit and integration tests. Expected: PASS. On a `-p iamauthn` stack, `make smoke` passes; `smoke.sh` checks `expires_in`, so update it to `21600` in this task.
- [ ] **Step 5:** Update `spec/2026-11-10 Auth API Reference.md`: 6 h, idle, lockout, disabled. Commit `feat(iam): 6 h sessions with idle timeout, lockout, disabled users, login audit`.

**End of M1:** all tests, a summary on the issue, and a stop for your go-ahead.

### M2: Guard

#### Task M2.1: Effective access and the Redis access set

**Files:**
- Create: `internal/iam/store/access.go`: the effective-access query (T§4.3) and the affected-user queries.
- Create: `internal/iam/access/cache.go`, `cache_integration_test.go`
- Modify: `internal/service/auth.go`: the login hook from M1.5 calls `Build`.

**Interfaces:**
- Produces:
  ```go
  package store
  type Querier interface { Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) }
  func EffectiveAccess(ctx context.Context, q Querier, userID string) ([]string, error)
  func MembersOfGroups(ctx context.Context, q Querier, groupIDs []string) ([]string, error)
  func GroupsWithRole(ctx context.Context, q Querier, roleID string) ([]string, error)
  func HoldersOfAccess(ctx context.Context, q Querier, accessID string) ([]string, error)

  package access
  const KeyPrefix = "iam:access:"
  type Cache struct{ rdb redis.UniversalClient }
  func (c *Cache) Replace(ctx context.Context, userID string, codes []string) error // MULTI: DEL, SADD, PEXPIRE to the PTTL of session:user:<id>
  func (c *Cache) Active(ctx context.Context, userIDs []string) ([]string, error)   // those with EXISTS session:user:<id>
  func (c *Cache) Build(ctx context.Context, q store.Querier, userID string) error  // EffectiveAccess then Replace
  // Refresh: per-user pg_advisory_xact_lock(hashtext('iam:'||id)) inside q's tx, then Build for each active user
  func (c *Cache) Refresh(ctx context.Context, tx pgx.Tx, userIDs []string) error
  ```
- **Empty set:** an empty code list stores the single member `-` so the key exists (an empty set can't exist in Redis). A missing key means "not built", which the guard treats as no access.

- [ ] **Step 1: Write the failing tests (integration):**
  - `TestEffectiveAccessFromSeed`: a user in `operations` holds every `ops-viewer` and `customer` code and no `iam.*` admin code. Once disabled, they hold none. With an expired membership, that group's codes are gone.
  - `TestReplaceTTLFollowsNewestSession`: the set's PTTL equals the PTTL of `session:user:<id>`, within 1 s.
  - `TestRefreshSkipsInactive`: of 3 members, only the 1 with a session gets a key.
  - `TestSyncRetiredEntryLeavesActiveSessions` (from M1.3): sync calls `Refresh(HoldersOfAccess)` for each retired code.
- [ ] **Step 2:** Run the tests. Expected: FAIL.
- [ ] **Step 3:** Implement. Then make login build the set before creating the session.
- [ ] **Step 4:** Rerun. Expected: PASS.
- [ ] **Step 5:** Commit `feat(iam): effective access and the per-user Redis access set`.

#### Task M2.2: The guard

**Files:**
- Create: `internal/iam/guard/guard.go`, `guard.lua` (embedded), `guard_test.go` (miniredis), `guard_integration_test.go` (real Redis, for the Lua script and ACLs)
- Create: `internal/iam/guard/guardtest/walk.go`

**Interfaces:**
- Produces:
  ```go
  package guard
  type Guard struct{ rdb redis.UniversalClient; idle time.Duration }
  func New(rdb redis.UniversalClient) *Guard // idle = service.IdleTimeout
  func (g *Guard) Require(code string) gin.HandlerFunc // panics at registration if catalog.Lookup(code) fails or isn't API
  func Access(c *gin.Context) string                   // the code allowed for this request ("" if none)

  package guardtest
  // WalkRoutes: every route of r whose path starts with prefix must be in catalog.ForService(service).
  // Without a token, each API route answers 401, and each Public route anything but 401 or 403.
  // With a session holding only that route's code, each API route answers anything but 401 or 403.
  // Proxied routes are only checked for a catalog entry: the upstream decides their status.
  // Both directions: a catalog entry for service under prefix with no route also fails.
  func WalkRoutes(t *testing.T, r *gin.Engine, service, prefix string, rdb redis.UniversalClient)
  ```
- **Lua script:**
  - `KEYS[1]` session key, `KEYS[2]` idle key; `ARGV[1]` access prefix, `ARGV[2]` code, `ARGV[3]` idle ms, `ARGV[4]` refresh-below ms (29 min).
  - Returns `{status, user_id}`, where status is `0` no session or no positive TTL, `1` idle expired, `2` not granted, `3` ok.
  - On `3`, it refreshes the idle key if its PTTL is below `ARGV[4]`.
- **Responses:**
  - `0` and `1` → `401 invalid_token`, with `WWW-Authenticate` as today; `iam.authz` `denied`, reason `invalid_or_expired` or `idle_timeout`.
  - `2` → `403 forbidden`; `iam.authz` `denied`, reason `not_granted`, with `access` and `user_id`.
  - A Redis error → `503 session_store_unavailable`; `iam.authz` `failure`, reason `session_store_error`.
  - On `3`, `api.SetUserID`; the access log gets field `access`.
- **Malformed tokens** are refused before Redis (`token.WellFormed`), as today.

- [ ] **Step 1: Write the failing tests:**
  - `TestGuardAllows`, `TestGuardForbidsWithoutCode` (403 and the log line), `TestGuardNoSession401`, `TestGuardIdleExpired401`: after 30 min + 1 s with no request, 401 even though the session has 5 h 29 min left.
  - `TestGuardRefreshesIdleAtMostOncePerMinute`: two requests 10 s apart leave the idle PTTL unchanged by the second.
  - `TestGuardRedisDown503`: with Redis closed, the answer is 503, never 200.
  - `TestRequireUnknownCodePanics`.
  - `TestAccessLogHasCode`: the access log line has `access` and `user_id`.
- [ ] **Step 2:** Run the tests. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun. Expected: PASS. **Mutation check:** on a Redis error, call `c.Next()` instead of answering 503, and `TestGuardRedisDown503` must fail.
- [ ] **Step 5:** Commit `feat(iam): Redis guard: session, idle and access in one round trip`.

#### Task M2.3: Every route behind the guard

**Files:**
- Modify: `internal/api/router.go` (iam-api): `Require` on logout, profile and password; public routes unchanged.
- Modify: `internal/api/ledger_router.go`: the `/api/v1/ledger` group uses `Require` per route instead of `Auth(d.Sessions)`. `Auth` stays for nothing else, so delete it with its tests, keeping the cases that moved to the guard tests.
- Modify: `internal/console/server.go`, `access.go`:
  - `/ops/*` and `/me/open|credit|debit` use `Require`;
  - delete `requireOps` (the profile call per request);
  - the console gets a Redis client.
- Modify: `internal/config/config.go`: `ConsoleConfig` gains `RedisAddr`, `RedisPassword`, `RedisDB` (`REDIS_*`).
- Modify: `docker-compose.yml`: the console gets `REDIS_*` and `depends_on: redis`.
- Tests: `internal/api/routes_iam_test.go`, `internal/api/routes_ledger_test.go`, `internal/console/routes_test.go`, each calling `guardtest.WalkRoutes`.
- Modify: `scripts/smoke-console.sh`: it gives its throwaway user the ops role with `make grant-role` today; instead, insert the user's `operations` membership with `psql` through `docker compose exec postgres`, then log in. The membership API arrives in M3 (M3.2 moves the script onto it).

- [ ] **Step 1: Write the failing walk tests:**
  - `WalkRoutes(t, iamRouter, "iam-api", "/api/v1", rdb)`;
  - `WalkRoutes(t, ledgerRouter, "ledger-api", "/api/v1/ledger", rdb)`;
  - `WalkRoutes(t, consoleRouter, "console", "/console/api", rdb)`.
- [ ] **Step 2:** Run the tests. Expected: FAIL (routes answer without 401, or the catalog lacks them).
- [ ] **Step 3:** Wire the guard into the three routers.
- [ ] **Step 4:** Rerun. Expected: PASS. **Mutation check:** remove `Require` from `/api/v1/ledger/account`, and the ledger walk must fail. Then, on a `-p iamguard` stack: `make smoke smoke-console smoke-ledger`. Expected: pass. Also, after removing the smoke user from `operations` by SQL and rebuilding their set via `Refresh`, the next `/console/api/ops/monitor` answers 403.
- [ ] **Step 5:** Commit `feat(iam): every user route checked by the guard; the console stops asking auth for the role`.

#### Task M2.4: Redis ACLs, the super admin, drop `users.role`

**Files:**
- Modify: `docker-compose.yml`: Redis starts with two ACL users from env:
  - `iam` (`~session:* ~iam:* +@all -@dangerous`);
  - `guard` (`resetkeys %R~session:* %R~iam:access:* %W~session:idle:* +get +pttl +exists +sismember +evalsha +eval +script|load +pexpire +ping`);
  - plus `default off`.
  - iam-api uses `iam`; ledger-api and the console use `guard`.
  - Passwords: `REDIS_IAM_PASSWORD`, `REDIS_GUARD_PASSWORD` (dev defaults in compose, like the others).
  - Every other Redis user of the stack keeps working: check which services use Redis today (`grep -n REDIS docker-compose.yml`) and give each its own ACL user with only its keys.
- Create: `migrations/012_drop_user_role.up.sql`, `.down.sql` (011 went to `011_iam_audit_anonymous` in M1.5): drop `users.role` and its check. `user_role_changes` stays (frozen).
- Modify: `cmd/iam-api/main.go`:
  - delete `grant-role`;
  - add `bootstrap-superadmin --email --by --reason`. It registers the user if the email is new, reading the password from stdin (no echo on a TTY; never a flag, env var or file), then adds them to `super-admins` with audit rows `user.registered` (if new) and `group.member_added` (actor `cli`). It refuses if `super-admins` already has an active member.
  - This is the account for testing by hand: it passes the guard on every route from M2.4, and can use the admin API from M3.2.
- Modify: `Makefile`: `grant-role` → `superadmin` (`make superadmin EMAIL=you@example.com [BY=name] [REASON=…]`, running `docker compose run --rm -it iam-api bootstrap-superadmin …` so the password prompt reaches the terminal); `internal/api/handlers.go`: the profile's `role` field becomes `groups` (codes).
- Modify: `web/src/auth/useProfile.ts`, `RequireOps.tsx`, `Layout.tsx`: "ops" means `groups` includes `operations` until M4 reads `/api/v1/iam/me`. `make test-web` passes.
- Tests: `internal/iam/guard/acl_integration_test.go`

- [ ] **Step 1: Write the failing tests:**
  - `TestGuardUserCannotWrite`: as `guard`, `SET session:auth:x y`, `SADD iam:access:u x` and `DEL session:auth:x` are each refused with `NOPERM`; the guard script still returns `3` for a granted request.
  - `TestBootstrapSuperAdminOnce`: with a new email and a password on stdin, the first run registers the user, adds them to `super-admins` and writes two audit rows, neither containing the email or password; the second run refuses. With an existing email, it adds the membership without changing the password.
  - `TestSuperAdminPassesEveryRoute`: `WalkRoutes`-style, a super admin's session answers neither 401 nor 403 on every API route of the three services.
  - `TestProfileHasGroups`.
- [ ] **Step 2:** Run the tests. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun. Expected: PASS. A full fresh `-p iamacl` stack: `make smoke smoke-console smoke-ledger smoke-fraud check-alerts` and the regression copy in `.local/`. Expected: pass.
- [ ] **Step 5:** Commit `feat(iam): Redis ACLs per service, the super admin, drop users.role`. In the PR, give the manual-test steps: `make up`, `make superadmin EMAIL=…`, log in at the console.

**End of M2:** all tests, a summary, and a stop for your go-ahead.

### M3: Admin and accountability

#### Task M3.1: Admin service (rules, ordering, refresh)

**Files:**
- Create: `internal/iam/admin/service.go`, `service_test.go` (fakes), `service_integration_test.go`
- Create: `internal/iam/store/admin.go`: the CRUD statements, all taking `pgx.Tx`.

**Interfaces:**
- Consumes: `audit.Writer`, `access.Cache.Refresh`, `store.*`, `session.RedisStore.RevokeAll`.
- Produces:
  ```go
  package admin
  type Actor struct{ UserID, IP, UserAgent, RequestID string }
  var (ErrReasonRequired, ErrSelfChange, ErrLastAdmin, ErrNotFound, ErrConflict, ErrInvalid error)
  type Service struct{ /* store, cache, sessions, audit */ }
  func (s *Service) AddMember(ctx context.Context, a Actor, groupID, userID string, expiresAt *time.Time, reason string) error
  func (s *Service) RemoveMember(ctx context.Context, a Actor, groupID, userID, reason string) error
  func (s *Service) AddGroupRole(ctx context.Context, a Actor, groupID, roleID, reason string) error
  func (s *Service) RemoveGroupRole(ctx context.Context, a Actor, groupID, roleID, reason string) error
  func (s *Service) AddRoleAccess(ctx context.Context, a Actor, roleID, accessID, reason string) error
  func (s *Service) RemoveRoleAccess(ctx context.Context, a Actor, roleID, accessID, reason string) error
  func (s *Service) CreateGroup / UpdateGroup / CreateRole / UpdateRole(ctx, a, ..., reason string) (...)
  func (s *Service) DisableUser / EnableUser / RevokeSessions(ctx context.Context, a Actor, userID, reason string) error
  type Result struct{ CacheStale bool } // returned by the Add* methods
  ```
- **Ordering, one shape for every method:**
  - **Removals:** open the transaction → lock the affected users → apply the change → `Refresh` (Redis, which sees the post-change state inside the transaction) → `audit.Append` → commit. If `Refresh` fails, roll back and return `503`.
  - **Additions:** transaction → change → audit → commit → `Refresh` in a new transaction. If `Refresh` fails, return `Result{CacheStale: true}` and log `iam.cache` `error` `stale_grant`.
  - **Disable:** `sessions.RevokeAll` first, then the transaction (status, audit).
- **Self-change:** the actor is a member of the group, or holds the role through any group (for `AddRoleAccess`/`RemoveRoleAccess`), or is the target user.
- **Last admin:** the change would leave `iam-admins` or `super-admins` with no active member.
- **`iam.change` log event** on success: `action`, `target_type`, `target_id`. The reason is not logged.

- [ ] **Step 1: Write the failing tests:**
  - Unit (fakes): `TestReasonRequired` (9 characters refused, 10 allowed); `TestSelfChangeRefused`; `TestAddRoleToOwnGroupRefused` (Review Focus 3); `TestLastAdminProtected`; `TestRemovalRedisFailureRollsBack`: the store's change is not committed and `503` is returned; `TestAdditionRedisFailureMarksStale`: committed, with `CacheStale` and the log line.
  - Integration: `TestRemoveMemberTakesEffectNextRequest` (guard 200, then 403); `TestDisableEndsSessions`; `TestEveryChangeWritesOneAuditRow`, table-driven over every method, checking `actor`, `reason`, `before`/`after` and that no email appears; `TestConcurrentChangesLeaveCacheEqualToDatabase` (Review Focus 1): 20 rounds of a concurrent `AddMember(g1)` and `RemoveMember(g2)` on one user, after which `SMEMBERS` equals `EffectiveAccess`; `TestRoleChangeRefreshesOnlyActiveMembers` (Review Focus 5): 1,000 members, 200 sessions, `AddGroupRole` under 5 s, 200 keys written.
- [ ] **Step 2:** Run the tests. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun. Expected: PASS. **Mutation checks:** (a) on a removal, commit before `Refresh`, and `TestRemovalRedisFailureRollsBack` must fail; (b) drop the per-user lock in `Refresh`, and the concurrent test must fail in at least one of 5 runs (run it with `-count=5`).
- [ ] **Step 5:** Commit `feat(iam): admin service with reason, self-change, last-admin rules and safe cache ordering`.

#### Task M3.2: Admin and self API

**Files:**
- Create: `internal/api/iam_handlers.go`, `iam_api_test.go`; routes in `internal/api/router.go`
- Modify: `internal/iam/catalog/catalog.go`: the admin codes below

**Interfaces:**
- Consumes: `admin.Service` (M3.1), `guard.Require`.
- Produces: the routes of T§8 with these codes, one per route:
  - `iam.me.read`;
  - users: `iam.users.list`, `iam.users.get`, `iam.users.disable`, `iam.users.enable`, `iam.users.revoke_sessions`;
  - groups: `iam.groups.list`, `iam.groups.create`, `iam.groups.get`, `iam.groups.update`, `iam.groups.members.put`, `iam.groups.members.delete`, `iam.groups.roles.put`, `iam.groups.roles.delete`;
  - roles: `iam.roles.list`, `iam.roles.create`, `iam.roles.get`, `iam.roles.update`, `iam.roles.access.put`, `iam.roles.access.delete`;
  - `iam.access.list`, `iam.audit.list`.
  - Roles: `auditor` gets the `GET`s; `iam-admin` gets all.
- **Error mapping:** `ErrReasonRequired` → `400 reason_required`; `ErrInvalid` → `400 invalid_request`; `ErrSelfChange` → `403 self_change`; `ErrNotFound` → `404 not_found`; `ErrConflict`, `ErrLastAdmin` → `409 conflict`, `409 last_admin`; a store or Redis failure → `503`.
- **Membership `PUT`:** `expires_at`, if given, must be in the future and at most 90 days away.
- **Paging:** `GET /audit` is cursor-paged on `id` descending, 100 per page, with filters `actor`, `target`, `action`, `from` and `to`.
- **`GET /api/v1/iam/me`:** returns `{user, groups, roles, access: {api: [...], pages: [...]}, session: {expires_at, idle_expires_at}}`.

- [ ] **Step 1: Write the failing tests:**
  - `TestIAMRoutesWalk`: `WalkRoutes` covers the new routes.
  - `TestMembershipExpiryValidated` (Review Focus 4): past → 400; 91 days → 400; 30 days → 200.
  - `TestAuditorCannotChange`: an auditor's `PUT` answers 403.
  - `TestMeShowsPagesAndAPIs`: for an ops user, `pages` includes `page.monitor` and not any IAM admin page.
  - `TestAuditPaging`: 250 rows give pages of 100, 100 and 50 with no overlaps.
  - `TestErrorMapping`, table-driven over the error list.
- [ ] **Step 2:** Run the tests. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun. Expected: PASS. A smoke script `scripts/smoke-iam.sh` (and `make smoke-iam`):
  - bootstrap a super admin (`bootstrap-superadmin`, password on stdin);
  - create a group with a role;
  - add a user, who gets access on the next request;
  - remove them, after which the next request answers 403;
  - check that `/audit` shows the 3 changes with their reasons.
- [ ] **Step 5:** Commit `feat(iam): admin and self API`.

#### Task M3.3: Jobs, events, alerts, dashboard, docs

**Files:**
- Create: `internal/iam/jobs/jobs.go`, `jobs_integration_test.go`:
  - **expiry:** every 1 min, removes expired memberships with the M3.1 removal order and an audit row with actor `system`;
  - **verify:** every 10 min, `audit.Verify` from the last verified id, kept in memory and starting from 0 at boot.
  - Both are leader-elected with the repo's existing worker lease pattern (`internal/worker`), if iam-api runs more than one replica; otherwise a plain ticker, with a comment saying so.
- Modify: `deploy/grafana/provisioning/alerting/ledger.yaml`: the four rules of T§9. `scripts/check-alerts.sh`: add them to `RULES` and add synthetic lines shaped like the real ones.
- Create: `deploy/grafana/dashboards/iam.json`; add it to `check-alerts.sh`'s `DASHBOARDS`.
- Modify:
  - `.claude/rules/observability-logging.md`: the events of T§9;
  - rename `spec/2026-11-10 Auth API Reference.md` → `spec/2026-12-05 IAM API Reference.md` (`git mv`) and rewrite it for T§5–§8;
  - `spec/2026-11-10 Operations Guide.md` (`make superadmin`, verify-audit, the alerts);
  - `README.md` (the service list).

- [ ] **Step 1: Write the failing tests (integration):**
  - `TestExpiryJobRemovesAndAudits`: a membership expiring in 1 s is gone after one job run; the set is refreshed; one audit row has actor `system`.
  - `TestVerifyJobLogsBreak`: after an edited row, the job logs `iam.audit_verify` `failure` with that `id`.
- [ ] **Step 2:** Run the tests. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun. Expected: PASS. Then run `make check-alerts` on a fresh `-p iamalerts` stack. Expected: `all alert checks passed`, with the four `iam-*` rules quiet at baseline and firing on their synthetic lines.
- [ ] **Step 5:** Commit `feat(iam): expiry and audit-verify jobs, events, alerts, dashboard, docs`.

#### Task M3.4: Load check

**Files:**
- Create: `scripts/load/iam-login.js` and `scripts/load/ledger-guarded.js` (k6, like `ledger-credits.js`)
- Modify: `spec/2026-11-08 Load Test Results - Immutable Ledger.md`: a new section

- [ ] **Step 1:** Run both on AC power with Low Power Mode off, under `caffeinate -i`:
  - logins at 50/s for 2 min (bcrypt cost 12);
  - `GET /api/v1/ledger/account` at the rate of the November baseline.
- [ ] **Step 2:** Pass when login p99 is no worse than the November auth baseline plus 10 ms (the chain lock), and ledger p99 rises by under 1 ms with the guard. If login fails the bar, split logins onto their own chain (T§7.1) as a new task, rather than tuning the bar.
- [ ] **Step 3:** Commit the results with the raw k6 summaries: `test(iam): load check of login and the guard`.

**End of M3:** all tests, a summary, and a stop for your go-ahead.

### M4: Console screens

**Planned 2026-12-07.** The plan scheduled M4 after the UI revamp, which wasn't on `main` when M3 closed. M4 therefore starts with the revamp itself (M4.1), so the IAM screens are built once, on the new layout.

**Goal:** the console looks like mockup v2 (`spec/mockups/2026-12-05 console-monitor-v2.html`), its menu comes from `GET /api/v1/iam/me`, and an `iam-admin` manages users, groups and roles, and an `auditor` reads them and the audit log, without `curl`.

**Architecture:**
- **Styling:** Tailwind CSS v4 through `@tailwindcss/vite`, and shadcn/ui components copied into `web/src/components/ui/` (they're source, not a dependency). The theme tokens are the mockup's: the neutral "zinc" base, `--radius: 0.625rem`, and light and dark. This replaces the C3 decision of one plain stylesheet and no component library (Web Console Design §4).
- **CSP stays `default-src 'self'`** (`internal/console/server.go`). No inline `<style>` elements, no `style=""` in markup, no fonts or scripts from other origins. Components that inject a `<style>` element at runtime are not used. Radix Dialog's scroll lock does that (`react-remove-scroll`), so dialogs are the native `<dialog>` element styled as shadcn's Dialog. Each M4 PR's evidence includes a browser check of the built app with zero `securitypolicyviolation` events.
- **The menu is data:** the sidebar shows a page only if its code is in `access.pages` from `/iam/me`. `RequireOps` and `isOps` (a group check) are replaced by `RequirePage(code)`, which shows a "no access" panel. As before, this only decides what's shown: every API the page calls is still checked by the guard (T§6.3).
- **The console proxies the IAM API:** `/console/api/iam/*` passes through to iam-api's `/api/v1/iam/*` with the user's own token, like `authRoutes`. iam-api's guard decides; the console adds no token and no access check of its own. One explicit proxy route per IAM route (no wildcard), with the query string kept on the lists.
- **Write controls follow `access.api`:** a button whose API code the user lacks isn't shown. iam-api refuses the call anyway.
- **Every change goes through one reason dialog:** it requires 10–500 characters (trimmed, the server's rule) before the button is enabled, maps the admin errors (A§1.3) to plain sentences, and shows a notice when the answer is `{"cache":"stale"}`.

**Tech Stack:** React 19, TypeScript, Vite, React Router, TanStack Query (unchanged); added: `tailwindcss`, `@tailwindcss/vite`, `class-variance-authority`, `clsx`, `tailwind-merge`, `lucide-react` (icons), and the individual Radix primitives that don't inject styles, only where a component needs one. Versions are pinned in `package-lock.json`. The build stays in Docker (`Dockerfile.console`, `make test-web`): there's no Node.js on the host.

**New page entries** (Task M4.2 to M4.5; `TestWebRoutesHavePages` forces one per route, and `TestPageNeedsGrantedTogether` that a role granting a page grants its `Needs`):

| Code | Path | Needs | Roles |
| :--- | :--- | :--- | :--- |
| `page.iam.users` | `/iam/users` | `iam.users.list` | `auditor`, `iam-admin` |
| `page.iam.user` | `/iam/users/:id` | `iam.users.get` | `auditor`, `iam-admin` |
| `page.iam.groups` | `/iam/groups` | `iam.groups.list` | `auditor`, `iam-admin` |
| `page.iam.group` | `/iam/groups/:id` | `iam.groups.get` | `auditor`, `iam-admin` |
| `page.iam.roles` | `/iam/roles` | `iam.roles.list` | `auditor`, `iam-admin` |
| `page.iam.role` | `/iam/roles/:id` | `iam.roles.get`, `iam.access.list` | `auditor`, `iam-admin` |
| `page.iam.audit` | `/iam/audit` | `iam.audit.list` | `auditor`, `iam-admin` |
| `page.iam.access` | `/iam/access` | `iam.access.list` | `auditor`, `iam-admin` |

`super-admin` gets them all through the catalog sync, as it does every entry.

**M4 Review Focus:**
1. **A page the user lacks, opened by URL.** Expected: the "no access" panel, and no API call for the page's data. Test: `RequirePage` in Vitest (M4.2).
2. **A hidden button, called anyway.** An auditor `PUT`s a membership through the console proxy. Expected: `403` from iam-api's guard, relayed as is, and an `iam.authz` `not_granted` event from iam-api. Test: `TestIAMProxyRelaysGuardRefusal` (M4.2).
3. **A `DELETE` with a reason.** Some clients drop DELETE bodies. Expected: the console sends the reason in the body, and the proxy relays the body and keeps `?reason=` if given; the audit row has the reason. Test: `TestIAMProxyRelaysDeleteBody` (M4.2) and `make smoke-console` (M4.6).
4. **The CSP.** Expected: no `securitypolicyviolation` while every screen is opened, in light and dark. Checked by hand with a headless browser in each PR's evidence.
5. **The admin changes their own access from the console.** Expected: the `403 self_change` answer is shown in the dialog as a sentence, and nothing changes. Test: Vitest on the reason dialog (M4.3).

#### Task M4.1: The revamp: Tailwind, shadcn components, the sidebar layout

**Files:**
- Modify: `web/package.json`, `web/package-lock.json`, `web/vite.config.ts`, `web/tsconfig.json` (the `@/` path alias), `web/index.html` (the `dark` class set before React renders, from `localStorage`, with no inline script: a small `theme.ts` imported first).
- Create: `web/src/index.css` (Tailwind and the theme tokens), `web/src/lib/utils.ts` (`cn`), `web/src/components/ui/` (`button`, `card`, `badge`, `table`, `input`, `label`, `alert`, `separator`, `skeleton`, `tabs`, `dialog` on `<dialog>`), `web/src/components/AppSidebar.tsx`, `web/src/components/ThemeToggle.tsx`.
- Modify: `web/src/components/Layout.tsx` (sidebar, header with breadcrumb and theme toggle, user block with log out) and every page: Monitor, Transactions, Transaction, Accounts, Account, My account, Login, Register, Profile, Not found. `web/src/ops/*` (tiles, chips, tables) move onto the components.
- Delete: `web/src/styles.css`.
- Modify: `spec/2026-11-10 Web Console Design - Ledger Trust Monitor.md` §4 (the styling decision) and §5 (the layout).

**Rules:**
- Behaviour doesn't change: same routes, same API calls, same polling, same text for the states (loading, empty, error, signals unavailable). The existing 85 Vitest tests pass with at most changes to how they find elements, never to what they assert.
- The sidebar groups follow the mockup: **Operations** (Monitor, Transactions, Accounts) and **You** (My account, Profile). Until M4.2 the Operations group still uses `isOps`.
- Every control has an accessible name; colour is never the only signal (labels keep their text).

- [ ] **Step 1:** Add the tooling and the components; `npm run build` and `make test-web` pass with the old pages unchanged.
- [ ] **Step 2:** Move the layout and each page, one commit per screen group.
- [ ] **Step 3:** New tests: `Layout` renders the sidebar groups and toggles dark mode (persisted); a test that `index.html` and the built CSS contain no inline `<style>` or `style=` markup.
- [ ] **Step 4:** Rebuild the console image, run `make smoke-console`, and open every screen in a headless browser, light and dark: screenshots for the PR, and zero CSP violations.
- [ ] **Step 5:** Commit `feat(console): Tailwind and shadcn layout from mockup v2`.

#### Task M4.2: The menu from `/iam/me`, page access, the IAM proxy

**Files:**
- Modify: `internal/console/proxy.go`: `iamRoutes`, one per route of A§1.2–1.3 (22), to iam-api with operations `iam_me`, `iam_users_list`, … (named after the access code). Lists keep the query string.
- Modify: `internal/console/server.go`: mount them under `/console/api/iam`.
- Create: `web/src/auth/useMe.ts` (`/iam/me`, cached with the profile's lifetime, cleared at log out), `web/src/auth/RequirePage.tsx`, `web/src/auth/can.ts` (`canPage(me, code)`, `canAPI(me, code)`).
- Modify: `App.tsx` (each route wrapped in `RequirePage` with its code), `AppSidebar.tsx` (items filtered by `access.pages`; an **Access** group for the IAM pages; the user block shows the groups and the session's expiry and idle times from `/iam/me`).
- Delete: `RequireOps.tsx`, `isOps`.
- Modify: `internal/iam/catalog/catalog.go`: the eight page entries above. `.claude/rules/observability-logging.md`: the new `operation` names on `dependency.call` (console.proxy, `dependency=iam-api`).

- [ ] **Step 1: Write the failing tests:**
  - Go: `TestIAMProxyRoutesMatchCatalog` (every `iam-api` catalog entry under `/api/v1/iam` has exactly one proxy route, and the reverse); `TestIAMProxyRelaysGuardRefusal` (Review Focus 2); `TestIAMProxyRelaysDeleteBody` (Review Focus 3); `TestConsoleRoutesBehindTheGuard` still passes.
  - Vitest: the menu for a customer, an ops user, an auditor and a super admin; `RequirePage` (Review Focus 1); the session block's times.
- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. The IAM pages are placeholders ("coming in M4.3") so the routes and entries exist.
- [ ] **Step 4:** Rerun. Expected: PASS. Mutation checks: drop a page code from `App.tsx` (the Go walk fails); show a page without its code (Vitest fails); remove one proxy route (the catalog match fails).
- [ ] **Step 5:** Commit `feat(console): menu and page access from /iam/me, IAM proxy`.

#### Task M4.3: Users

**Files:** `web/src/iam/Users.tsx`, `User.tsx`, `ReasonDialog.tsx`, `errors.ts`, `api.ts` (typed calls), tests beside them.

- **`/iam/users`:** search (`q`, debounced), group and status filters in the URL's query, the table (email, name, status badge, groups, created), and **Load more** from `next_cursor`.
- **`/iam/users/:id`:**
  - summary (status, created, password changed, disabled at);
  - memberships with expiry ("expires in 12 days", expired shown greyed), who granted it, when, and the reason;
  - effective access grouped by kind, each code with the group and role it comes from;
  - actions, each through `ReasonDialog` and shown only with its API code: **Disable** / **Enable**, **End sessions**, **Add to group** (group picker, optional expiry within 90 days, validated before sending), **Remove from group**, **Change expiry**.
- **`ReasonDialog`:** the reason field (10–500 characters, counter), the action's summary, the error sentences for `reason_required`, `invalid_request`, `self_change`, `last_admin`, `not_found`, `conflict`, `session_store_unavailable` and `unavailable`, and the `cache: stale` notice after success. On success, the affected queries are invalidated.

- [ ] **Step 1: Failing tests (Vitest):** the list pages with `next_cursor`; filters round-trip through the URL; an auditor sees no action buttons; `ReasonDialog` keeps the button disabled under 10 characters, sends the trimmed reason, and shows `self_change` and `last_admin` as sentences (Review Focus 5); the stale notice; an expiry 91 days out is refused before sending.
- [ ] **Steps 2–4:** FAIL, implement, PASS. Mutation check: allow a 9-character reason (Vitest fails).
- [ ] **Step 5:** Commit `feat(console): IAM users screens`.

#### Task M4.4: Groups and roles

**Files:** `web/src/iam/Groups.tsx`, `Group.tsx`, `Roles.tsx`, `Role.tsx`, `AccessPicker.tsx`, tests.

- **`/iam/groups`:** the table (code, name, members, roles) and **New group** (code, name, description, reason; `409 conflict` shown on the code field).
- **`/iam/groups/:id`:** edit name and description; the members (add a user by email search through `iam.users.list`, optional expiry; remove; change expiry); the roles (add, remove). Removing a member or role says what it does: "they lose this access on their next request".
- **`/iam/roles`:** the table (code, name, privileged badge, entries, groups) and **New role** (with `privileged`, fixed after creation, said so).
- **`/iam/roles/:id`:** edit; the access entries, grouped by service and kind, with grant and revoke through `AccessPicker` (the live catalog from `iam.access.list`, filterable, retired entries hidden); the groups that have the role. The `super-admin` role is read only, with the reason shown ("the catalog sync grants it every entry").
- A grant of a privileged role, or to a group holding one, warns in the dialog that it raises the `iam-privileged-grant` ticket.

- [ ] **Step 1: Failing tests (Vitest):** create group with a conflict; add and remove a member; the privileged warning; `super-admin` has no grant controls; the picker hides retired entries.
- [ ] **Steps 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(console): IAM groups and roles screens`.

#### Task M4.5: Audit and catalog

**Files:** `web/src/iam/Audit.tsx`, `Access.tsx`, tests.

- **`/iam/audit`:** newest first; filters `actor` (a user, or `system` / `cli` / `anonymous`), `target`, `action`, `from`, `to` in the URL; **Load more** from `next_cursor`. Each row shows time, actor (linked to the user), action, target (linked to the user, group or role), reason, and expands to `before` / `after` and the request id. Links from the user, group and role screens open the audit pre-filtered on that target.
- **`/iam/access`:** the catalog, read only: code, kind, service, method, path, description, retired, filterable by kind and service.

- [ ] **Step 1: Failing tests (Vitest):** paging appends without duplicates; filters round-trip; a `system` actor isn't a link; the target links resolve to the right screen.
- [ ] **Steps 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(console): IAM audit and catalog screens`.

#### Task M4.6: Smoke, docs, screenshots

**Files:**
- Modify: `scripts/smoke-console.sh`: through the console proxy, as a super admin: create a group, add the smoke user to `operations` with a reason (replacing today's `psql` insert, an M3 leftover), check the user's next ops request passes, remove a member with a `DELETE` body reason, and find both changes in `/console/api/iam/audit`.
- Modify: `spec/2026-11-10 Web Console Design - Ledger Trust Monitor.md` (§5.5 the IAM screens), `spec/2026-12-05 IAM API Reference.md` (the console is a client), `spec/2026-11-10 Operations Guide.md` §1.1 (managing access in the console), `README.md`.

- [ ] **Step 1:** Extend the smoke, run it on a fresh `-p iamconsole` stack.
- [ ] **Step 2:** Screenshots of every IAM screen, light and dark, as a super admin and as an auditor, attached to the PR; the CSP check.
- [ ] **Step 3:** Commit `docs(console): IAM screens; smoke through the console`.

**End of M4:** the full regression on the Mac, a summary on the M4 issue, and a stop for your go-ahead.

### M5: Maker-checker for privileged grants

**Planned 2026-12-08.** Q5 was postponed on 2026-12-05. After M4, Dandi asked for the next phase, and M5 is the only one left in this plan.

**Goal:** a privileged grant takes effect only when a second admin approves it. A privileged grant is a change that would give someone a privileged role. Today these grants take effect at once and only raise the `iam-privileged-grant` ticket. After M5:
- the request is stored as a **pending change**;
- another admin approves or rejects it, and the requester can cancel it;
- an unapproved request expires;
- the audit log shows the pair: `change.requested`, then `change.approved` and the grant itself.

**Which changes need approval:** the three that log `privileged: true` today (M3.1):
- adding a member to a group that holds a privileged role (`group.member_added`, including a new expiry on an existing membership);
- adding a privileged role to a group (`group.role_added`);
- granting an access entry to a privileged role (`role.access_added`).

Removals, disables, ending sessions, and creating or editing groups and roles stay immediate. Taking access away is never held up (T§6.4 ordering), and none of these grant anything.

**Architecture:**
- **Same routes, new answer.** A privileged call to `PUT /groups/:id/members/:user_id`, `PUT /groups/:id/roles/:role_id` or `PUT /roles/:id/access/:access_id`:
  - runs every check it runs today (reason, `self_change`, `last_admin`, not found, retired entry);
  - stores the change instead of applying it;
  - answers `202 Accepted` with `{"change":{"id","status":"pending","expires_at"}}`.
  A non-privileged call answers as today. Clients that only check for `2xx` keep working, and the console shows "sent for approval".
- **Table `iam.pending_changes`:**
  - columns: `id`, `action`, `target_type`, `target_id`, `object_id` (the group, role or entry), `payload` (`expires_at` for a membership), `requested_by`, `requested_at`, `reason`, `request_id`, `expires_at`, `status` (`pending` / `approved` / `rejected` / `cancelled` / `expired`), `decided_by`, `decided_at`, `decision_reason`;
  - a partial unique index on `(action, target_id, object_id) WHERE status = 'pending'`: the same request twice is `409 conflict`, with the id of the one already pending.
- **Approval re-runs the change.** `POST /changes/:id/approve {reason}` locks the row (`FOR UPDATE`) and checks it is still pending and not expired. It then runs the original step's `prepare` and `apply` in the same transaction, under the same locks as today, so a change that has become invalid since the request is refused (`409 stale_change`; the row becomes `rejected` with actor `system`).
  - The grant's own audit row has the approver as actor, the requester's reason, and `change_id` and `requested_by` in `after`. Existing audit queries (target = the user) still find it.
  - Before it, a `change.approved` row records the approver's reason. Both rows are written in one transaction.
  - The Redis rebuild follows the adding-access rule: commit, then rebuild, and answer `cache: stale` if the rebuild failed.
- **Who may approve:** any holder of `iam.changes.approve` (the `iam-admin` and `super-admin` roles), except:
  - the requester (`403 self_approval`);
  - the user a membership change would add (`403 self_change`, as today);
  - a member of the group, or a holder of the role, being granted (`403 self_change`; the side door again).
- **Reject and cancel:** `POST /changes/:id/reject {reason}` (another admin) and `POST /changes/:id/cancel {reason}` (the requester only). Each writes `change.rejected` / `change.cancelled`.
- **Expiry:** a request lives `IAM_CHANGE_TTL` (default 24 h, at most 7 days). Leader job `iam_change_expiry` (every minute, on `worker.Runner`, next to `iam_membership_expiry`) marks old requests `expired` and writes `change.expired`, actor `system`.
- **Reading:** `GET /changes` (cursor-paged; filters `status`, `requested_by`, `target`; newest first) and `GET /changes/:id`.
- **No second admin yet (break-glass):** on a fresh stack, `bootstrap-superadmin` makes one super admin. Making a second admin is itself a privileged grant, and nobody else can approve it. So `iam-api approve-change --id <id> --by <who> --reason <text>` runs on the host, like `bootstrap-superadmin`:
  - it approves a pending change with actor `cli`, and logs `iam.approval` `outcome=success`, `actor_kind=cli`;
  - alert `iam-cli-approval` (page) fires on every use.
- **Alerts:** `iam-privileged-grant` (ticket) changes meaning. It fires on a privileged grant without a `change_id`, which should be impossible after M5 (a bypass). New alerts:
  - `iam-cli-approval` (page);
  - `iam-change-backlog` (ticket: a pending change older than 12 h).
- **Console:** a **Pending changes** page (`page.iam.changes`) with approve, reject and cancel through `ReasonDialog`. The three grant dialogs show "Sent for approval" on a `202`. The sidebar shows the pending count to holders of `iam.changes.approve`.

**New access entries** (Task M5.1; one per route):

| Code | Route | Roles |
| :--- | :--- | :--- |
| `iam.changes.list` | `GET /api/v1/iam/changes` | `auditor`, `iam-admin` |
| `iam.changes.get` | `GET /api/v1/iam/changes/:id` | `auditor`, `iam-admin` |
| `iam.changes.approve` | `POST /api/v1/iam/changes/:id/approve` | `iam-admin` |
| `iam.changes.reject` | `POST /api/v1/iam/changes/:id/reject` | `iam-admin` |
| `iam.changes.cancel` | `POST /api/v1/iam/changes/:id/cancel` | `iam-admin` |
| `page.iam.changes` | `/iam/changes` (needs `iam.changes.list`) | `auditor`, `iam-admin` |

**Decisions to confirm** (recommended in bold):
1. Request lifetime: **24 h default, at most 7 days**, or a fixed 24 h.
2. Break-glass: **an `approve-change` CLI with a page alert**, or let `bootstrap-superadmin` add a second admin too.
3. Scope: **grants only; removals stay immediate**, or approval on privileged removals as well.
4. A super admin's own requests: **need approval like anyone's**, or super admins skip approval. Skipping would leave `super-admins` as a standing bypass.

**M5 Review Focus:**
1. **Two admins approve the same change at once.** Expected: one approves, the other gets `409 not_pending`; one grant row, one `change.approved`. Test: `TestConcurrentApprovalsApplyOnce` (M5.2).
2. **The requester approves their own change**, directly or through a second session. Expected: `403 self_approval`, nothing changes. Test: `TestRequesterCannotApprove` (M5.2).
3. **The approver is in the group being granted a privileged role.** Expected: `403 self_change`. Test: `TestApproverInTargetGroupRefused` (M5.2).
4. **The change goes stale while it waits**: the group's privileged role is removed, the user is disabled, or the entry is retired. Expected: approval answers `409 stale_change`, the request is `rejected` by `system`, and nothing is granted. Test: `TestApprovalRevalidates` (M5.2).
5. **An approval at the moment of expiry.** Expected: an expired request can't be approved, even if the job hasn't run yet (the row's `expires_at` is checked). Test: `TestApproveAfterExpiryRefused` (M5.2).
6. **A privileged grant applied without a request** (a code path that forgets the check). Expected: `iam-privileged-grant` fires. Test: `make check-alerts` with a synthetic line (M5.4).

#### Task M5.1: Schema, catalog entries

**Files:**
- Create: `migrations/013_iam_pending_changes.up.sql` / `.down.sql` (the table, the partial unique index, an index on `(status, expires_at)` for the job).
- Modify: `internal/iam/catalog/catalog.go`: the six entries above. `internal/iam/store`: `CreatePendingChange`, `PendingChange` (with `FOR UPDATE`), `DecidePendingChange`, `ListPendingChanges`, `ExpirePendingChanges`.

- [ ] **Step 1: Failing tests:** schema test (the columns, the index refuses a second pending duplicate but allows one after a decision); store integration tests; the catalog walk (`TestPageNeedsGrantedTogether`) for the new page.
- [ ] **Steps 2–4:** FAIL, implement, PASS. Mutation check: drop the `WHERE status = 'pending'` from the index (the duplicate-after-decision test fails).
- [ ] **Step 5:** Commit `feat(iam): pending changes table and catalog entries`.

#### Task M5.2: The admin service holds privileged grants

**Files:** `internal/iam/admin/service.go` (a fourth step kind `held`: `prepare` as today, then store the request instead of `apply`); `Approve`, `Reject`, `Cancel`, `Changes`, `Change`; new errors `ErrSelfApproval`, `ErrNotPending`, `ErrStaleChange`. Tests beside them.

- Approval rebuilds the original `step` from the stored row (action, target, object, payload) and runs `prepare` + `apply` under the approver as actor, with the requester's reason on the grant row.
- Events: `iam.change` for the request (`action` `change.requested`, `privileged: true`, `change_id`), and a new **`iam.approval`** (C1) for approve, reject, cancel and expire, with `outcome`, `reason` from a fixed set (`self_approval`, `self_change`, `not_pending`, `expired`, `stale_change`, `not_found`, `pg_error`, `session_store_error`) and `change_id`. Added to the catalog in `.claude/rules/observability-logging.md`.

- [ ] **Step 1: Failing tests:** Review Focus 1–5; a non-privileged grant still applies at once; the duplicate request; the audit pair and the grant row's `change_id`; the cache rebuild after approval.
- [ ] **Steps 2–4:** FAIL, implement, PASS. Mutation checks: skip the requester check; skip re-validation; apply on request (each makes a test fail).
- [ ] **Step 5:** Commit `feat(iam): hold privileged grants for a second admin`.

#### Task M5.3: The API

**Files:** `internal/api/iam_handlers.go` (`202` answers; the five `/changes` routes), `spec/2026-12-05 IAM API Reference.md` (A§: the routes, the `202` shape, the new errors), `scripts/smoke-iam.sh`.

- [ ] **Step 1: Failing tests:** handler tests for `202`, each error code, paging and filters; the walk tests for the new routes.
- [ ] **Steps 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** `make smoke-iam` gains a held grant: request as the smoke admin, approve with the CLI (M5.4) or a second admin, check access on the next request, and read the audit pair. Commit `feat(iam): pending changes API`.

#### Task M5.4: Expiry job, break-glass CLI, alerts, dashboard

**Files:** `internal/iam/jobs` (`iam_change_expiry`), `cmd/iam-api` (`approve-change.go`, beside `bootstrap.go`), `deploy/grafana/provisioning/alerting/ledger.yaml` (`iam-privileged-grant` re-keyed, `iam-cli-approval`, `iam-change-backlog`), `deploy/grafana/dashboards/iam.json` (pending, approved, rejected, expired; age of the oldest pending), `Makefile` (`make approve-change`), Operations Guide §1.1 (the break-glass runbook).

- [ ] **Step 1: Failing tests:** the job expires only past-due rows and writes one `change.expired` each; the CLI refuses a non-pending id and needs `--by` and a reason; `make check-alerts` covers the three rules (Review Focus 6).
- [ ] **Steps 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(iam): change expiry, break-glass approval, alerts`.

#### Task M5.5: Console

**Files:** `internal/console/proxy.go` (the five relay routes; `TestIAMProxyRoutesMatchCatalog` forces them), `web/src/iam/Changes.tsx`, the grant dialogs (`202` → "Sent for approval: another administrator has to approve it within 24 hours"), the sidebar count, `api.ts`, `errors.ts` (`self_approval`, `not_pending`, `stale_change`), tests.

- [ ] **Step 1: Failing tests (Vitest):** the pending list and its filters; approve/reject hidden for an auditor and for the requester's own rows; the `202` notice; the error sentences.
- [ ] **Steps 2–4:** FAIL, implement, PASS. Browser check: 0 CSP violations.
- [ ] **Step 5:** Commit `feat(console): pending changes screen`.

#### Task M5.6: Smoke, docs, screenshots

**Files:** `scripts/smoke-console.sh` (a held grant approved through the console by a second admin), the TRD (Q5 and §9 amended), Web Console Design §5.5, Operations Guide, README.

- [ ] **Step 1:** Extend the smoke, run it on a fresh `-p iamm5` stack.
- [ ] **Step 2:** Screenshots of the pending changes screen and the grant dialogs, light and dark, as the requester, the approver and an auditor.
- [ ] **Step 3:** Commit `docs(iam): maker-checker`.

**End of M5:** the full regression on the Mac, a summary on the M5 issue, and a stop for your go-ahead.

---

## 4. Risks

| Risk | Mitigation |
| :--- | :--- |
| Logins and admin changes share one audit-chain lock | Measured in M3.4. The fallback is a separate chain for `auth.*` actions. |
| The console has an extra dependency (Redis) | It already can't serve ops screens without auth-api. A Redis outage now gives `503` on the guarded routes; the static app is still served. |
| The cutover logs everyone out once | Sessions from before M2.1 have no access set, so the guard answers 403 until the user logs in again (T§10). Say so in the M2 PR. |
| A route forgotten in the catalog | The walk tests fail the build. The catalog can't hold a route that doesn't exist either, because the walk checks both directions. |
