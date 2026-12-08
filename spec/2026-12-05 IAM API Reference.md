# IAM API Reference

iam-api is the identity and access service: registration, login and sessions (AuthN), the access each user has and the guard that checks it on every route (AuthZ), the admin API that changes access, and the hash-chained audit trail (accountability). It replaced auth-api in IAM M1.1 (same port `:8080`, same AuthN routes). The design is the [IAM TRD](<2026-12-05 TRD - IAM (AuthN, AuthZ & Accountability).md>) (`T§n`); the build is the [IAM development plan](<2026-12-05 Development Plan - IAM.md>). ledger-api and ledger-console check the same sessions with the same guard ([Ledger API Reference](<2026-11-10 Ledger API Reference.md>)).

Errors are always `{"error":{"code","message","request_id"}}`.

## 1. Routes

Every route except register, login and the health checks needs `Authorization: Bearer <token>` and the route's **access code** in the user's access set (§3). The code is in brackets.

### 1.1 AuthN and profile (T§5)

| Method | Path | Access | Body | Success |
| :--- | :--- | :--- | :--- | :--- |
| POST | `/api/v1/auth/register` | public | `{"email","password"}` | `201` user, who also joins the `customers` group |
| POST | `/api/v1/auth/login` | public | `{"email","password"}` | `200 {"access_token","token_type":"Bearer","expires_in":21600,"expires_at"}`. A wrong password, an unknown email, a locked account and a disabled account all get the same `401 invalid_credentials`. `429 too_many_attempts` with `Retry-After` (seconds) when the client address has `IAM_LOGIN_IP_FAILURES` failed logins (default 20) within `IAM_LOGIN_IP_WINDOW` (default 10 min), whatever the credentials. `503 session_store_unavailable` when a failure count can't be read or written |
| POST | `/api/v1/auth/logout` | `iam.session.logout` | – | `204` |
| GET | `/api/v1/users/profile` | `iam.profile.read` | – | `200` user |
| PUT | `/api/v1/users/profile` | `iam.profile.update` | `{"full_name"?, "bio"?}` | `200` user |
| PUT | `/api/v1/users/password` | `iam.password.change` | `{"current_password","new_password"}` | `204`, and **every session of the user ends**, this one included. Errors: `403 invalid_credentials` (wrong current password; the token is valid, so not `401`), `400 invalid_request` (new password not 8–72 bytes), `503 session_store_unavailable` (password unchanged) |
| GET | `/healthz`, `/readyz` | public | – | liveness / dependency readiness (Postgres and Redis) |

A **user** is `{"id","email","full_name","bio","groups","created_at","updated_at"}`. `groups` lists the codes of the user's unexpired group memberships, sorted (`["customers"]` after registration).

**Through the console.** ledger-console relays every route of §1.2 and §1.3 at the same path under `/console/api/iam` (e.g. `GET /console/api/iam/users` → `GET /api/v1/iam/users`), with the user's own token: iam-api's guard checks it, and its answer comes back unchanged. The lists keep their query string, and a `DELETE` keeps its body and its `?reason=`. If iam-api can't be reached the console answers `503 upstream_unavailable` (IAM M4.2). The console's **Access** screens (Users, Groups, Roles, Audit log, Access catalog; IAM M4.3–M4.5, Web Console Design §5.5) are a client of these routes: they show a write control only when `GET /iam/me` lists its code, send every change with a reason, and show the errors below as sentences.

### 1.2 Self (T§8)

| Method | Path | Access | Success |
| :--- | :--- | :--- | :--- |
| GET | `/api/v1/iam/me` | `iam.me.read` (every customer) | `200 {"user":{"id","email","full_name","status"}, "groups":[{"code","name","expires_at"}], "roles":[codes], "access":{"api":[codes],"pages":[codes]}, "session":{"expires_at","idle_expires_at"}}`. The console builds its menu from `access.pages` |

### 1.3 Admin (T§8)

Reads need `auditor` or `iam-admin`; changes need `iam-admin`. **Every change takes a `"reason"`** of 10–500 characters (a ticket reference or a sentence) in its JSON body; a `DELETE` may send it as `?reason=` instead. The reason goes into the audit row, never into the logs.

