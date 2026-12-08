# TRD: IAM service (AuthN, AuthZ and Accountability)

| | |
| :--- | :--- |
| **Status** | **Approved 2026-12-05:** all §11 recommendations accepted, except Q5 (maker-checker), **postponed**. A super admin is added for manual testing (§4.4). Amended while planning (marked *Amended*); plan: [Development Plan - IAM](<2026-12-05 Development Plan - IAM.md>). Nothing is built yet. |
| **Date** | 2026-12-05 |
| **Builds on** | [Auth API Reference, now the IAM API Reference](<2026-12-05 IAM API Reference.md>) (`A§`), [Web Console Design](<2026-11-10 Web Console Design - Ledger Trust Monitor.md>) D§7.5 (the ops role), [Ledger TRD](<2026-11-06 TRD - Immutable Ledger & Event-Sourced Balance System.md>) §6 (ledger-api's callers) |
| **Logging rules** | `.claude/rules/observability-logging.md` |

## Contents

1. [What exists today](#1-what-exists-today)
2. [Goals and non-goals](#2-goals-and-non-goals)
3. [The service: `iam-api`](#3-the-service-iam-api)
4. [Data model](#4-data-model)
5. [AuthN: tokens and sessions](#5-authn-tokens-and-sessions)
6. [AuthZ: how a request is allowed](#6-authz-how-a-request-is-allowed)
7. [Accountability: the audit trail](#7-accountability-the-audit-trail)
8. [API](#8-api)
9. [Observability](#9-observability)
10. [Migration and rollout](#10-migration-and-rollout)
11. [Open questions](#11-open-questions)
12. [Testing](#12-testing)

---

## 1. What exists today

| Area | Today | Gap |
| :--- | :--- | :--- |
| **AuthN** | `auth-api` (`cmd/api`, `:8080`): register, login, logout, profile, password change. bcrypt cost 12. Opaque 256-bit token; Redis `session:auth:<sha256>` → `user_id`, **1 h TTL, fixed** (`service.TokenTTL`). Per-user index `session:user:<id>` for revoke-all. Every login appended to `auth_token_history` (append-only trigger). | No lockout after failed logins. No way to disable a user. TTL is 1 h; you want 6 h. |
| **AuthZ** | One column, `users.role IN ('user','ops')` (migration 007). Changed only by the `auth-api grant-role` CLI. ledger-console asks auth-api for the profile on every ops request and checks `role = 'ops'` (`internal/console/access.go`). ledger-api's user routes check only that the session exists. | Two hard-coded roles. No per-API or per-page permission. The check lives in two places, written differently. |
| **Service callers** | ledger-api's internal callers (payments, payout, fraud) use static tokens whose hashes and allowed operations come from config (`internal/api/client_auth.go`, `need("debit")` etc.). | Fine as is; out of scope (§2). |
| **Accountability** | `auth_token_history` (logins and revocations) and `user_role_changes` (role grants, with `changed_by` typed by the operator). Log events `auth.token`, `console.access`, `user.role_change`. | No record of who changed access with what reason. No tamper evidence. Denied requests only in logs. |

## 2. Goals and non-goals

**Goals**
- **G1 AuthN** in one service: login, logout, password change, user disable, lockout, 6 h tokens in Redis.
- **G2 AuthZ** by group: a user belongs to groups; a group has roles; a role has access entries; **every API route and every console page is an access entry**. Default deny.
- **G3 Accountability:** every change to identity or access, and every login, logout and lockout, is in an append-only, hash-chained audit log with the actor, the reason and the before/after state. Every allowed request carries `user_id` and the access code in the access log; every denied one is a log event.
- **G4** Access changes take effect on the next request, with no restart and no re-login for removals.
- **G5** Existing clients keep working: the `/api/v1/auth/*` and `/api/v1/users/*` paths, request and response shapes stay the same (except `expires_in`).

**Non-goals (this TRD)**
- Service-to-service auth for ledger-api's internal callers (stays as config tokens; Q7).
- MFA, SSO/OIDC, password reset by email (Q6).
- Data-level rules such as "only your own account". Those stay in the handlers, which already take the account from the session (Ledger TRD §6.2). IAM answers "may this user call this route at all".
- The console screens for managing groups and roles. They come after the UI revamp (§10, M4).

## 3. The service: `iam-api`

**Decided (Q1):** auth-api becomes `iam-api` (`cmd/iam-api`, `internal/iam/...`): it keeps auth-api's AuthN and adds AuthZ and the audit log. *Amended:* it's a rename in place, not a second service run in parallel, because the routes and data are the same. Two services that both own the `users` table would mean two writers and two places to look for "who could do what"; one owner keeps the audit chain whole.

| | |
| :--- | :--- |
| **Port** | `:8080`, as auth-api (*Amended*) |
| **Database** | The existing auth database, new schema `iam`. *Amended:* `public.users` and `public.auth_token_history` stay where they are; tests, scripts and the ledger's foreign key use `public.users`. |
| **Redis** | The existing Redis. iam-api is the **only writer** of `session:*` and `iam:*` keys. Other services get a Redis ACL user with read-only access to those key patterns (§6.4). |
| **Reuses** | `internal/token` (token format, hashing), `internal/session` (extended, §5.2), `internal/api` middleware (request id, access log, error shape), `internal/logger`. |
| **Shared library** | `internal/iam/guard`: the Gin middleware every service uses to check a request (§6.2). |
| **CLI** | `iam-api bootstrap-superadmin --email <e> --by <you> --reason <r>` (the first super admin, §4.4; replaces `grant-role`; the password is typed at a prompt), `iam-api verify-audit` (§7.3), `iam-api sync-catalog --check` (§6.3). |
| **Runtime** | Same as the other services: distroless, non-root, read-only root filesystem, `/healthz` and `/readyz`. |

## 4. Data model

### 4.1 Your proposal, and what I'd change

You proposed **User, Role, RoleAccess, Group, GroupRole**. I keep all five and add three:

| Change | Why |
| :--- | :--- |
| **Add `user_groups`** (membership) | Nothing in the five tables says which group a user is in. A join table lets a user be in more than one group (an ops engineer who is also an auditor). **Recommended: many groups per user (Q2).** If you want exactly one, it becomes `users.group_id` instead. |
| **Add `access`** (the catalog) and make `role_access` a pure join | If each `role_access` row spelled out its own method and path, the same API would be typed many times, and a typo would grant nothing without anyone noticing. One catalog row per API route or page, with a stable code such as `ledger.my_transactions.read`, is referenced by id. The catalog is generated from code (§6.3), so it can't drift from the real routes. |
| **Add `audit_log`** | Accountability needs history. The five tables hold current state only; the audit log holds every change with actor, reason, before and after (§7). It replaces the per-table history pattern of `user_role_changes`. |
| **No direct user → role** | Access comes only through groups. One path makes "why does this user have this access?" a single query, and reviews happen per group. |
| **No role or group hierarchy, no deny rules** | Allow-lists only: a user's access is the union of their groups' roles' entries. Inheritance and deny rules make the effective access hard to read, and nothing here needs them yet. |
| **Membership can expire** | `user_groups.expires_at` gives temporary access (an engineer helping during an incident) that ends without someone remembering to remove it. |

### 4.2 Tables (schema `iam`)

```
users ─< user_groups >─ groups ─< group_roles >─ roles ─< role_access >─ access
  │                                                                       (catalog)
  └─< auth_token_history            audit_log (append-only, hash-chained)
```

| Table | Columns (beyond `id`, `created_at`, `updated_at`) | Constraints |
| :--- | :--- | :--- |
| **users** (`public`) | `email`, `password_hash`, `full_name`, `bio` (as today); **`status`** `active`/`disabled`; `disabled_at`; `password_changed_at` | Unique `lower(email)`. `users.role` is dropped after migration (§10). |
| **groups** | `code` (e.g. `operations`), `name`, `description`, `created_by` | `code` unique, `^[a-z][a-z0-9-]{1,49}$`. |
| **roles** | `code` (e.g. `ops-viewer`), `name`, `description`, **`privileged`** bool, `created_by` | `code` unique. `privileged` marks roles whose grants need the stricter rules in §7.2. |
| **access** | `code` (e.g. `console.ops.transactions.read`), **`kind`** `api`/`page`, `service` (e.g. `ledger-api`, `console`), `method` (API only), `path` (Gin route template for API, SPA route for page), `description`, **`retired_at`** | `code` unique; unique `(service, method, path)` for `api`. Written only by the catalog sync, never by the API. |
| **role_access** | `role_id`, `access_id`, `granted_by`, `granted_at` | PK `(role_id, access_id)`. |
| **group_roles** | `group_id`, `role_id`, `granted_by`, `granted_at` | PK `(group_id, role_id)`. |
| **user_groups** | `user_id`, `group_id`, `granted_by`, `granted_at`, **`expires_at`** (nullable), `reason` | PK `(user_id, group_id)`. |
| **auth_token_history** (`public`) | As today. | Append-only trigger as today. |
| **audit_log** | See §7.1. | Append-only trigger (no `UPDATE`, `DELETE`, `TRUNCATE`). |

All ids are UUIDs except `audit_log.id` and `auth_token_history.id` (identity bigint, for ordering). Foreign keys use `ON DELETE RESTRICT`: groups, roles and users are never hard-deleted while referenced; users are disabled instead.

### 4.3 Effective access

```sql
SELECT DISTINCT a.code
FROM iam.user_groups ug
JOIN iam.groups g       ON g.id = ug.group_id
JOIN iam.group_roles gr ON gr.group_id = g.id
JOIN iam.role_access ra ON ra.role_id = gr.role_id
JOIN iam.access a       ON a.id = ra.access_id
JOIN iam.users u        ON u.id = ug.user_id
WHERE ug.user_id = $1
  AND u.status = 'active'
  AND (ug.expires_at IS NULL OR ug.expires_at > now())
  AND a.retired_at IS NULL;
```

### 4.4 Seed (migration)

| Group | Roles | What the roles give |
| :--- | :--- | :--- |
| `customers` (every self-registered user, Q8) | `customer` | Profile and password APIs; `/api/v1/ledger/*` (own account); console pages `/me`, `/profile`; console `/me/*` APIs. |
| `operations` | `customer`, `ops-viewer` | Above, plus the console ops APIs and the Monitor, Transactions and Accounts pages (today's `ops` role). |
| `auditors` | `customer`, `auditor` | Above, plus read-only IAM: users, groups, roles, effective access, audit log. |
| `iam-admins` | `customer`, `iam-admin` (privileged) | Above, plus changing groups, roles, memberships; disabling users; revoking sessions. |
| `super-admins` | `super-admin` (privileged) | **Every** access entry, including entries added later: the catalog sync grants each new entry to `super-admin` automatically. For manual testing and break-glass. Created with `iam-api bootstrap-superadmin` (`make superadmin EMAIL=…`), which also registers the user if needed, with a password typed at a prompt (never a flag, env var or file). The §7.2 rules still apply: a super admin can't change their own access, and the last super admin can't be removed or disabled. |

## 5. AuthN: tokens and sessions

### 5.1 Token

Unchanged from A§: 256-bit random opaque token, base64url, only its SHA-256 stored anywhere. Opaque tokens, not JWTs, so that a logout, disable or access change takes effect on the next request without a revocation list.

### 5.2 Session in Redis: valid for 6 hours

| Key | Value | TTL |
| :--- | :--- | :--- |
| `session:auth:<sha256(token)>` | `user_id` (string, as today, so existing readers keep working during the cutover) | **6 h**, set once at login, never extended (**absolute** lifetime) |
| `session:user:<user_id>` | set of the user's token hashes (as today) | the user's newest session |
| `session:idle:<sha256(token)>` | `1` | **30 min (Q3), refreshed by the guard at most once a minute.** Missing means idle too long: the guard answers `401`. *Amended:* the guard can't delete keys (§6.4), so the dead session is removed by its 6 h TTL. |
| `iam:access:<user_id>` | set of the user's effective access codes (§4.3) | the user's newest session |
| `iam:login_fail:<user_id>` | failed-login count | 15 min from the first failure |

`service.TokenTTL` becomes 6 h. It stays a constant, not configuration, as A§ intends. Login answers `"expires_in": 21600`.

Six hours is a longer window for a stolen token than today's one hour. The idle timeout (Q3) and the immediate revocation on disable, password change and access removal are what keep that window short in practice.

### 5.3 Flows

All of A§'s ordering rules stay: **the audit record is written before the Redis key exists**, and **the Redis key is deleted before the audit record says revoked**. So no usable token exists without a record, and a dead token never looks alive.

| Flow | Steps |
| :--- | :--- |
| **Login** | 1. Look up the user; refuse if `disabled` or locked (same `401 invalid_credentials` as a wrong password, so neither leaks). 2. bcrypt compare (also for unknown emails, as today). 3. On failure: `INCR iam:login_fail:<id>`; at 5, the account is locked for 15 min; `audit_log` `auth.login_failed` (and `auth.locked` at the 5th). 4. On success: `auth_token_history` row and `audit_log` `auth.login` in one transaction → build `iam:access:<id>` → create the session and idle keys → reset the failure counter. A Redis failure after step 4's commit revokes the history row and answers `500`, as today. |
| **Logout** | Delete session and idle keys → set `revoked_at` → `audit_log` `auth.logout`. |
| **Password change** | As A§ (all sessions end first), plus `password_changed_at` and `audit_log` `user.password_changed`. |
| **Disable user** (admin) | Revoke all sessions in Redis → `status = 'disabled'` and `audit_log` `user.disabled` in one transaction. |
| **Register** | As today, plus membership in `customers` (Q8) and `audit_log` `user.registered`, in one transaction. |

## 6. AuthZ: how a request is allowed

### 6.1 Every route declares its access code

Each Gin route names the access entry it needs, the way ledger-api's internal routes already name an operation:

```go
user.GET("/transactions", guard.Require("ledger.my_transactions.read"), h.MyTransactions)
ops.GET("/monitor",       guard.Require("console.ops.monitor.read"),   o.monitor)
```

A route with no `Require` is a bug that a test catches (§6.3). Public routes (`/login`, `/register`, `/healthz`, `/readyz`) are listed once in the catalog as `public` and skip the guard.

### 6.2 The guard (`internal/iam/guard`)

One pipelined Redis round trip per request, no PostgreSQL and no call to iam-api:

1. `GET session:auth:<hash>` and `PTTL` (as today's `api.Auth`), plus `EXISTS session:idle:<hash>` and `SISMEMBER iam:access:<user_id> <code>`.
   The `user_id` is needed for the `SISMEMBER`, so this is a small Lua script, not a plain pipeline.
2. No session, no positive TTL, or idle key missing → `401 invalid_token`.
3. Session but code not in the set → `403 forbidden`, log `iam.authz` `denied` with `access` code and `user_id`.
4. Redis unreachable → `503 session_store_unavailable`, as today. **Fail closed**, never open.
5. Allowed → set `user_id` and `access` on the request, so the access log line carries both (G3). Refresh the idle key (`PEXPIRE` back to 30 min) when its remaining TTL is under 29 min, so it's written at most once a minute per session.

ledger-api's `api.Auth` and ledger-console's `requireOps` are both replaced by the guard. The console no longer calls auth-api on every ops request: one Redis lookup instead of an HTTP call.

### 6.3 The catalog comes from code

- `internal/iam/catalog` is a Go list of every access entry: code, kind, service, method, path, description.
- **API entries:** each service has a test that walks its Gin router (`r.Routes()`) and fails if a route has no catalog entry, or a catalog entry for that service has no route. So the catalog can't miss a route, and a route can't ship without a code.
- **Page entries:** one per console SPA route in `web/src/App.tsx`. A Vitest test checks that every `<Route path>` has a page code.
- **Sync:** iam-api upserts the catalog into `iam.access` at startup. Entries no longer in code get `retired_at`, which removes them from everyone's effective access, but the row stays for the audit trail. `iam-api sync-catalog --check` exits non-zero if the database and code differ (for CI).

**Pages are for the menu, not for security.** The SPA is static files; anyone can open any client-side route. The console hides links and shows "no access" for pages the user lacks (from `GET /api/v1/iam/me`), but the data behind each page is protected by its API codes. Every page entry therefore lists the API codes it needs, and the catalog test checks that a role granting a page also grants those APIs (so nobody gets a page that only shows errors).

### 6.4 Keeping Redis in step with the database

PostgreSQL is the source of truth. `iam:access:<user_id>` is a cache, rebuilt at login. When an admin changes access, iam-api updates the cache for every affected user with **active sessions** (their ids come from `session:user:*`):

| Change | Order | Why |
| :--- | :--- | :--- |
| **Removes access** (member removed, role removed from group, entry removed from role, user disabled, membership expired) | **Redis first** (remove codes, or end sessions for a disable), then the database transaction and `audit_log`. If the database fails, the API answers `503` and the user has less access than the database says until the next login. | The cache may lag only in the safe direction. |
| **Adds access** | **Database first** (with `audit_log`), then Redis. If Redis fails, the API still answers `200` with `"cache": "stale"`, and the user gets the new access at their next login. | No access exists in Redis without a record in the database. |

A role or entry change can touch many users; iam-api recomputes each affected user's set and replaces it atomically (`DEL` + `SADD` in a `MULTI`). Expired memberships are removed by a job every minute, with the same Redis-first order and an `audit_log` row with actor `system`.

**Redis ACLs (Recommended):** iam-api gets read/write on `session:*` and `iam:*`; ledger-api and ledger-console get a user limited to `GET`, `PTTL`, `EXISTS`, `SISMEMBER`, `EVALSHA` (the guard script), `PEXPIRE` on `session:idle:*`, with key patterns `session:*` and `iam:access:*`. A compromised ledger-api then can't mint sessions or grant itself access.

## 7. Accountability: the audit trail

### 7.1 `iam.audit_log`

| Column | Notes |
| :--- | :--- |
| `id` | bigint identity: the chain order |
| `occurred_at` | `now()` |
| `actor_user_id` | null for `system` (expiry job, catalog sync) |
| `actor_kind` | `user`, `system`, `cli` |
| `actor_ip`, `user_agent` | as recorded today for logins |
| `request_id` | joins the row to the access log and every other log line of that request |
| `action` | e.g. `auth.login`, `auth.login_failed`, `auth.locked`, `auth.logout`, `user.registered`, `user.disabled`, `user.enabled`, `user.password_changed`, `session.revoked`, `group.created`, `group.member_added`, `group.member_removed`, `group.role_added`, `role.access_added`, `catalog.synced` |
| `target_type`, `target_id` | e.g. `user` / its id, `group` / its id |
| `before`, `after` | jsonb, the changed fields only; never a password hash, token or token hash |
| `reason` | **required** for every admin change, 10–500 characters (a ticket reference or a sentence) |
| `prev_hash`, `hash` | `hash = sha256(prev_hash ‖ canonical JSON of the row without hash)`. The first row's `prev_hash` is 64 zeros. |

Rows are inserted by one function that takes a transaction-scoped advisory lock, reads the last `hash` and writes the new row, so the chain has no forks. Admin changes are rare, so the lock costs nothing that matters; logins take it too, which bounds login throughput by one short insert. **To confirm under load (§12);** if it shows up, logins move to their own chain.

### 7.2 Rules for changing access

- **Reason required** on every admin call (`400 reason_required`).
- **Nobody changes their own access.** An admin can't add or remove themselves from a group or change a role they hold (`403 self_change`).
- **The last IAM admin can't be removed or disabled** (`409 last_admin`).
- **Privileged roles** (`roles.privileged`): granting one (by membership or by adding it to a group) would need a second admin's approval. **Postponed (Q5):** maker-checker is not built, and privileged grants take effect at once, each raising a ticket alert (§9).

### 7.3 Verifying the chain

`iam-api verify-audit` recomputes every hash and reports the first row that doesn't match. A job in iam-api runs it incrementally every 10 minutes (from the last verified id) and logs `iam.audit_verify` `failure` on any break, which pages (§9). The database user iam-api runs as has `INSERT, SELECT` only on `audit_log`; the trigger also refuses changes from anyone else.

### 7.4 What goes where

| What | Where | Why |
| :--- | :--- | :--- |
| Identity and access changes, logins, logouts, failed logins, lockouts, session revokes | `audit_log` (and a log event) | Rare, security-relevant, must survive log retention and be tamper-evident. |
| Every allowed request | access log: `user_id`, `access`, `route`, `status`, `request_id` | High volume; Loki is the right store. |
| Every denied request | `iam.authz` `denied` log event | Volume can spike under attack; alerts work on logs. |
| Business actions (a debit, a void) | the ledger's own records, as today | They already carry who asked (`requested_by`), and now `request_id` joins them to the user. |

## 8. API

Paths keep auth-api's style. Errors are `{"error":{"code","message","request_id"}}` as everywhere.

*Amended:* the catalog has **one access code per route**, so the codes below are per route; the plan's Tasks M1.3 and M3.2 list them all.

**AuthN (moved from auth-api, same shapes, G5)**

| Method | Path | Access | Notes |
| :--- | :--- | :--- | :--- |
| POST | `/api/v1/auth/register` | public | joins `customers` |
| POST | `/api/v1/auth/login` | public | `expires_in` 21600 |
| POST | `/api/v1/auth/logout` | `iam.session.logout` | |
| GET / PUT | `/api/v1/users/profile` | `iam.profile.read` / `iam.profile.update` | the profile now includes `groups` (replacing `role`) |
| PUT | `/api/v1/users/password` | `iam.password.change` | |

**Self**

| Method | Path | Access | Returns |
| :--- | :--- | :--- | :--- |
| GET | `/api/v1/iam/me` | `iam.me.read` | user, groups, roles, effective API codes and pages, session `expires_at`. The console builds its menu from this. |

**Admin** (all changes take `"reason"`; all reads are `auditor` or `iam-admin`)

| Method | Path | Access |
| :--- | :--- | :--- |
| GET | `/api/v1/iam/users?q=&group=&status=` | `iam.users.list` |
| GET | `/api/v1/iam/users/:id` | `iam.users.get`: profile, groups, effective access with the group and role each code comes from |
| POST | `/api/v1/iam/users/:id/disable`, `/enable` | `iam.users.disable`, `iam.users.enable` |
| POST | `/api/v1/iam/users/:id/sessions/revoke` | `iam.users.revoke_sessions` |
| GET / POST | `/api/v1/iam/groups` | `iam.groups.list` / `iam.groups.create` |
| GET / PATCH | `/api/v1/iam/groups/:id` | `iam.groups.get` / `iam.groups.update` (name, description) |
| PUT / DELETE | `/api/v1/iam/groups/:id/members/:user_id` | `iam.groups.members.put` / `.delete` (`expires_at` optional, at most 90 days) |
| PUT / DELETE | `/api/v1/iam/groups/:id/roles/:role_id` | `iam.groups.roles.put` / `.delete` |
| GET / POST | `/api/v1/iam/roles` | `iam.roles.list` / `iam.roles.create` |
| GET / PATCH | `/api/v1/iam/roles/:id` | `iam.roles.get` / `iam.roles.update` |
| PUT / DELETE | `/api/v1/iam/roles/:id/access/:access_id` | `iam.roles.access.put` / `.delete` |
| GET | `/api/v1/iam/access?kind=&service=` | `iam.access.list`: the catalog (read-only) |
| GET | `/api/v1/iam/audit?actor=&target=&action=&from=&to=&cursor=` | `iam.audit.list` |

Groups and roles can't be deleted while they have members or grants (`409`); there is no hard delete of anything referenced by the audit log.

## 9. Observability

Events follow the catalog format in `.claude/rules/observability-logging.md`, and are added to it.

| Event | Level | When |
| :--- | :--- | :--- |
| `iam.login` | info / warn | success / failure (`reason`: `invalid_credentials`, `locked`, `disabled`) |
| `iam.authz` | warn | denied (`access`, `reason`: `not_granted`, `idle_timeout`) |
| `iam.change` | info | every admin change (`action`, `target_type`, `target_id`, `actor`) |
| `iam.cache` | error | Redis update after a grant failed (`reason`: `stale_grant`), or before a removal failed |
| `iam.audit_verify` | info / error | chain verified / break found (`id`) |
| `iam.catalog` | info / error | synced / sync failed |

**Alerts** (Grafana, provisioned like the others, with lines in `make check-alerts`):

| Rule | Severity | Expression (sketch) |
| :--- | :--- | :--- |
| `iam-audit-chain-broken` | page | any `iam.audit_verify` `failure` in 15 min |
| `iam-login-brute-force` | ticket | > 50 `iam.login` `invalid_credentials` in 5 min |
| `iam-privileged-grant` | ticket | any `iam.change` that grants a privileged role |
| `iam-denied-spike` | ticket | > 100 `iam.authz` `denied` in 5 min |

**Dashboard:** an `iam.json` with logins and failures, lockouts, denials by access code, admin changes, cache errors.

## 10. Migration and rollout

| Milestone | What | Done when |
| :--- | :--- | :--- |
| **M1** Schema and AuthN | Schema `iam` with the new tables; catalog and seed; data migration: `role = 'ops'` → `operations`, every user → `customers`. *Amended:* `user_role_changes` is kept, frozen, rather than copied; the audit chain starts with one `iam.migrated` row. iam-api serves the AuthN routes with 6 h sessions. | All of auth-api's tests pass against iam-api. |
| **M2** Guard | `internal/iam/guard`, the catalog tests, `iam:access` sets. ledger-api user routes and the console move to the guard; the console's proxy points at iam-api. auth-api leaves compose; `users.role` and `grant-role` are dropped. | Today's smoke tests (`smoke`, `smoke-console`) pass unchanged; an ops user is refused once removed from `operations`, on the next request. |
| **M3** Admin and accountability | Admin API, audit chain and verifier, lockout, idle timeout, alerts, dashboard. | §12 passes, including the mutation checks. |
| **M4** Console screens | Users, groups, roles and audit screens in the revamped console; menu from `/api/v1/iam/me`. | Starts with the UI revamp (plan Task M4.1). |
| **M5** Maker-checker | **Postponed** (Q5). Pending changes table and approval flow for privileged grants. | |

**Sessions at cutover:** existing tokens are valid for at most an hour and have no `iam:access` set. The guard treats a missing set as "no access" (`403`), so users log in once after the switch. That's acceptable for a playground and simpler than backfilling sets.

## 11. Open questions

| # | Question | Recommended |
| :--- | :--- | :--- |
| **Q1** | One service that replaces auth-api, or keep auth-api for AuthN and add an AuthZ-only service? | **Replace** (§3): one owner of users and one audit chain. |
| **Q2** | Can a user be in more than one group? | **Yes** (`user_groups`); access is the union. |
| **Q3** | The 6 h is absolute. Add an idle timeout? | **Yes, 30 min**, refreshed at most once a minute. |
| **Q4** | When access is removed, update live (§6.4), or log the affected users out? | **Update live**; disable and password change still log out. |
| **Q5** | Maker-checker (second admin approves) for privileged grants? | **Postponed** (decided 2026-12-05). Privileged grants take effect at once; the `iam-privileged-grant` ticket alert is the only control. |
| **Q6** | MFA, SSO, password reset? | **Out of scope** for now. |
| **Q7** | Move ledger-api's service callers (payments, payout, fraud) into IAM as machine principals? | **Not now**; their config tokens already have per-operation grants. |
| **Q8** | Self-registration joins `customers` automatically? | **Yes**, as today's default `user` role. |
| **Q9** | Lockout: 5 failures, 15 min? | **Yes.** Counted per user; per-IP limits are left to the edge. *Amended 2026-12-08 (phase H):* iam-api also limits failed logins per client address (default 20 in 10 min, `429 too_many_attempts`), in addition to any limit at the edge. |

## 12. Testing

Follows the repo's rules: TDD, isolated compose projects, real output in each PR's test evidence.

| Area | Tests |
| :--- | :--- |
| **AuthN** | auth-api's existing unit and integration tests, moved; 6 h TTL; idle timeout; lockout at the 5th failure and reset after success; disabled user refused with the same error as a wrong password. |
| **AuthZ** | Guard: allowed, `403` without the code, `401` without a session or when idle, `503` (not `200`) when Redis is down. Effective-access query against the seed (each group's expected codes). Expired membership removed from the cache by the job. |
| **Catalog** | Every service's router walk; every SPA route has a page code; every page's API codes are granted with it; `sync-catalog --check` in CI. |
| **Ordering** | Fault injection, as in the ledger tests: Redis fails before a removal → database unchanged, `503`; Redis fails after a grant → database has it, cache doesn't, `iam.cache` logged; never the other way round. |
| **Accountability** | Every admin endpoint writes exactly one `audit_log` row with actor, reason, before and after; the trigger refuses `UPDATE`, `DELETE`, `TRUNCATE`; `verify-audit` passes on a clean chain and finds an edited row (edited as the superuser in the test). |
| **Rules** | Self change refused; last admin protected; reason required. |
| **Mutation checks** | Remove the guard from one route → the router-walk test fails; make the guard fail open on a Redis error → the `503` test fails; write Redis before the database on a grant → the ordering test fails. |
| **Load** | Login throughput with the audit chain lock (§7.1); guard latency added to ledger-api's p99 (target under 1 ms). |
