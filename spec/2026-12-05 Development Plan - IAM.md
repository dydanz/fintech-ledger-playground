# IAM (AuthN, AuthZ and Accountability) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

| | |
| :--- | :--- |
| **Status** | Approved 2026-12-05. TRD §11: all recommendations accepted except Q5 (maker-checker), **postponed**. A super admin for manual testing is added (M1.2, M1.3, M2.4). Execution: **native**, with a manual gate after every phase. |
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
| **M4** Console screens | T§10 M4 | After the UI revamp; planned then |
| **M5** Maker-checker | Q5 | **Postponed** |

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

### M4: Console screens (planned after the UI revamp)

Users, groups, roles and audit screens; the menu from `GET /api/v1/iam/me`; page entries for each new screen (the catalog test in M1.3 forces them). This will be planned in detail once the Tailwind + shadcn layout from the v2 mockup is in `main`.

### M5: Maker-checker for privileged grants (postponed)

A pending-changes table, an approval endpoint for a second `iam-admin` (not the requester), and an expiry on pending requests. This would replace the ticket alert `iam-privileged-grant` with an audit pair `change.requested`/`change.approved`. **Postponed (2026-12-05):** not built. Privileged grants, including to `super-admins`, take effect at once and raise the ticket alert.

---

## 4. Risks

| Risk | Mitigation |
| :--- | :--- |
| Logins and admin changes share one audit-chain lock | Measured in M3.4. The fallback is a separate chain for `auth.*` actions. |
| The console has an extra dependency (Redis) | It already can't serve ops screens without auth-api. A Redis outage now gives `503` on the guarded routes; the static app is still served. |
| The cutover logs everyone out once | Sessions from before M2.1 have no access set, so the guard answers 403 until the user logs in again (T§10). Say so in the M2 PR. |
| A route forgotten in the catalog | The walk tests fail the build. The catalog can't hold a route that doesn't exist either, because the walk checks both directions. |