| Method | Path | Access | Body | Success |
| :--- | :--- | :--- | :--- | :--- |
| GET | `/api/v1/iam/users?q=&group=&status=&cursor=` | `iam.users.list` | – | `200 {"users":[{"id","email","full_name","status","groups","created_at","disabled_at"}],"next_cursor"?}`. `q` matches email or name; `group` a group code; `status` `active` or `disabled` |
| GET | `/api/v1/iam/users/:id` | `iam.users.get` | – | `200` the summary plus `bio`, `password_changed_at`, `memberships` (`group_id`, `group`, `name`, `expires_at`, `expired`, `granted_by`, `granted_at`, `reason`) and `access` (each effective code with its `kind`, and the `group` and `role` it comes from) |
| POST | `/api/v1/iam/users/:id/disable` | `iam.users.disable` | `{"reason"}` | `204`. Ends every session first, then sets `status = disabled` |
| POST | `/api/v1/iam/users/:id/enable` | `iam.users.enable` | `{"reason"}` | `204` |
| POST | `/api/v1/iam/users/:id/sessions/revoke` | `iam.users.revoke_sessions` | `{"reason"}` | `204`. Ends every session of the user |
| GET | `/api/v1/iam/groups` | `iam.groups.list` | – | `200 {"groups":[{"id","code","name","description","created_by","created_at","members","roles"}]}` |
| POST | `/api/v1/iam/groups` | `iam.groups.create` | `{"code","name","description","reason"}` | `201 {"id","code","name","description"}` |
| GET | `/api/v1/iam/groups/:id` | `iam.groups.get` | – | `200` the summary plus `member_list` (`user_id`, `email`, `full_name`, `status`, `expires_at`, `expired`, `granted_by`, `granted_at`, `reason`) and `role_list` |
| PATCH | `/api/v1/iam/groups/:id` | `iam.groups.update` | `{"name"?,"description"?,"reason"}` | `200` the group |
| PUT | `/api/v1/iam/groups/:id/members/:user_id` | `iam.groups.members.put` | `{"expires_at"?,"reason"}` | `200 {"cache":"fresh"\|"stale"}`. Adds the member, or changes their expiry. `expires_at` (RFC 3339) must be in the future and at most 90 days away; without it the membership is permanent |
| DELETE | `/api/v1/iam/groups/:id/members/:user_id` | `iam.groups.members.delete` | `{"reason"}` | `204` |
| PUT | `/api/v1/iam/groups/:id/roles/:role_id` | `iam.groups.roles.put` | `{"reason"}` | `200 {"cache"}` |
| DELETE | `/api/v1/iam/groups/:id/roles/:role_id` | `iam.groups.roles.delete` | `{"reason"}` | `204` |
| GET | `/api/v1/iam/roles` | `iam.roles.list` | – | `200 {"roles":[{"id","code","name","description","privileged","created_by","created_at","access","groups"}]}` (`access`: how many live entries) |
| POST | `/api/v1/iam/roles` | `iam.roles.create` | `{"code","name","description","privileged"?,"reason"}` | `201 {"id","code","name","description","privileged"}`. `privileged` is fixed at creation |
| GET | `/api/v1/iam/roles/:id` | `iam.roles.get` | – | `200` the summary plus `access_list` (entries with `granted_by`, `granted_at`) and `group_list` |
| PATCH | `/api/v1/iam/roles/:id` | `iam.roles.update` | `{"name"?,"description"?,"reason"}` | `200` the role |
| PUT | `/api/v1/iam/roles/:id/access/:access_id` | `iam.roles.access.put` | `{"reason"}` | `200 {"cache"}` |
| DELETE | `/api/v1/iam/roles/:id/access/:access_id` | `iam.roles.access.delete` | `{"reason"}` | `204` |
| GET | `/api/v1/iam/access?kind=&service=` | `iam.access.list` | – | `200 {"access":[{"id","code","kind","service","method","path","description","retired_at"}]}`: the catalog, read only. `kind` is `api` or `page` |
| GET | `/api/v1/iam/audit?actor=&target=&action=&from=&to=&cursor=` | `iam.audit.list` | – | `200 {"rows":[...],"next_cursor"?}`, newest first, 100 a page (§4) |

**Paging.** The users and audit lists return at most 100 rows and a `next_cursor` when there are more; send it back as `?cursor=` with the same filters. No `next_cursor` means the last page.

