# Money-out configuration

Every environment variable the money-out services read, with its default in the code and what it decides. A service checks its whole configuration at startup: a missing required value or a bad one is logged as `app.lifecycle` `config_invalid` (every problem at once), and the process exits non-zero.

- **Default** is the value used when the variable is unset. *required* means there is none.
- **Compose** is what `docker-compose.yml` sets, when it differs from the default. Tokens and secrets there are dev values; `.env.example` lists them.
- **Durations** use Go's form: `500ms`, `5s`, `30m`, `24h`. Each must be positive.
- **Never logged:** tokens, token files' contents, signing keys, database URLs.

The routes are in [`openapi/`](openapi/) (lint them with `make lint-openapi`; CI runs the same command on every change to them, `.github/workflows/lint-openapi.yml`), the design in [ARCHITECTURE.md](ARCHITECTURE.md), and operating procedures in [RUNBOOK.md](RUNBOOK.md).

## money-out-middleware (MOM)

### Core

| Variable | Default | Compose | Meaning |
| :--- | :--- | :--- | :--- |
| `MOM_HTTP_ADDR` | `:8085` | | Listen address of the read-only ops API, `/healthz` and `/readyz`. |
| `MOM_DATABASE_URL` | *required* | the `money_out` database | MOM's own database, separate from the core's. |
| `MOM_CLIENTS` | *required* | `ops` (token `dev-ops-token`) | Who may call the ops API: `id:sha256hex;id:sha256hex`, the hex SHA-256 of each bearer token. Duplicate ids or hashes are refused. |
| `MOM_CONSUMER_GROUP` | `money-out-middleware` | | Consumer group on `money-out.commands.v1` (the `do_transfer` commands). |
| `MOM_BANK_EVENTS_GROUP` | `money-out-middleware-bank-events` | | Consumer group on `money-out.bank-events.v1` (async bank statuses). |
| `MOM_CORE_ACKS_GROUP` | `money-out-middleware-core-acks` | | Consumer group on `money-out.core-acks.v1` (the core's acknowledgements). |
| `MOM_ROUTING_FILE` | `config/money-out/routing.yaml` | `/etc/money-out/routing.yaml` | The routing rules (P§3.1). A bad file at startup stops the process; a bad change while running is logged as `transfer.routing_config` `invalid_config` and the last good rules stay. |
| `MOM_ROUTING_RELOAD` | `5s` | | How often the routing file is checked for a change. |
| `MOM_ROUTING_MODE` | `v1` | `${MOM_ROUTING_MODE:-active}` (e2e: `E2E_ROUTING_MODE`, also `active` by default) | Which routing engine acts (orchestrator O2.3, T§8.5). The compose stack and the e2e suite run `active` since the end of O2 (Q11); the binary's own default stays `v1`, so a deployment that doesn't set it keeps routing v1, and `v1` is the way back (RUNBOOK §3c). `v1`: routing v1 alone, derived from the file (below). `shadow`: routing v1 acts, and the engine v2 routes every transfer too: its decision is stored as the transfer's `routing_shadow` (`GET /transfers/{id}`), and `transfer.route` carries `shadow_diff` and the v2 first route. `active`: the engine v2 acts, and its decision v2 is the transfer's `routing`; at each failover it ranks again the routes not yet tried, with the health of that moment, appended to the transfer's `reroutes` (`transfer.reroute`, O2.4). Each transfer records the mode it was routed in (`routing_mode`). Both engines read the same file, reloaded together. Anything else stops the process. |
| `MOM_HEALTH_INTERVAL` | `10s` | | How often the leader job `route_stats` folds new attempt outcomes into `route_stats`, and every instance reloads its route health snapshot (orchestrator O1.3). Health is up to about two intervals old. |
| `MOM_HEALTH_WINDOW` | `5m` | | The recent period each route's success and `UNKNOWN` rates, latency percentiles and state are judged over; at least `1m` (rows are per minute). A version 2 `routing.yaml`'s `health.window` overrides it. Each route's state is shared through `route_health` (orchestrator O2.2); routing acts on drains now and on `degraded` from O5.1. |
| `MOM_POLICY_RELOAD` | `5s` | | How often every instance rereads the client routing policies (`client_policies`, orchestrator O4.1, T§7.2). A `policy add` or `policy retire` also sends `NOTIFY policy_changed`, which makes every instance reload at once (within about a second); the interval is the fallback when that connection is lost. A failed reload keeps the last policies and is logged once per outage (`dependency.call`, `operation` `policy_reload`). The engine v2 applies them (filter `client_policy` and scorer `preference`, O4.2); routing v1 doesn't. |
| `MOM_DEFER_RECHECK` | `30s` | | How often a transfer waiting for its client's hard pin (orchestrator O4.3, T§9.4) looks for a route again: the dispatcher runs the engine v2 for it at most this long after the last look, and never later than the transfer's `sla_deadline`, when it fails. A shorter value finds a returning route sooner at the cost of more routing work. The e2e stack uses `1s`. |
| `MOM_POLICY_MAX_DAYS` | `90` | | The furthest a policy's `--valid-until` may be from now, in days (1–366). Every policy expires: an ad-hoc request is added again when it's still needed (T§7.1). |

### The routing file (`MOM_ROUTING_FILE`)

**Version 2** (orchestrator T§10.3; `config/money-out/routing.yaml` since O2.2, one file, decided 2026-12-11). The whole file is validated before use, and every problem is reported. ARCHITECTURE §4 and §5 say what each part does; this is where each key is.

| Key | What it sets |
| :--- | :--- |
| `version` | `2` (or `1`, below) |
| `currency` | The one currency the file prices and limits in (`IDR`) |
| `rail_order` | The rails, in the order candidates are built (and routing v1's order) |
| `bank_middlewares[]` | The routes: each bank middleware and its rails (table below) |
| `limits.<rail>` | `{min, max}` amount per rail, in `currency` (`amount_rail_limits`; P§3.1: above BIFAST's 250,000,000 → SKNBI/RTGS) |
| `windows.<rail>` | `{open, close, weekdays_only}` WIB (`rail_window`; outside it the route is closed, `CUTOFF` when nothing else is left) |
| `service_classes.<class>` | Per class (table below) |
| `pricing.<bank_middleware>.<rail>` | The route's fee (**Pricing**, below) |
| `health` | Route state thresholds: `window`, `min_calls`, `prior_weight` (the declared SLA's weight in calls, for `risk`), `degraded.{success_below, unknown_above, latency_above}`, `recover_margin`, `late_event_quarantine` (how long a late event keeps its route `degraded`, default `30m`, O5.1). They feed `GET /routes/health` in every mode |
| `distribution` | `{max_share, exploration, recovery_ramp}` (O5.6, T§9.6; engine v2 only; absent: off). `max_share` in [0, 1] (0 or 1: off) keeps the first route at about that share of the window's calls among the transfer's candidates while another healthy route remains, once they reach `health.min_calls`; `exploration` in [0, 0.5] sends that share to a healthy route that isn't first; `recovery_ramp` (increasing steps in (0, 1)) is the share a route back from degraded or down keeps, a step per `health.window`. Draws come from the transfer id; nothing moves under a client policy or a hint, or at a failover. Shipped: `{max_share: 0.7, exploration: 0.02, recovery_ramp: [0.05, 0.25, 0.5]}`; the e2e file has none |
| `filters` | The filters, in order: `bmw_enabled`, `rail_capability`, `amount_rail_limits`, `rail_window`, `maintenance_window`, `route_drained` (RUNBOOK §3a), `client_policy` (RUNBOOK §3d; after the filters that make a route unusable, before `breaker_open`, O4.2), `route_quota` (O5.6: by today's usage in the instance's snapshot; may leave no route), `breaker_open`, `health_gate` (O5.1: the best route state, then `max_risk`; never the last candidate), `sla_feasible` (O5.2: expected time to final, measured p95 with `min_calls` finals else `declared_sla.p95_final`, against the transfer's `sla_deadline`; a route with neither fits). Those after `rail_window` other than `route_drained` and `breaker_open` run in the engine v2 only |
| `scorers` | `risk` (T§5.4's Beta estimate, prior from `declared_sla`), `speed` (p95 to final against the class target), `cost` (O3.1: 1 − (cost − min) / (max − min) over the decision's candidates; a route over the class's `max_risk` scores 0 and doesn't set the range unless every route is over it; an unpriced route scores 0), `preference` (the home bank; a route a client's soft pin or prefer names, reason `soft_pin` / `client_prefer`, O4.2; then a payout's `routing_hint`, reason `hint`, O4.4) |

**`bank_middlewares[]`:**

| Key | What it sets |
| :--- | :--- |
| `name` | Must match its entry in `MOM_BANK_MIDDLEWARES` |
| `rails` | The rails it carries |
| `home_bank` | The bank code whose customers it reaches by `INTRABANK` (bank B: `014`) |
| `enabled` | `false` is the kill switch (`bmw_enabled`); default `true` |
| `same_node_retries`, `inquiry_lookback_days` | Retries on the same node when a request provably never left (default 2, 0–10), and how far back its inquiries may look (default 31 days, 1–366) |
| `declared_sla` | `{availability, p95_final}`: the prior for `risk` and `speed` until the route has `health.min_calls` calls |
| `maintenance` | `[{weekday, open, close}]` WIB; a close before the open runs past midnight; no weekday is every day (`maintenance_window`) |
| `limits` | `{concurrency, rate_per_s, timeout}` (O5.3, T§9.5; every routing mode): calls in flight to it, transfers and inquiries together (else 16); starts per second (none when absent); one call's bound when shorter than `MOM_BMW_TIMEOUT`, and it must be shorter than `MOM_STALE_DISPATCH`. None may be negative. A transfer that finds no room waits for a later run, or, in `active` mode, takes its next route with room once it was received `MOM_POOL_PATIENCE` ago, or when waiting would miss its class's `target_p95` or its `sla_deadline`; `transfer.bulkhead` is logged when that starts and ends |
| `quota` | `{<rail>: {daily_amount, daily_count}}` (O5.6, T§9.7; either version): a cap per WIB business date, counted in `route_usage_daily` when an attempt is claimed, given back when it never reached the bank. The claim enforces it in every mode (of two claims racing for the last of it, one gets it; the other's transfer takes its next route, `skipped_quota`); `transfer.quota` is logged once per route and date. Its use is prefunded liquidity (RUNBOOK §3i) |

**`service_classes.<class>`:**

| Key | What it sets |
| :--- | :--- |
| `match` | `{min, max}`: the class a transfer without an asked class gets from its amount (`instant` ≤ 250 M, `high_value` above). A class without `match` (`standard`) is only used when asked for |
| `rails` | The class uses only these rails |
| `target_p95` | Its SLI-2 target: stamped on each transfer at intake (`sla_target_ms`) |
| `deadline` | How long after it's received a transfer should be final (`sla_deadline`). In `active` mode the dispatcher doesn't start a same-node retry, a failover or a deferral that couldn't finish by it, and fails a transfer whose deadline passes with no attempt open (never one with an attempt open). Only a duration: TRD §10.3's time of day (`"15:00"`) and `window_close` aren't supported |
| `max_risk` | The risk above which `health_gate` drops a route while one under it remains, and `cost` gives no credit |
| `weights` | Over the scorers, summing to 1 |
| `inquiry` | Increasing delays between status inquiries of a pending or `UNKNOWN` attempt, from its first answer, the last one repeated (O5.4); without it, `MOM_INQUIRY_INTERVAL` |
| `deferrable` | O5.5, Q7: with no route left because every route that could take it is closed by a window or maintenance, the transfer waits in `ROUTED` until one opens, if one opens early enough to finish by its `deadline`; else it fails `CUTOFF` at once, as a non-deferrable class always does (`active` mode) |

**Pricing** (orchestrator T§6.1, O3.1; version 2 only): `pricing.<bank_middleware>.<rail>` is the route's fee per transfer in `currency`'s minor units: `{flat: N}`, or `{percent_bp: N, min: N, max: N}` (basis points of the amount, rounded down, then clamped; `0` is no bound), with optional `tiers: [{from_month_count: N, flat|percent_bp…}]` (strictly ascending) that replace the fee once the route's count this WIB month reaches `from_month_count`. Every priced route must exist. Each attempt records its route's expected cost (`attempts.expected_cost`), priced on the month's count when it was claimed; the count is `route_usage_daily`, incremented in the transaction that claims the attempt and given back when the attempt fails without reaching the bank. A route without pricing has no expected cost. When a bank middleware reports what the bank charged (`fee` on its result, O3.2), the attempt also records it (`actual_fee`, `fee_currency`), and a success's cost is that fee; a fee in another currency, or one that isn't money, is logged as `transfer.fee` and ignored. The shipped prices are illustrative **(A)**; nothing is charged to a user or booked (Q5). `GET /routes/health` shows each route's pricing and usage, `GET /sla` the cost and SLI-5, and `routing simulate --replay` the change in expected cost (RUNBOOK §3b).

**Routing v1 from a version 2 file.** In `MOM_ROUTING_MODE` `v1` and `shadow` MOM acts on routing v1, derived from the file (`routing.Config.V1Rules`): the filters routing v1 had (`bmw_enabled`, `rail_capability`, `amount_rail_limits`, `rail_window`, `route_drained`, `breaker_open`) in the file's order, every later filter (`maintenance_window`, `client_policy`, `health_gate`, `sla_feasible`, …) left out, and, when `scorers` has `preference`, the home-bank sort `intrabank_preference` before the first of `route_drained` and `breaker_open`; no weights, no class rails, decisions v1. With the shipped file that is exactly the version 1 rules list it replaced, and the golden matrix (`internal/moneyout/routing/testdata/v1-matrix.json`, 2,184 cases) gives the same decisions. The file's `health` thresholds and `maintenance` windows feed the route state (`GET /routes/health`) in either mode; routing v1 acts only on a drain.

**Version 1** (still loaded, for an older file): `rules` lists filters in order, plus `intrabank_preference` (the `home_bank` scorer, orchestrator O2.1); `filters`, `scorers`, `health` and the class fields above are refused in it. A version 1 file makes the same decisions as before the orchestrator, in either mode.

### Dispatch to the bank middlewares

Dispatch, inquiries and the circuit breakers run only when `MOM_BANK_MIDDLEWARES` is set.

| Variable | Default | Compose | Meaning |
| :--- | :--- | :--- | :--- |
| `MOM_BANK_MIDDLEWARES` | empty (no dispatch) | the four `bank-middleware-<a..d>=http://bank-middleware-<x>:8086` | `name=http(s)://host,…`. The names must be the ones the routing file uses. |
| `MOM_SIGNING_KEY` / `MOM_SIGNING_KEY_FILE` | *required with dispatch* | `/keys/mom-signing.key` (made by `money-out-keys-init`) | The Ed25519 seed, base64, that signs every request to a bank middleware (ADR 002). The variable wins over the file. |
| `MOM_SIGNING_KID` | `mom-1` | | The key id sent with each signature. Each bank middleware must have this kid in `MOM_PUBLIC_KEYS`, or every call is a `401`. Change it to rotate keys: publish the new public key to the middlewares first. |
| `MOM_BMW_TIMEOUT` | `25s` | | One call to a bank middleware. No answer in time makes the attempt `UNKNOWN`, then it's inquired; it is never re-sent. A bank middleware's `limits.timeout` in `routing.yaml` can make it shorter for that one (O5.3). |
| `MOM_DISPATCH_WAIT` | `1s` | | How long one dispatcher or inquiries run waits for its calls (orchestrator O5.3). Calls still out after it finish in the background, holding their transfers, so a bank middleware that answers slowly delays only its own transfers; the next run starts on time. The e2e stack uses `200ms`. |
| `MOM_POOL_PATIENCE` | `500ms` | | How long after it is received a transfer waits for its best route's full pool (orchestrator O6.2). After it, in `MOM_ROUTING_MODE=active`, the transfer takes its next route with room: a pool that stays full is a bank answering slowly. Also bounded by the class's `target_p95` and the transfer's `sla_deadline`. The wait counts in SLI-1 (received to the first dispatch, p99 < 2 s), on top of about a second of router and dispatcher runs: with `2s`, the O6.2 run with bank C slow had a decision p99 of 2.2 s. |
| `MOM_STALE_DISPATCH` | `1m` | | A `DISPATCHING` attempt older than this (MOM stopped mid-call) is inquired. Must be longer than `MOM_BMW_TIMEOUT`. Also how long a half-open breaker's probe may stay unanswered. |
| `MOM_INQUIRY_INTERVAL` | `5s` | | How often an `UNKNOWN` or pending attempt is inquired when its class has no `inquiry` schedule in `routing.yaml` (orchestrator O5.4; the shipped file gives `instant` one). |
| `MOM_INQUIRY_FOR` | `30m` | | After this, a transfer still without a final answer goes to `NEEDS_MANUAL_REVIEW` (`transfer.review`). A later final answer still finishes it. |
| `MOM_RETRY_BASE` / `MOM_RETRY_MAX` | `1s` / `30s` | | Backoff for retrying a transfer that provably never left (connection refused) on the same middleware. Max must be at least base. |

### Circuit breakers

One breaker per bank middleware and rail (P§3.3). Failures are connection failures, timeouts, middleware 5xx, `UNKNOWN`, `RAIL_UNAVAILABLE`, `BANK_REJECTED` and `AUTH_ERROR`; a business refusal never counts. While one is open, the routing rule `breaker_open` skips that candidate and the dispatcher checks again before each attempt; inquiries ignore breakers.

| Variable | Default | Meaning |
| :--- | :--- | :--- |
| `MOM_BREAKER_FAILURES` | `5` | Consecutive failures that open it. At least 1. |
| `MOM_BREAKER_ERROR_RATE` | `50` | Opens when failures × 100 / calls in the window reaches this percent. `0` turns the rate rule off. |
| `MOM_BREAKER_MIN_CALLS` | `10` | Calls in the window before the error rate counts. |
| `MOM_BREAKER_WINDOW` | `1m` | The rolling window of the error rate. |
| `MOM_BREAKER_COOLDOWN` | `30s` | Open → half-open. |
| `MOM_BREAKER_PROBES` | `1` | Dispatches allowed at once while half-open. At least 1. |

An operator can force one open or closed: `money-out-middleware breaker` (RUNBOOK).

### Reconciliation (TRD §8)

| Variable | Default | Compose | Meaning |
| :--- | :--- | :--- | :--- |
| `MOM_RECON_AT` | `01:00` | | `HH:MM`, WIB: when the daily run for the previous business day (D−1) starts. `money-out-middleware recon --date` runs one by hand. |
| `MOM_RECON_ACK_AFTER` | `15m` | | Check 2: a terminal transfer the core hasn't acknowledged by then is `core_ack_missing`. |
| `MOM_RECON_STALE_AFTER` | `24h` | | Check 4: an open transfer older than this is listed as `stale`. |
| `MOM_RECON_JOURNAL_SETTLE` | `1m` | | Check 3 skips a row changed more recently than this, so a journal write still in flight isn't a mismatch. |
| `MOM_LEDGER_URL` | empty (core comparison skipped) | `http://ledger-api:8081` | ledger-api, for check 2's comparison with the core's transactions. |
| `MOM_LEDGER_TOKEN` / `MOM_LEDGER_TOKEN_FILE` | *required with `MOM_LEDGER_URL`* | `dev-money-out-token` | ledger-api client `money-out` (read only). The variable wins over the file. |
| `MOM_LEDGER_TIMEOUT` | `5s` | | One call to ledger-api. |

### Shared with the core services

`KAFKA_BROKERS` (default `localhost:9094`; compose `kafka:9092`), `LOG_LEVEL` (`info`), `SERVICE_NAME`, `TRUSTED_PROXIES`, `SHUTDOWN_TIMEOUT` (`15s`), and the outbox's `OUTBOX_POLL_INTERVAL` (`200ms`), `OUTBOX_BATCH_SIZE` (`500`, 1–10000), `OUTBOX_RETENTION` (`72h`), `OUTBOX_PUBLISH_TIMEOUT` (`10s`). They mean what they mean for ledger-worker ([Operations Guide](<../2026-11-10 Operations Guide.md>)).

## payout-adapter

| Variable | Default | Compose | Meaning |
| :--- | :--- | :--- | :--- |
| `PAYOUT_HTTP_ADDR` | `:8087` | | Listen address of `/internal/v1/payouts`, `/healthz` and `/readyz`. |
| `PAYOUT_DATABASE_URL` | *required* | the core database | The core's database (schema `payout`). |
| `PAYOUT_CLIENTS` | *required* | `payments` (token `dev-payments-token`) | Who may request payouts, in `MOM_CLIENTS`' form. The client id also goes to money-out-middleware in each `do_transfer`'s `origin.client_id`, with the `service_class` the caller asked for, if any (orchestrator O1.2). |
| `PAYOUT_ROUTE_HINT_CLIENTS` | none | | The clients (ids from `PAYOUT_CLIENTS`, comma separated) that may send a `routing_hint` on a payout (orchestrator O4.4, T§7.3, Q8). Anyone else's hint is refused with `400 invalid_input` before any money moves. A hint is soft: money-out-middleware's `preference` scorer favours that bank middleware's routes and never uses a route a filter or the client's policies dropped. Each id must be in `PAYOUT_CLIENTS`, or payout-adapter doesn't start. |
| `PAYOUT_LEDGER_URL` | *required* | `http://ledger-api:8081` | ledger-api's internal API: the debit into `payout_clearing`, and the void when a transfer fails. |
| `PAYOUT_LEDGER_TOKEN` / `PAYOUT_LEDGER_TOKEN_FILE` | *required* | `dev-payout-token` | ledger-api client `payout` (debit, void, read). The variable wins over the file. |
| `PAYOUT_LEDGER_TIMEOUT` | `5s` | | One call to ledger-api. |
| `PAYOUT_RESULTS_GROUP` | `payout-adapter-results` | | Consumer group on `money-out.results.v1`. |
| `PAYOUT_RESUME_INTERVAL` | `1s` | | How often debits and voids left unsettled (ledger-api unreachable or pending) are retried. |
| `PAYOUT_RETRY_BASE` / `PAYOUT_RETRY_MAX` | `1s` / `30s` | | Their backoff. Max must be at least base. |
| `PAYOUT_IN_FLIGHT_MAX_AGE` | `2h` | | Money in flight (a payout in `DEBITING`, `REQUESTED` or `RELEASING`) longer than this makes `payout.in_flight` an error and fires alert `money-out-in-flight`. Keep it above MOM's `MOM_INQUIRY_FOR`, so a transfer is parked for ops before it alerts. |
| `PAYOUT_IN_FLIGHT_CHECK` | `1m` | | How often job `payout_in_flight` checks. The alert looks back 5 minutes, so keep it under `5m`. |

Also `KAFKA_BROKERS`, `LOG_LEVEL`, `SERVICE_NAME`, `TRUSTED_PROXIES`, `SHUTDOWN_TIMEOUT` and the `OUTBOX_*` settings, as for MOM.

## Bank middlewares (bank-middleware-a … d)

Every bank middleware shares these. Each bank's own credentials and timing (`BANK_A_*` … `BANK_D_*`) are in its README: [A](../../internal/bankmw/stuba/README.md), [B](../../internal/bankmw/stubb/README.md), [C](../../internal/bankmw/stubc/README.md), [D](../../internal/bankmw/stubd/README.md).

| Variable | Default | Compose | Meaning |
| :--- | :--- | :--- | :--- |
| `BMW_NAME` | the binary's name, `bank-middleware-<x>` | the same | The middleware's name in logs and events. Must match MOM's `MOM_BANK_MIDDLEWARES` entry. |
| `BMW_HTTP_ADDR` | `:8086` | | Listen address. Compose publishes A–D on `127.0.0.1:8181`–`8184`. |
| `MOM_PUBLIC_KEYS` / `MOM_PUBLIC_KEYS_FILE` | *required* | `/keys/mom-public.keys` | MOM's public keys, `kid=base64,…`. A request signed with a kid not listed is refused. During a key rotation list both. The variable wins over the file. |
| `MOM_SIGNATURE_SKEW` | `5m` | | A signed request whose timestamp is further than this from the middleware's clock is refused (`bank.request_verify` `stale`). Each nonce is remembered until its timestamp plus this skew. |
| `BMW_NONCE_CACHE_SIZE` | `100000` | | Replay protection: the nonces seen within the skew. A soft cap: past it the cache grows rather than forget a live nonce, and logs `bank.nonce_cache` `over_cap` once. |
| `BMW_BANK_TIMEOUT` | `20s` | | One call to the bank's API. Keep it below MOM's `MOM_BMW_TIMEOUT`. |
| `KAFKA_BROKERS` | empty | `kafka:9092` for C and D | Where async banks report statuses (`money-out.bank-events.v1`). Required by C and D, which settle asynchronously; A and B don't publish. |

Also `LOG_LEVEL`, `SERVICE_NAME`, `TRUSTED_PROXIES` and `SHUTDOWN_TIMEOUT`.

## Bank simulators (bank-sim-a … d)

Local stand-ins for the four banks, for development and the e2e suite only. `SIM_BANK` (`a`–`d`) picks the bank, and `SIM_<X>_*` hold the credentials the matching middleware's `BANK_<X>_*` must agree with: compose passes the same values to both. They listen on `127.0.0.1:8191`–`8194`.
