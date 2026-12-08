# Web Console Design: Ledger Trust Monitor

**Status:** implemented (C1–C3, PRs #47–#56); the decisions changed while building are marked *Changed* or *Decided* in place · **Date:** 2026-11-10 · **Framework:** React

## 1. Why

The ledger already copes with hard failures: Redis, Kafka or Postgres going down, a worker dying mid-batch, duplicate requests, frozen accounts. But today the proof sits in Grafana panels, SQL and `report.txt` files. A non-technical person watching a load test or a chaos drill can't see it.

The console is a browser UI that makes that proof visible. **Someone non-technical should leave a test run trusting three things:**

1. **Reliability:** money is handled correctly. Nothing is half-done or applied twice, and the books balance.
2. **Self-healing:** when something breaks, the system recovers by itself.
3. **Traceability and accountability:** every transaction has a permanent, step-by-step record of who did what, and when.

The console also gives end users the basic account pages: register, log in and out, edit their profile and change their password, and see their own balance and history.

## 2. Goals, non-goals, anti-goals

**Goals (MVP):**
- **Monitor screen:** live totals, incident banners in plain language, a live transaction feed with each row labelled by how it was handled, and a self-healing activity feed.
- **Transaction screen:** a timeline of every step, the double entry, and the ids to follow it into the logs.
- **Accounts screen:** a list of accounts with balances and status, linking to their transactions.
- **Auth pages:** register, login, logout, profile (`full_name`, `bio`) and password change.
- **My account:** the logged-in user's balance and paged history, plus demo actions to open an account and add or spend demo money.
- One `make up` starts it, with no Node.js needed on the host.

**Non-goals (MVP):**
- Writing to the ledger from the ops screens. They only read; the demo actions are on My account.
- Real-time push. Polling every 3 s is enough.
- ~~Auth for the ops screens, beyond binding to 127.0.0.1.~~ *Changed after C3:* the ops screens need a user with the ops role (§7.5).
- Mobile layout, theming, i18n, and accessibility beyond semantic HTML.
- Replacing Grafana for engineers. The console links to it.

**Anti-goals:**
- **Claiming what the system can't prove.** Every reassuring number or label must come from data: the database, the reconciler, or a log event. If the console can't show something, it leaves it out. For example, it can't show per-transaction retry counts (§6.3).
- **Putting a service token in the browser.** Tokens stay in the console's backend.
- **Becoming a second source of truth.** The console stores nothing. Postgres stays the authority, and the logs are the record of what happened.

## 3. Constraints

- **Repo conventions:**
  - Go backends follow `.claude/rules/observability-logging.md`.
  - Every PR carries a Test evidence section (`.claude/rules/pr-test-evidence.md`).
  - Work happens on branches with a PR per step (`.claude/rules/git-workflow.md`).
- **Ownership:** ledger-api owns the ledger schema. Nothing else reads `ledger.*` tables directly.
- **Logs:** they're the only signal source (the observability rule). Loki keeps 7 days of them.
- **No Node.js on the host:** the React build runs in a Docker multi-stage build. Local `npm run dev` is optional.
- **Bind addresses:** every published port binds to 127.0.0.1.

## 4. Architecture

```
browser (React SPA)
   │  same origin, http://localhost:8090
   ▼
ledger-console (new Go service: serves the built SPA + /console/api/*)
   ├──► api (auth-api)       register, login, logout, profile, password
   ├──► ledger-api /api/v1/ledger/*      user routes, with the user's own token
   ├──► ledger-api /internal/v1/*        read-only ops routes, with the console's read token
   │                                     (and onboarding/payments tokens for demo actions only)
   └──► Loki /loki/api/v1/query*         recovery, incident and reconciler signals
```

**Why a small Go backend in front of the SPA,** rather than the SPA calling the services directly:
- **Tokens:** it keeps the service tokens out of the browser.
- **Merging sources:** it combines Postgres-backed ledger data with Loki signals into one response per screen. Writing LogQL in the browser would be fragile.
- **Same origin:** with one origin there's no CORS setup on auth-api or ledger-api.
- **One place for display rules:** the labels and the plain-language text live in tested Go code.

**`ledger-console`:**
- `cmd/ledger-console` and `internal/console`, built by the existing `Dockerfile` (`CMD=ledger-console`) with a `healthcheck` subcommand.
- It serves the SPA's static files, built in a Node stage and copied into the image. The `Dockerfile` gains an optional web build stage, or the console gets its own `Dockerfile.console`.
- Compose service `ledger-console`, published at `127.0.0.1:8090`, with label `logging: alloy` and `SERVICE_NAME=ledger-console`.

**SPA** (`web/`):
- **Stack:** React 19 with TypeScript, built with Vite.
- **Libraries:** React Router for pages and TanStack Query for fetching and polling.
- **Styling** (since IAM M4.1, replacing C3's one plain stylesheet, `web/src/styles.css`): Tailwind CSS v4 through `@tailwindcss/vite`, and shadcn/ui components copied into `web/src/components/ui/` as source, not a dependency. The theme tokens are mockup v2's, in `web/src/index.css`: the neutral "zinc" base, `--radius: 0.625rem`, light and dark.
  - **Tones are named classes** (`chip`, `c-ok`, `c-rec`, `c-rej`, `c-warn`, `c-bad`, `good`, `bad`, `banner resolved`, the timeline's step kinds), defined with `@apply` in `index.css`. They carry meaning (how a transaction was handled), so the screens and tests use them rather than colour utilities.
  - **The CSP stays `default-src 'self'`.** Tailwind builds one static CSS file. Nothing injects a `<style>` element at runtime: that rules out Radix Dialog's scroll lock, so dialogs use the native `<dialog>`. The dark theme is set by `web/src/lib/theme.ts`, imported first by `main.tsx`, not by an inline script. `web/src/lib/csp.test.ts` checks `index.html`.
  - **Layout:** a sidebar with the menu in groups (Operations: Monitor, Transactions, Accounts; Access: Users, Groups, Roles, Audit log, Access catalog; You: My account), the user's block with Profile, their groups, when the session ends, and Log out, and a header with a breadcrumb and the light/dark toggle (remembered in `localStorage`).
- **What a user sees** (since IAM M4.2): the menu and every screen follow the page codes in `GET /api/v1/iam/me` (relayed at `/console/api/iam/me`). A menu item is shown only with its page code, and a screen opened without it shows who grants it instead (`RequirePage`), without mounting the screen or calling its APIs. This is for the menu, not for security: every API call is checked by the guard (IAM TRD §6.3). It replaced the group check `isOps` and `RequireOps`.
- **Tests:** Vitest and React Testing Library.

## 5. Screens

The reviewed mockup, [`mockups/2026-11-10 console-monitor-v1.html`](mockups/2026-11-10%20console-monitor-v1.html) (open it in a browser), is the baseline: Monitor and Transaction detail, with numbers from the chaos drills. Changes from it are noted. The look follows [`mockups/2026-12-05 console-monitor-v2.html`](mockups/2026-12-05%20console-monitor-v2.html) since IAM M4.1: the same screens and content, in Tailwind and shadcn/ui.

### 5.1 Monitor (`/`)

**Tiles, for the last 10 minutes** (*decided in C3.1:* a fixed window, no selector in the MVP; §6.4):
- **Transactions:** a count, and the rate.
- **Handled correctly:** the TRD success ratio, `1 − (5xx + processing_timeout) / valid requests`. *Change from the mockup:* the mockup's sub-line "0 lost · 0 duplicated" is dropped, because the server can't prove it live. Instead it shows "0 stuck · 0 timed out".
- **Needed recovery:** transactions the sweeper completed, plus requests refused during an incident. The sub-line says whether everything has since completed: "0 still pending".
- **Books balanced:** the last reconciler result (clean, or N mismatches) and how long ago it ran.
- **Events to Kafka:** pending outbox rows and the age of the oldest.

**Incident banners:** one per detected incident (§6.4).
- **While active:** yellow, with the plain-language effect and what the system is doing about it.
- **When resolved:** green, with the duration and the outcome.

**Live transactions:** the newest 50 by last change, filterable by label (§6.2). Each row shows:
- time, account (short id), type, amount, label;
- a one-line "what happened";
- a click-through to the transaction screen.

*Change from the mockup:* there's no per-transaction "Retried" label, because retries aren't linked to transactions (§6.3).

**How it was handled:** bars per label for the window.

**Self-healing activity:** the newest 20 recovery events (§6.4), in plain language.

*Decided in C3.2:*
- **"0 stuck"** means no PENDING or PROCESSING payment is older than 60 s (NFR-7), from the age of the oldest one. Otherwise the tile reads "3 pending, oldest 1 min 35 s".
- **Without the log signals** (Loki unreachable), a note says so at the top. Values that only the logs know (recoveries, refusals, the reconciler's result) read "unknown", not 0. No incident banners or self-healing lines are shown. The tiles, feed and bars from the ledger's own data still render.
- **Refreshing:** every 3 s while the tab is visible; a failed refresh keeps the last answer on screen, with the error above it.

### 5.2 Transaction (`/transactions/:id`)

- **Header:** type, amount, account, label.
- **Timeline:** every event of the transaction stream, each with its time and its actor (`requested_by`, or the sweeper). *Built in #55:*
  - **Processing and the final state** are written together by Tx2. They name the requesting client, or "recovery job, ledger-worker" when a `ledger.recover` line names the transaction. Without the logs, they say the logs can't tell which.
  - **A reversal** names the void's requester.
  - **The steps from the logs** name the outbox relay, fraud-engine or the reconciler. The time of each step comes from the event's `occurred_at`. The steps come from three places:
  - **The ledger:** the transaction's events (Requested, Processing, Settled, Failed, Voided).
  - **The logs:**
    - the sweeper's `ledger.recover`, when it completed the transaction;
    - the fraud engine's `fraud.decision`, if a freeze followed.
  - **Derived:**
    - the outbox publish time;
    - "verified by the reconciler" when a clean `ledger.reconcile` run finished after the transaction settled.
- **Double entry:** the journal lines (ledger, debit or credit, amount), with the totals shown equal.
- **Traceability:**
  - the transaction id;
  - the trace id, with a link to Grafana Explore filtered by it;
  - `requested_by`;
  - for a VOID or a voided transaction, the original or the void, linked.
- **Never shown:** `reference` and `metadata`, which are caller-supplied free text (TRD §11).

*Decided in C3.3:*
- **Double entry in plain words:** the two signed lines are shown as "money in" and "money out" per ledger, with the totals and a line saying they're equal. If they ever weren't, the screen says so in red.
- **The Grafana link** uses `CONSOLE_GRAFANA_URL`, Grafana as the browser reaches it (default `http://localhost:3000` in compose). It opens Explore on every service's lines containing the trace id, from a minute before the transaction to 30 minutes after its last change. There's no link without the setting or a well-formed trace id.
- **A voided original links to its void** (from its `TransactionVoided` event), and a void links to its original.
- The timeline refreshes every 5 s while the transaction is still in progress.

### 5.3 Accounts (`/accounts`, `/accounts/:id`)

A paged list of accounts showing short id, status (ACTIVE or FROZEN), balance per currency, and last activity. An account's page shows its balances, its status history (frozen and unfrozen, by whom, under which rule) and its transactions.

*Decided in C3.3:* the list shows when the account was opened instead of its last activity, which ledger-api's account list doesn't carry (a per-row query would be needed). The status history is the account's event stream, newest first; the freeze reason an operator typed is never in it. Transactions page 20 at a time, labelled like the Monitor's feed. Without the log signals, the Transactions list and the account page say that recovered transactions show as Normal (the recovery is known only from the logs); the outcome from the ledger is still correct.

### 5.4 Auth and My account (`/login`, `/register`, `/profile`, `/me`)

- **Register, login, logout:** these call auth-api. The token is held in memory and in `sessionStorage`, so it's cleared when the tab closes. It's sent only to the console's own `/console/api/auth/*` and `/console/api/me/*`.
  - *Added in C2.2:* when a session ends (a 401, a password change, a logout), the message for the login page is kept as a one-time notice in `sessionStorage`. Clearing the token re-renders at once, and a page's `RequireAuth` can redirect before the caller's own navigation lands, which would otherwise drop the message.
  - *Changed (#61):* auth-api records the login IP in `auth_token_history`. Through the console, that used to be the console container's address. Now the console sends the browser's address as `X-Console-Client-IP`, vouched for with `X-Console-Token` (`CONSOLE_PROXY_TOKEN`, shared by both services). auth-api trusts the address only when the token matches. Two things make the address hard to forge:
    - the console forwards only allow-listed headers, so a browser can't send either header itself;
    - trusting the compose network by address wouldn't do: anything reaching auth-api from the host arrives from the Docker gateway.

    Under Docker Desktop, the address the console sees for a local browser is the Docker VM's gateway, not `127.0.0.1`.
- **Profile:** edit `full_name` and `bio`, and change the password (§7.1). After a password change, every session ends and the user logs in again.
- **My account:**
  - **Before an account exists:** an "Open my account" button.
  - **After:**
    - the balance;
    - paged history from the user routes;
    - **Demo actions** (§7.3): "Add demo money" (a credit) and "Spend" (a debit).

  Four top-ups within 5 minutes trigger the real fraud freeze, so the demo shows it end to end.

### 5.5 Access (`/iam/*`, added in IAM M4.3–M4.5)

The **Access** group of the sidebar is for `auditors` (read) and `iam-admins` (read and change); `super-admins` see it too. It's a client of iam-api's admin API, relayed by the console at `/console/api/iam/*` (§7.5, IAM API Reference §1). iam-api's guard decides every call. The screens hide a control the user can't use (its API code isn't in `GET /iam/me`'s `access.api`), but they enforce nothing.

| Screen | Path | Shows | Changes (IAM admins) |
| :--- | :--- | :--- | :--- |
| Users | `/iam/users` | Search by email or name, group and status filters; 100 a page, **Load more** | – |
| User | `/iam/users/:id` | Status and dates; memberships with their expiry ("expires in 12 days", expired greyed out), who granted them and why; the effective access by kind, each code with the group and role it comes from | Disable or Enable, End sessions, Add to group (optional expiry), Change expiry, Remove |
| Groups | `/iam/groups` | Name, code, members, roles; **Privileged** when a group holds a privileged role | New group |
| Group | `/iam/groups/:id` | Members and roles | Edit, Add member (found by email or name), Change expiry, Remove, Add role, Remove role |
| Roles | `/iam/roles` | Name, code, **Privileged**, entries, groups | New role (privileged is fixed at creation) |
| Role | `/iam/roles/:id` | The access entries, one table per service and kind; the groups holding it | Edit, Grant access (a picker over the live catalog), Revoke. `super-admin` is read only: the catalog sync grants it every entry |
| Audit log | `/iam/audit` | Newest first, 100 a page; filters actor, target, action, from, to; a row expands to `before`, `after` and the request id | – |
| Access catalog | `/iam/access` | Every entry: code, kind, service, route or path, description; filters by text, kind, service, live or retired | – |

**Decisions:**
- **One reason dialog for every change.** It asks for a reason of 10–500 characters after trimming (the server's rule, counted in characters), with a counter, and sends the trimmed text. It shows the admin errors as sentences (e.g. `self_change`: "You can't change your own access. Ask another administrator to make this change."), except a `409 conflict` on create, which shows on the code field. A `{"cache":"stale"}` answer keeps the dialog open to say that logged-in users get the change at their next login. Removals say what they do: "…loses its access on their next request".
- **Checked before sending:** an expiry must be in the future and at most 90 days away (entered in local time, sent as RFC 3339); a new code must be 2–50 lower-case letters, digits or dashes; a name must be 1–100 characters; an audit `actor` must be a user id, `system`, `cli` or `anonymous`. iam-api checks them all again.
- **Privileged grants warn first.** Adding a privileged role to a group, adding a member to a group that holds one, or granting an entry to a privileged role raises the `iam-privileged-grant` ticket. The dialog says so before the change is sent. It doesn't block: maker-checker is postponed (IAM plan M5).
- **Filters live in the address** (Users, Audit log, Access catalog), so a filtered view can be linked to and survives a reload. The user, group and role screens link to the audit log filtered on their target, and the user screen also to the rows the user made. Membership changes target the user, so a group's joins and leaves are on each member's rows.
- **Dialogs are the native `<dialog>`**, styled as shadcn's Dialog: Radix Dialog's scroll lock injects a `<style>` element, which the CSP refuses (§4).

## 6. How transactions are labelled

### 6.1 Sources

| Signal | Source |
| :--- | :--- |
| Status, failure reason, amounts, times | ledger-api read routes (Postgres) |
| Event stream, journal lines | new ledger-api detail route (§7.2) |
| Completed by the sweeper | Loki `ledger.recover` (carries `transaction_id`) |
| Retries answered from the record | Loki `ledger.idempotency` `outcome=success` (no `transaction_id`: totals only) |
| Refusals during an outage | Loki ledger-api access log `status=503` and `ledger.credit`/`ledger.debit` `reason=pg_error` (totals only) |
| Reconciler result | Loki `ledger.reconcile` summaries |
| Outbox backlog | new ledger-api stats route (Postgres) |

### 6.2 Labels

| Label | Rule | "What happened" text (examples) |
| :--- | :--- | :--- |
| **Normal** | SETTLED, no `ledger.recover` for it | "Settled in 3 ms" |
| **Recovered** | Has a `ledger.recover` event, whether it ended SETTLED or FAILED | "Database stopped mid-way; the recovery job completed it after restart" |
| **Rejected** | FAILED, with a business reason: `insufficient_funds`, `account_frozen`, `not_voidable`, `ledger_not_found` | "Insufficient funds; balance unchanged", "Account frozen by the fraud engine" |
| **Reversed** | VOIDED, or a SETTLED VOID | "Original kept; a reversing entry was added" |
| **Timed out** | FAILED `processing_timeout` | "Didn't complete in 15 min; failed safely, nothing moved" (shown red: needs attention) |
| **In progress** | PENDING or PROCESSING | "Processing" (red if older than 60 s, NFR-7) |

### 6.3 What the console can't show (and says so nowhere)

- **Retries per transaction:** a refused attempt never creates a transaction, and replays don't log the transaction id. So retries appear only as totals: "1,097 attempts refused with 'try again', and each retry counts" (*changed in #55:* it used to say "requests", which overstated payments; the chaos harness's `report.txt` counts requests) and "N retries answered from the record, not applied again". *Possible later:* log `transaction_id` on replays.
- **A database outage while it lasts** (*found in #55, open as #67*): the ledger data reads Postgres (the access check reads Redis since IAM M2.3), so the ops screens answer 503 until it's back. The "Database unavailable" banner then shows "in progress" for about 20 s, until the 15 s buckets catch up, and then resolved, with the counts.
- **"0 lost / 0 duplicated" end to end:** that needs the client's own record, which only the chaos harness has. The console shows the server-side guarantees instead: 0 stuck, 0 timed out, and a clean reconciler.

### 6.4 Incidents and self-healing events (from Loki)

*Decided in C3.1:*
- **Windows:** the Monitor's tiles cover the last **10 minutes**, and incidents and self-healing look back **30 minutes**. Longer windows wait for a cheaper source than ledger-api's stats query (plan §5).
- **How incidents are found:** from Loki metric queries counted into 15-second buckets, which stay cheap even when a Redis outage logs 100 warnings a second. The recovery job's completions, leader changes and reconciler summaries come from their (low-volume) log lines.
- **Worker leader changes are self-healing lines, not incident banners.** A killed replica leaves no log line of its own, so there's no start time to show; the replica taking over logs `app.leader acquired`.

| Incident | Starts when | Ends when | Banner while active → when resolved |
| :--- | :--- | :--- | :--- |
| Kafka unavailable | first `outbox.publish` `kafka_unavailable` | `outbox.lag` back under 5 s | "Payments keep working; events are queued and will be delivered" → "N queued events delivered after Kafka recovered (T s)" |
| Database unavailable | first ledger-api 503 `ledger_unavailable` | first 2xx write after it | "Payments are refused with 'try again'; nothing half-done is kept" → "N attempts refused (each retry counts); M payments caught mid-way and completed by the recovery job" |
| Redis unavailable | first ledger-api `dependency.call` `dependency=redis` | none for 30 s | "Payments keep working without the cache, a little slower" → duration |
| Worker leader lost | `app.leader` `connection_lost`, or a replica stops | `app.leader` `acquired` for that job | → "Backup worker took over all jobs in T s" |

**Self-healing feed:**
- `ledger.recover`;
- `app.leader` `acquired` after a loss;
- the outbox draining after a Kafka incident;
- the first successful write after a database incident.

The thresholds above (30 s, 5 s) are starting values for the builder to tune against the recorded drills.

## 7. Backend work

### 7.1 auth-api: password change (new)

- **Route:** `PUT /api/v1/users/password`, Bearer, with body `{"current_password","new_password"}`. It answers `204`, or `403 invalid_credentials` for a wrong current password, `400 invalid_request` (8–72 bytes, as at registration) or `503 session_store_unavailable`. *Changed in C1.1:* `403` rather than `401`, because the caller's token is valid and the console treats any `401` as "session ended"; `invalid_request` is auth-api's existing envelope code (the log reason stays `invalid_input`).
- **Steps:**
  1. Verify the current password with bcrypt, and validate the new one.
  2. Compute the new hash.
  3. End **every** session of the user. If this fails, the password stays unchanged.
  4. Write the hash.
  5. Stamp the audit rows.

  *Changed in C1.1:* the sessions end before the hash is written, so a Redis failure can't leave a changed password with old sessions alive.
- **Session index:** ending every session needs a per-user index. A Redis set `session:user:<user_id>` of token hashes is added to on login and removed from on logout, with a TTL kept at least as long as the newest session's. Ending them all then means:
  - deleting each `session:auth:<hash>` and the set;
  - setting `revoked_at` on the user's open `auth_token_history` rows.
- **Logging:** a new catalog event `auth.password_change` (C1):
  - success=info, denied=warn, failure=error;
  - reasons `bad_password`, `invalid_input`, `pg_error`, `session_store_error`, `hash_failed`, and partial `audit_revoke_failed` (added in C1.1);
  - an error-level panel in the auth-api dashboard;
  - tests for each path.

### 7.2 ledger-api: read-only ops routes (new; operation `read`)

| Route | Returns |
| :--- | :--- |
| `GET /internal/v1/accounts?limit=&cursor=` | accounts with status and balances, keyset-paged |
| `GET /internal/v1/transactions?limit=&cursor=&status=&type=&since=` | transactions across accounts, newest change first (on the existing `transactions_updated_idx`) |
| `GET /internal/v1/transactions/:id/detail` | the transaction, its event stream (type, version, `occurred_at`, payload without `reference`/`metadata`), its journal lines, and its outbox `published_at` |
| `GET /internal/v1/accounts/:id/transactions?limit=&cursor=` | *Added in C3.3:* the account's transactions, newest first, on the existing `transactions_account_created_idx` (the cross-account list has no account filter) |
| `GET /internal/v1/accounts/:id/events` | the account's event stream (opened, frozen, unfrozen, with actor and rule). *Changed in C1.2:* the freeze and unfreeze `reason` is left out, because it's free text an operator typed |
| `GET /internal/v1/stats?since=` | counts by type, status and failure reason; outbox pending and oldest age; the PENDING count and the oldest age (*changed in C1.2:* PROCESSING is never committed, since Tx2 passes through it inside one database transaction, so it isn't counted) |

These are reads, so they emit no new events; the access log covers them. A new client `console` gets only `read` in `LEDGER_CLIENTS`.

### 7.3 Demo actions

The console holds:
- the `onboarding` token, to open the logged-in user's account. The user's id comes from auth-api's `GET /api/v1/users/profile`, called with the user's own token;
- the `payments` token, for credits and debits on that user's own account, with the account resolved from the user's session. Amounts are capped at IDR 1,000,000 per action.

Each action sends a fresh `Idempotency-Key` per click. Demo actions are on when `CONSOLE_DEMO_ACTIONS=true`, the compose default, and they never act on another user's account.

*Added in C2.3:*
- **Keys:** the console namespaces each click's key as `console:<account_id>:<key>`, and opening uses `console-open-<user_id>`, so a second open returns the same account.
- **Accountability:** each action logs `console.demo_action` with `user_id`, because ledger-api's own events record only `client_id` (`onboarding` / `payments`), not the end user.
- **Defaults:** `CONSOLE_DEMO_ACTIONS` defaults to off in code; compose turns it on.

### 7.4 `ledger-console` API (`/console/api/*`)

| Area | Routes |
| :--- | :--- |
| Auth | `/auth/*`, `/profile`, `/password`: pass-throughs to auth-api |
| My account | `/me/*`: the user routes plus the demo actions |
| Ops | `/ops/monitor`: tiles, incidents, feed, bars and self-healing, in one response (no `window`; §5.1) |
| Ops | `/ops/transactions?…` and `/ops/transactions/:id`: the detail, with the timeline already merged |
| Ops | `/ops/accounts…` |

`/ops/*` responses are cached for 2 s, so many open tabs don't multiply the load on ledger-api and Loki. Every `/ops/*` request needs its access code (§7.5), checked before the cache.

**Logging:** access log; `dependency.call` for failed ledger-api and Loki calls (reasons `timeout`, `refused`, `unknown`); `app.lifecycle`. When Loki is down, the screens still render from ledger-api data, and an "activity signals unavailable" note replaces the log-backed parts.

### 7.5 Access to the ops screens (added after C3)

The ops screens show every customer's balances and transactions, so they need an authenticated, authorized user. Binding to 127.0.0.1 alone doesn't protect them: any local process can read them, and so can a web page through DNS rebinding.

- ~~**Role:** auth-api's `users` gains `role` (`user` by default, or `ops`; migration 007), returned on `GET /api/v1/users/profile`.~~ *Dropped in IAM M2.4* (migration 012): membership in the `operations` group replaced it, and the profile returns `groups` (the group codes) instead.
- ~~**Granting:** only with `auth-api grant-role --email <email> --role ops|user --by <operator>` (`make grant-role EMAIL=… [ROLE=…] [BY=…]`; `BY` defaults to `$USER`). No API route changes a role, so nobody can grant one to themselves.~~ *Replaced in IAM M2.4:* `make superadmin EMAIL=…` makes the first super admin (every access entry); other ops users get the `operations` membership (Operations Guide §6.1, the admin API from IAM M3).
- **Record of grants (until IAM M2.4):** each change was written to `user_role_changes` (append-only, guarded by a trigger) in the same statement as the change: `user_id`, `role`, `previous_role`, `changed_by`, `changed_at`. It also logged `user.role_change` (C1) with `user_id`, `role` and `previous_role`, never the email or `changed_by`. The table is the record that counts: `grant-role` runs in a one-off container that exits before Alloy can discover it, so the log line may never reach Loki.
- ~~**Checking:** `ledger-console` reads the caller's profile from auth-api on every `/console/api/ops/*` request and checks `role = 'ops'`.~~ *Changed in IAM M2.3* (spec/2026-12-05 TRD - IAM §6.2): each of the console's own routes, `/console/api/ops/*` and `/console/api/me/open|credit|debit`, names an access code and is checked by the guard (`internal/iam/guard`) in one Redis call, before the 2 s cache, with no call to iam-api. The ops codes (`console.ops.*`) come with the `ops-viewer` role of the `operations` group. A removed membership or an ended session takes effect on the next request.
  - no token: `401 unauthorized`; an ended, expired or 30-minute-idle session: `401 invalid_token`;
  - a session without the route's code: `403 forbidden`;
  - Redis unreachable: `503 session_store_unavailable` (fails closed).
  - The console refuses to start without Redis configured, so the routes are never served unchecked.
- **Accountability:** a granted request is in the access log with the user's `user_id` and the `access` code. Each refusal is one `iam.authz` event (see the logging catalog).
- **Granting, since IAM M2.4:** ~~the SPA shows the ops screens when the profile's `groups` include `operations` or `super-admins`;~~ *since IAM M4.2 the SPA shows them to a user whose `GET /iam/me` lists their page codes (`page.monitor`, …), which `operations` and `super-admins` hold;* the API checks the access codes those groups hold. Migration 010 gave every existing ops user the `operations` membership before migration 012 dropped `users.role`. `user_role_changes` stays, frozen: nothing writes to it.
- **Host header:** the console answers only requests whose `Host` is in `CONSOLE_ALLOWED_HOSTS` (default `localhost:8090,127.0.0.1:8090`; `*` turns the check off). Others get `403 host_not_allowed` and a `console.access` event; the host they sent isn't logged. This blocks DNS rebinding. `/healthz` and `/readyz` are exempt, for the container healthcheck.
- **SPA:** the ops screens are wrapped in `RequireAuth` and ~~`RequireOps`~~ `RequirePage` (IAM M4.2). A signed-out visitor goes to log in; a user without the page code sees "Ops access needed" and no ops data is fetched. The ops links show in the nav only for users with the page codes.

## 8. Delivery (one PR each)

The [Development Plan](<2026-11-10 Development Plan - Web Console.md>) breaks this into four phases (C1–C4) and nine PRs, with tests and acceptance per PR. Where the two differ, the plan is current.

*As built:*
- **C1:** [#47](https://github.com/dydanz/fintech-ledger-playground/pull/47) (password change) and [#48](https://github.com/dydanz/fintech-ledger-playground/pull/48) (ops read routes).
- **C2:** [#49](https://github.com/dydanz/fintech-ledger-playground/pull/49), [#50](https://github.com/dydanz/fintech-ledger-playground/pull/50) and [#51](https://github.com/dydanz/fintech-ledger-playground/pull/51) (the service, auth pages, My account).
- **C3:** [#52](https://github.com/dydanz/fintech-ledger-playground/pull/52) (labels and incidents), [#53](https://github.com/dydanz/fintech-ledger-playground/pull/53) (Monitor) and [#54](https://github.com/dydanz/fintech-ledger-playground/pull/54) (Transaction, Accounts).
- **After C3:** [#56](https://github.com/dydanz/fintech-ledger-playground/pull/56) (the ops role), plus the follow-ups in [#55](https://github.com/dydanz/fintech-ledger-playground/issues/55) and [#46](https://github.com/dydanz/fintech-ledger-playground/issues/46).

The original list below is kept for reference.

1. `feat/auth-password-change`: §7.1.
2. `feat/ledger-ops-read-routes`: §7.2.
3. `feat/console-skeleton`: `ledger-console` service, SPA scaffold and Docker build, the auth pages and My account with demo actions (§5.4), and `make smoke-console`.
4. `feat/console-monitor`: the labelling and incidents (§6), and the Monitor, Transaction and Accounts screens.
5. Docs: the README and Operations Guide entries, and screenshots of the console during a chaos drill attached to the PR.

## 9. Testing

- **Go:**
  - unit tests for the label and incident rules, using recorded log lines and rows from the chaos drills;
  - integration tests for the new ledger-api routes and the password change;
  - log-event assertions per the observability rule.
- **SPA:** Vitest and React Testing Library for the label chips, the banners and the timeline.
- **End to end:**
  - `make smoke-console`: register, login, open an account, top up, see it on My account and on Monitor;
  - a chaos drill (`FAULT=postgres`) with the console open, with screenshots in the PR.

## 10. Left to the builder

- Component structure, styling details, and the exact copy of the "what happened" texts. Keep them plain and short.
- The page sizes, the polling interval (about 3 s) and the cache TTL.
- How the SPA build is wired into Docker (a stage in the existing `Dockerfile`, or `Dockerfile.console`).
- The exact LogQL, and the incident thresholds in §6.4.

## 11. Decisions made in drafting (for review)

- A Go backend for the console rather than an SPA-only frontend or an nginx proxy (§4).
- Loki as the source of recovery and incident signals, rather than new database columns (§6.1). The ledger stays unchanged.
- Labels drop "Retried" per transaction, and the tiles drop "0 lost / 0 duplicated" (§6.3).
- ~~The ops screens are open to anyone who reaches 127.0.0.1:8090, with no login, for the MVP.~~ *Changed after C3:* they need the ops role, and the console checks the `Host` header (§7.5).
- A password change ends all of the user's sessions, including the current one.
- Demo actions live on My account, on by default in compose, capped per action.
- The browser token is kept in `sessionStorage`. An httpOnly cookie session held by the console backend is a later hardening step.