**`"cache"`.** An addition commits first, then updates the logged-in users' access sets in Redis. `"stale"` means the change is saved but Redis couldn't be updated: those users get the new access at their next login (§3.3).

**Errors** of the admin routes:

| Status | Code | When |
| :--- | :--- | :--- |
| `400` | `reason_required` | the reason isn't 10–500 characters after trimming |
| `400` | `invalid_request` | a bad body, code, name, description, cursor or filter; an expiry not in the future or more than 90 days away; a retired entry; a change to the `super-admin` role's grants (the catalog sync owns them) |
| `403` | `self_change` | the admin is the target, a member of the group, or a holder of the role (T§7.2) |
| `404` | `not_found` | no such user, group, role, entry or link |
| `409` | `last_admin` | `iam-admins` or `super-admins` would lose its last active member, or its own role |
| `409` | `conflict` | a group or role with that code exists |
| `503` | `session_store_unavailable` | Redis couldn't be updated before a removal, a disable or the end of sessions: **nothing was changed** |
| `503` | `unavailable` | Postgres failed; nothing was changed |

## 2. Groups, roles and access (T§4)

Users get access only through groups: **user → group → role → access entry**. A membership may expire (`expires_at`); an expired one grants nothing.

| Group | Roles | Who |
| :--- | :--- | :--- |
| `customers` | `customer` | every registered user |
| `operations` | `customer`, `ops-viewer` | people who watch the ledger |
| `auditors` | `customer`, `auditor` | people who review access and the audit log |
| `iam-admins` | `customer`, `iam-admin` | people who manage access |
| `super-admins` | `super-admin` | every entry, including later ones; created with `make superadmin` |

`iam-admin` and `super-admin` are **privileged**: granting one takes effect at once and raises the `iam-privileged-grant` ticket alert (maker-checker is postponed, Q5).

**The catalog comes from code** (`internal/iam/catalog`, T§6.3). Each entry is one route (`kind` `api`: service, method, path) or one console page (`kind` `page`), with the roles that get it. iam-api syncs it into `iam.access` at startup and exits if the sync fails; `iam-api sync-catalog --check` prints the diff without changing anything. A test walks every service's routes and fails the build if a route has no entry or an entry has no route.

## 3. AuthZ: the guard (T§6)

### 3.1 One check per request

Every protected route of iam-api, ledger-api (`/api/v1/ledger`) and ledger-console declares its code with `guard.Require(code)`. The guard runs one Lua script in Redis: the session exists with a positive TTL, its idle key hasn't expired (it's pushed back to 30 minutes, at most once a minute), and the code is in `iam:access:<user_id>`. It never reads Postgres.

| Result | Answer | `iam.authz` reason |
| :--- | :--- | :--- |
| no `Authorization: Bearer` | `401 unauthorized` | `missing_token`, `malformed_token` |
| session ended, expired or idle | `401 invalid_token` (with `WWW-Authenticate`) | `invalid_or_expired`, `idle_timeout` |
| live session without an access set | `401 invalid_token`: log in again | `no_access_set` |
| the code isn't in the set | `403 forbidden` | `not_granted` |
| Redis unreachable | `503 session_store_unavailable` (never let through) | `session_store_error` |

### 3.2 The access set

`iam:access:<user_id>` holds the user's effective codes, built from Postgres at login and kept as long as their newest session.

### 3.3 Keeping Redis in step (T§6.4)

| Change | Order | If Redis fails |
| :--- | :--- | :--- |
| **Removes access** (member removed or expired, role removed from a group, entry removed from a role) | lock the affected users, change the database, rebuild their sets in Redis, write the audit row, commit | nothing is committed: `503 session_store_unavailable`. Redis never holds access the database took away |
| **Disables a user or ends their sessions** | end the sessions and drop the set in Redis, then the database and the audit row | nothing changes: `503` |
| **Adds access** | the database and the audit row, commit, then rebuild the sets | the change stands, `"cache":"stale"`: the users get it at their next login |

Only users with a session have a set to rebuild. A role or entry change can reach many users; each set is replaced atomically.

## 4. The audit trail (T§7)

