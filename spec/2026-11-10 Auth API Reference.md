# Auth API Reference

> **2026-12-05:** auth-api is now **iam-api** (compose service `iam-api`, binary `cmd/iam-api`, log field `service="iam-api"`), on the same port with the same routes ([IAM development plan](<2026-12-05 Development Plan - IAM.md>) M1.1). This page still describes its behaviour; it's rewritten as the IAM API Reference in M3.3.
>
> **M1.5:** tokens last **6 hours** (absolute), with a 30-minute idle key; **5 wrong passwords in 15 minutes lock the account** for 15 minutes; **disabled users** can't log in; and every registration, login, failed login, lockout, logout and password change has a row in the hash-chained `iam.audit_log` ([IAM TRD](<2026-12-05 TRD - IAM (AuthN, AuthZ & Accountability).md>) §5).
>
> **IAM M2.3:** every Bearer route is checked by the guard (`internal/iam/guard`), in one Redis call: the session, its 30-minute idle key, and the route's access code in the user's access set. No token: `401 unauthorized`. An ended, expired or idle session: `401 invalid_token` (with `WWW-Authenticate`). A session without the route's code: `403 forbidden`. Redis down: `503 session_store_unavailable`. The codes are in `internal/iam/catalog`; every customer has the ones below.

auth-api is a Go/Gin authentication service with Redis-backed sessions and a PostgreSQL audit trail. ledger-api's user routes accept the tokens it issues ([Ledger API Reference](<2026-11-10 Ledger API Reference.md>)).

## Routes

| Method | Path | Auth | Body | Success |
| :--- | :--- | :--- | :--- | :--- |
| POST | `/api/v1/auth/register` | – | `{"email","password"}` | `201` user, who also joins the `customers` group |
| POST | `/api/v1/auth/login` | – | `{"email","password"}` | `200 {"access_token","token_type":"Bearer","expires_in":21600,"expires_at"}`. A wrong password, an unknown email, a locked account and a disabled account all get the same `401 invalid_credentials`. `503 session_store_unavailable` when the failure count can't be read or written |
| POST | `/api/v1/auth/logout` | Bearer (`iam.session.logout`) | – | `204` |
| GET | `/api/v1/users/profile` | Bearer (`iam.profile.read`) | – | `200` user |
| PUT | `/api/v1/users/profile` | Bearer (`iam.profile.update`) | `{"full_name"?, "bio"?}` | `200` user |
| PUT | `/api/v1/users/password` | Bearer (`iam.password.change`) | `{"current_password","new_password"}` | `204`, and **every session of the user ends**, this one included. Errors: `403 invalid_credentials` (wrong current password; the token is valid, so not `401`), `400 invalid_request` (new password not 8–72 bytes), `503 session_store_unavailable` (password unchanged) |
| GET | `/healthz`, `/readyz` | – | – | liveness / dependency readiness |

A **user** is `{"id","email","full_name","bio","groups","created_at","updated_at"}`. `groups` lists the codes of the user's unexpired group memberships, sorted (`["customers"]` after registration, `[]` with none). It replaced `role` in IAM M2.4, when `users.role` was dropped (migration 012).

Errors are always `{"error":{"code","message","request_id"}}`.

## How it works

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
- **Login:** the history and audit rows are committed **before** the Redis session, so no usable token exists without an audit record. Then the user's access set `iam:access:<user_id>` (their effective access codes, IAM TRD §6.4) is built, then the session. If either Redis write fails, the history row is immediately marked revoked and the client gets a `500`; the `auth.login` audit row stays (the password check did pass). The access set lives as long as the user's newest session; the guard (IAM M2.2) will check it.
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
- **Disabled users** (`users.status = 'disabled'`) get `401 invalid_credentials` with the right password (logged `disabled`, audited `auth.login_failed`). Disabling is an admin action (IAM M3).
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