`iam.audit_log` records every registration, login, failed login, lockout, logout, password change, session revoke, admin change, membership expiry and catalog sync. Each row has `id`, `occurred_at`, `actor_user_id` and `actor_kind` (`user`, `system` for the jobs and the catalog sync, `cli` for `make superadmin`, `anonymous` for failed logins), `actor_ip`, `user_agent`, `request_id` (joins the row to the logs), `action`, `target_type`, `target_id`, `before` / `after` (the changed fields only, never a secret), `reason`, `prev_hash` and `hash`.

**Tamper evidence.** `hash = sha256(prev_hash ‖ canonical JSON of the row)`; the first row's `prev_hash` is 64 zeros. Rows are written by one function under a transaction-scoped advisory lock, so the chain has no forks. A trigger refuses `UPDATE`, `DELETE` and `TRUNCATE`.

**Verifying.** `iam-api verify-audit [--from N]` recomputes the chain and names the first bad row. iam-api also runs job `iam_audit_verify` every 10 minutes from the last row it verified (0 at boot); a break logs `iam.audit_verify` `failure` `chain_broken` with the row's `id`, which pages (`iam-audit-chain-broken`).

**`GET /api/v1/iam/audit`** filters: `actor` (a user id, or `system`, `cli`, `anonymous`), `target` (a target id), `action` (e.g. `group.member_added`), `from` / `to` (RFC 3339). Rows come newest first; `next_cursor` is the last row's id.

**Actions** include `auth.login`, `auth.login_failed`, `auth.locked`, `auth.logout`, `user.registered`, `user.password_changed`, `user.disabled`, `user.enabled`, `session.revoked`, `group.created`, `group.updated`, `group.member_added`, `group.member_removed`, `group.member_expired`, `group.role_added`, `group.role_removed`, `role.created`, `role.updated`, `role.access_added`, `role.access_removed`, `catalog.synced`.

## 5. Jobs

Both run inside iam-api with one leader per job across replicas (`internal/worker`, a Postgres advisory lock with a lease).

| Job | Every | Does | Events |
| :--- | :--- | :--- | :--- |
| `iam_membership_expiry` | 1 min | removes memberships past `expires_at` (up to 500 a run), each with the removal order of §3.3 and an audit row `group.member_expired` with actor `system`. The guard already refuses expired access (every access query skips expired rows); this takes it out of the logged-in users' sets and tidies the table. The last-admin rule doesn't apply: the membership has already ended | `iam.change` per removal (`actor` `system`); `iam.expiry` per run that removed or failed |
| `iam_audit_verify` | 10 min | `audit.Verify` from the last verified id | `iam.audit_verify` per run |

## 6. How AuthN works (T§5)

**Tokens.** Login issues a 256-bit random opaque token (base64url). Only its SHA-256 digest is stored anywhere. The token lifetime is fixed at 6 hours (`service.TokenTTL`) and is intentionally not configurable.

**Hot path (Redis).** The session is stored as `session:auth:<sha256(token)>` → `user_id`, with a 21600 s (6 h) TTL.
- **Idle key:** each session also gets `session:idle:<sha256(token)>` with a 30-minute TTL (`session.IdleTimeout`), set in the same Lua call. The guard refuses a session whose idle key has expired (`401 invalid_token`) and pushes it back to 30 minutes on use, at most once a minute. Logout and a password change delete it with the session.
- **Lookups:** the guard runs one Lua script (session, TTL, idle key, access code) and never touches PostgreSQL.
- **TTL:** a key without a positive TTL is rejected, so a session can't outlive its window.
- **Redis down:** the guard returns `503`, not `401`.

The key uses the token's hash rather than the raw token, so a Redis dump or `MONITOR` session doesn't expose usable credentials.

**Cold path (PostgreSQL).** Each login appends an `auth_token_history` row, in the same transaction as its `auth.login` row in `iam.audit_log`, with these columns:
- `user_id`, `token_hash`;
- `login_ip`, `user_agent`;
- `created_at`, `expires_at`, `revoked_at`.

A trigger enforces the append-only contract: `DELETE` and `TRUNCATE` are refused, and the only update allowed is setting `revoked_at` once.

**Ordering and failure handling.**
- **Login:** the history and audit rows are committed **before** the Redis session, so no usable token exists without an audit record. Then the user's access set `iam:access:<user_id>` (their effective access codes, IAM TRD §6.4) is built, then the session. If either Redis write fails, the history row is immediately marked revoked and the client gets a `500`; the `auth.login` audit row stays (the password check did pass). The access set lives as long as the user's newest session; the guard checks it on every request.
- **Logout:**
  - The Redis key is deleted **first**, which makes the token unusable. Then `revoked_at` is set and the `auth.logout` audit row appended, in one transaction.
  - If that audit update fails, the token is already dead, so the client still gets `204`.
  - The failure is logged at `error` level for reconciliation: `audit.revoke`, outcome `partial`, reason `pg_update_failed`, with `token_hash`.
- **Natural expiry:** tokens that expire naturally keep `revoked_at = NULL`. Use `expires_at` to tell them apart.

**Password change and the session index.** Each session is also recorded in a per-user Redis set, `session:user:<user_id>`. The set expires with the user's newest session; `Delete` (logout) removes a session from it. A password change ends every session in the set at once, so a stolen session doesn't outlive the change. The steps, in order:
1. Verify the current password, and validate the new one.
2. Compute the new hash.
3. End every session. If this fails, the password is unchanged (`503`).
4. Write the hash, `password_changed_at` and the `user.password_changed` audit row, in one transaction. If this fails, the user is logged out but the old password still works, which is safe.
5. Stamp `revoked_at` on the user's open audit rows. If this fails, the change still stands, and the gap is logged as `auth.password_change` `partial`.

Logins that wrote their session without being indexed (before this was added) aren't in the set; they expire on their own within their TTL.

**Other hardening.**
- bcrypt, cost 12 by default. Passwords must be 8–72 bytes.
- Logins for unknown emails still run a bcrypt compare and return the same error as a wrong password, so accounts can't be enumerated. Locked and disabled accounts also run the compare and get the same error.
- **Lockout** (`iam:login_fail:<user_id>` in Redis, `session.Lockout`): the 5th wrong password within 15 minutes of the first locks the account for 15 minutes from that 5th failure. A successful login resets the count. Each wrong password is audited (`auth.login_failed`, actor `anonymous`, with the count), and so is the lock (`auth.locked`); attempts on a locked account are only logged (`auth.login` `denied` `locked`), so they can't flood the audit log. Unknown emails are only logged. Counting is per user; per-IP limits are left to the edge. If Redis can't be reached the login is refused (`503`): lockout never silently switches off.
- **Disabled users** (`users.status = 'disabled'`) get `401 invalid_credentials` with the right password (logged `disabled`, audited `auth.login_failed`). Disabling is an admin action (`POST /api/v1/iam/users/:id/disable`).
- Request bodies are capped at 1 MiB.
- `X-Forwarded-For` is ignored unless `TRUSTED_PROXIES` is set.
- `X-Console-Client-IP` is ledger-console's report of the browser's address. It's trusted only with an `X-Console-Token` that matches `CONSOLE_PROXY_TOKEN` (constant-time compare). That address then goes into `auth_token_history` and the access log's `client_ip`. Without a match the headers are ignored and logged as `auth.proxy` `denied`.
- The runtime image is distroless and runs as non-root with a read-only root filesystem.

## Configuration

| Variable | Default | Notes |
| :--- | :--- | :--- |
| `DATABASE_URL` | – (required) | pgx connection string |
| `REDIS_ADDR` / `REDIS_USERNAME` / `REDIS_PASSWORD` / `REDIS_DB` | `localhost:6379` / – / – / `0` | Compose runs Redis with ACL users and the default user off (IAM TRD §6.4): iam-api connects as `iam` (`session:*`, `iam:*`), ledger-api as `ledger`, ledger-console as `guard` (read sessions and access sets, refresh idle keys) and fraud-engine as `fraud`. Each password is `REDIS_<USER>_PASSWORD` in `.env` |
| `HTTP_ADDR` | `:8080` | |
| `BCRYPT_COST` | `12` | |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `TRUSTED_PROXIES` | – | comma-separated CIDRs/IPs |
| `CONSOLE_PROXY_TOKEN` | – (compose: `dev-console-proxy-token`) | shared with ledger-console; empty ignores `X-Console-Client-IP` |
| `SERVICE_NAME` | `iam-api` | value of the `service` log field |
| `SHUTDOWN_TIMEOUT` | `15s` | graceful drain on SIGTERM |
