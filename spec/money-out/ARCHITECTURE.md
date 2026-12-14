# Money-out architecture

How a payout leaves the core engine, reaches a bank and comes back. This document is for engineers working on these services. It describes what the code does; the reasons are in the TRD (`2026-11-25 TRD - Money-Out Bank Transfer.md`, cited as T§) and the ADRs in `adr/`.

Run everything locally with `make up-money-out`. Run the end-to-end suite (P§5's 16 scenarios) with `make test-money-out-e2e`.

## 1. Layering

```mermaid
flowchart LR
    caller([internal caller]) -->|POST /internal/v1/payouts| PA[payout-adapter]
    PA -->|debit / void, client payout| LA[ledger-api]
    LA --> CORE[(core database:<br/>ledger.*, payout.*)]
    PA -->|outbox: money-out.commands.v1| K{{Kafka}}
    K -->|commands| MOM[money-out-middleware]
    MOM --> MDB[(money_out database)]
    MOM -->|signed HTTP| A[bank-middleware-a] & B[bank-middleware-b] & C[bank-middleware-c] & D[bank-middleware-d]
    A --> SA[(Bank-Stub-A)]
    B --> SB[(Bank-Stub-B)]
    C --> SC[(Bank-Stub-C)]
    D --> SD[(Bank-Stub-D)]
    C & D -->|money-out.bank-events.v1| K
    MOM -->|outbox: results, journal| K
    K -->|results| PA
    PA -->|outbox: core-acks| K
    K -->|core-acks| MOM
```

| Service | What it owns | Never does |
| :--- | :--- | :--- |
| **payout-adapter** (`cmd/payout-adapter`, `internal/payout`; `:8087`) | The core's outbound port (T§2.1, H1). A payout is a `DEBIT` into the SYSTEM ledger `payout_clearing`, then one `do_transfer`. It applies results: `SUCCEEDED` makes no entry, `FAILED` voids the debit, and either way it acknowledges. Schema `payout` in the core database. | Touch `ledger.*` directly: it goes through ledger-api like any client. Routing. |
| **money-out-middleware (MOM)** (`cmd/money-out-middleware`, `internal/moneyout/*`; `:8085`) | The idempotency gate, routing, dispatch, retry, failover, inquiry, circuit breakers, the journal and daily reconciliation. Its own database, `money_out`. | Know any bank's API. Every bank-specific value lives in `config/money-out/routing.yaml`. |
| **bank-middleware-&lt;bank&gt;** (`cmd/bank-middleware-*`, `internal/bankmw/stub*`; `:8086`) | One bank's API: auth, signatures, its status codes mapped to the canonical model (each README's table). | Decide failover or retries across banks. Keep money state beyond one call (C keeps its sessions in memory). |
| **bank-simulator** (`cmd/bank-simulator`, `internal/banksim`) | Test-only stand-ins for the four bank contracts, with fault injection. | Run anywhere but locally and in the e2e suite. |

**Contracts between the layers:**
- **Money:** always a decimal string on the wire (`"2500000.00"`) and an `int64` in minor units inside every service. No float touches money.
- **Status:** the canonical statuses are `ACCEPTED`, `PROCESSING`, `SUCCEEDED`, `FAILED` and `UNKNOWN`.
- **Specs:** OpenAPI in `openapi/`, Kafka in `asyncapi.yaml`.

## 2. A transfer's states

```mermaid
stateDiagram-v2
    [*] --> RECEIVED: do_transfer (idempotency gate)
    RECEIVED --> ROUTED: rule chain (candidates)
    RECEIVED --> NEEDS_MANUAL_REVIEW
    ROUTED --> DISPATCHING: claim next candidate
    ROUTED --> FAILED: no candidate (CUTOFF / RAIL_UNAVAILABLE)
    ROUTED --> NEEDS_MANUAL_REVIEW
    DISPATCHING --> ACCEPTED
    DISPATCHING --> PROCESSING
    DISPATCHING --> SUCCEEDED
    DISPATCHING --> UNKNOWN: timeout, 5xx
    DISPATCHING --> ATTEMPT_FAILED
    ACCEPTED --> PROCESSING
    ACCEPTED --> SUCCEEDED
    ACCEPTED --> UNKNOWN
    ACCEPTED --> ATTEMPT_FAILED
    PROCESSING --> SUCCEEDED
    PROCESSING --> UNKNOWN
    PROCESSING --> ATTEMPT_FAILED
    UNKNOWN --> PROCESSING: inquiry
    UNKNOWN --> SUCCEEDED: inquiry
    UNKNOWN --> ATTEMPT_FAILED: inquiry
    ATTEMPT_FAILED --> DISPATCHING: same node (never reached the bank) or next candidate (retry_elsewhere)
    ATTEMPT_FAILED --> FAILED: candidates exhausted, or no retry elsewhere
    DISPATCHING --> NEEDS_MANUAL_REVIEW
    ACCEPTED --> NEEDS_MANUAL_REVIEW
    PROCESSING --> NEEDS_MANUAL_REVIEW
    UNKNOWN --> NEEDS_MANUAL_REVIEW: inquiry deadline
    ATTEMPT_FAILED --> NEEDS_MANUAL_REVIEW
    NEEDS_MANUAL_REVIEW --> SUCCEEDED: final answer (inquiry_deadline) or an operator (resolve)
    NEEDS_MANUAL_REVIEW --> FAILED: final answer (inquiry_deadline) or an operator (resolve)
    SUCCEEDED --> [*]
    FAILED --> [*]
```

The table is `internal/moneyout/transfer`. Any other move is `ErrIllegalTransition`.

**Every change is one transaction.** It does a compare-and-set on `version` (`UPDATE … WHERE version = $n`) and writes a journal event to the outbox, so each transfer's stream on `money-out.journal.v1` is gapless from version 1. Events that change no state still advance the version: `BankStatusReceived`, `CoreAcknowledged`, `ReconExceptionRaised`, `TransferResolved`.

**`SUCCEEDED` and `FAILED` are terminal.** The transaction that enters one also writes the transfer's **one** result to `money-out.results.v1`, and sets `core_ack = pending` until the core acknowledges it.

**A transfer with no route doesn't always fail at once** (orchestrator O5.5, Q7; `active` mode). An `instant` transfer still fails `CUTOFF` (or `RAIL_UNAVAILABLE`) the moment no route is left. A transfer of a class marked `deferrable` in `routing.yaml` (shipped: `standard`, `high_value`) whose routes are all closed by a rail window or their bank's maintenance waits in `ROUTED` instead, the same way a hard pin's deferral does (O4.3): `transfer.defer` `window_closed`, rechecked every `MOM_DEFER_RECHECK`, dispatched once a route opens (`transfer.reroute` `deferral_ended`), or failed `CUTOFF` at its `sla_deadline`. It waits only if a closed route opens again early enough to finish by that deadline (its expected time to final from the opening, O5.2); otherwise it fails at once, as before. With the shipped deadlines, `high_value` (30 min) after RTGS's 15:00 cut-off still fails at once, and a `standard` transfer waits only for a window that opens within its 8 hours.

**`NEEDS_MANUAL_REVIEW` publishes nothing to the core.** Its `review_reason` says why it was parked:
- `inquiry_deadline`: still not final after `MOM_INQUIRY_FOR`. A later final answer finishes it (Q4).
- `late_event`: a bank reported money moving on an attempt MOM had given up on, a possible double payment. It waits for an operator.
- `recon`: reconciliation found a mismatch on a transfer that wasn't final. It waits for an operator.

## 3. Sequences

### 3.1 A synchronous bank (A, B)

```mermaid
sequenceDiagram
    participant PA as payout-adapter
    participant LA as ledger-api
    participant K as Kafka
    participant M as MOM
    participant A as bank-middleware-a
    participant S as Bank-Stub-A
    PA->>LA: POST /accounts/{id}/debits (Idempotency-Key payout:<transfer_id>, counterparty payout_clearing)
    LA-->>PA: 201 SETTLED
    PA->>K: TransferRequested (outbox, same tx as REQUESTED)
    K->>M: do_transfer → RECEIVED → ROUTED
    M->>M: claim: DISPATCHING + attempt (commit)
    M->>A: POST /internal/v1/transfers (Ed25519 signed, request_id)
    A->>S: token, account inquiry, transfer
    S-->>A: 2001800
    A-->>M: SUCCEEDED (bank_reference)
    M->>K: TransferSucceeded on results + journal (same tx as SUCCEEDED)
    K->>PA: TransferSucceeded
    PA->>PA: SUCCEEDED, no core entry (H1)
    PA->>K: TransferAcknowledged DEBIT_FINAL (outbox)
    K->>M: core_ack = done
```

**The call happens only after the transaction that records `DISPATCHING` has committed.** So a crash during the call leaves an attempt that the inquiry job finds (`MOM_STALE_DISPATCH`).

### 3.2 An asynchronous bank (C: multi-ACK with an AAA callback)

```mermaid
sequenceDiagram
    participant M as MOM
    participant C as bank-middleware-c
    participant S as Bank-Stub-C
    participant K as Kafka
    M->>C: POST /internal/v1/transfers
    C->>S: initiate
    S-->>C: INIT_ACCEPTED (bank_session_id)
    C-->>M: ACCEPTED
    S->>C: webhook ACK-1 (session matched)
    C->>K: PROCESSING (bank event)
    C->>S: aaa-verify (AAA hash, HMAC)
    S->>C: webhook ACK-2 (execution token)
    C->>S: execute (once, by the token holder)
    C->>S: status poll
    S-->>C: SETTLED
    C->>K: SUCCEEDED (bank event)
    K->>M: BankStatusReceived → SUCCEEDED
```

**What can go wrong at C, and what happens:**
- **A webhook for no live session is refused (404).** A session matches on `pg_trx_ref`, `bank_session_id`, stage and deadline.
- **A dropped ACK-2 means no token and no execute.** The poll ends the attempt `FAILED OTHER` with retry elsewhere once the bank reports `EXPIRED` (P§5 #9).
- **After a restart, C's sessions are gone.** It never executes them, and MOM's inquiry resolves them (#10).

### 3.3 A timeout, then an inquiry

```mermaid
sequenceDiagram
    participant M as MOM
    participant A as bank-middleware-a
    M->>A: transfer
    Note over A: no answer within BMW_BANK_TIMEOUT
    A-->>M: UNKNOWN (reached_bank: true)
    M->>M: UNKNOWN; next_inquiry_at, inquiry_deadline
    loop the class's inquiry schedule (else every MOM_INQUIRY_INTERVAL) until MOM_INQUIRY_FOR
        M->>A: POST /internal/v1/transfers/status
        A-->>M: UNKNOWN / PROCESSING / SUCCEEDED / FAILED
    end
    M->>M: SUCCEEDED (or FAILED, or NEEDS_MANUAL_REVIEW at the deadline)
```

**Inquiries follow the transfer's class** (orchestrator O5.4, T§9.3). A class's `inquiry` list in `routing.yaml` (e.g. `instant: [2s, 3s, 5s, 10s, 30s, 1m]`) gives the delays between inquiries, added up from the attempt's first answer, the last one repeated: most ambiguous answers resolve within seconds, so the first inquiries come fast and later ones back off to spare a struggling bank. The next inquiry is the first point of that grid after the latest answer, so one that ran late (a full pool, O5.3) doesn't push the rest back. A class without a list, or a version 1 file, inquires every `MOM_INQUIRY_INTERVAL` as before. `MOM_INQUIRY_FOR` still ends inquiries. In every routing mode.

**`UNKNOWN` never fails over:** the money may have moved (P§3.3). Only the bank that has the attempt can answer, and the inquiry never consults a breaker.

### 3.4 Failover

```mermaid
sequenceDiagram
    participant M as MOM
    participant A as bank-middleware-a
    participant C as bank-middleware-c
    M->>A: attempt 1
    A-->>M: FAILED RAIL_UNAVAILABLE (reached_bank: false)
    M->>A: attempt 2 (same node: provably never sent; same_node_retries)
    A-->>M: FAILED RAIL_UNAVAILABLE (reached_bank: false)
    M->>A: attempt 3
    A-->>M: FAILED RAIL_UNAVAILABLE (reached_bank: false)
    M->>C: attempt 4 (retry_elsewhere: next candidate)
    C-->>M: ACCEPTED … SUCCEEDED
```

There are three rules:
- **Same-node retry** only when `reached_bank` is false and the middleware didn't refuse the request itself (a `401` or `400` is never retried on the node).
- **Failover** only on `FAILED` with `retry_elsewhere`.
- **`FAILED`** once the candidates run out.

**Which route the failover takes** (orchestrator O2.4, T§8.4). In `MOM_ROUTING_MODE` `v1` and `shadow`, the next candidate of the stored decision. In `active`, the engine v2 ranks again the routes the transfer hasn't tried, with the health snapshot of that moment (a route that degraded or was drained since routing moves down or drops out), and the next attempt takes the new first route. Each ranking is appended to the transfer's `reroutes` (`GET /transfers/{id}`), journaled as `TransferRerouted` (no state change) and logged as `transfer.reroute`; with nothing left the transfer fails with the attempt's reason, as when the stored list runs out. It happens only after the current attempt's definite failure, under the transfer's row lock, so never while an attempt is open, and the unique index `attempts_one_open` refuses a second open attempt whatever the code does. In `active` mode the engine also ranks again when the dispatcher finds every remaining stored route unusable for now (breakers opened, quotas used up since routing; orchestrator O6.2): over the routes neither tried nor just skipped, so a degraded route that routing dropped behind a healthy one can still pay (`transfer.reroute` `no_route_left`). Before, such a transfer failed `RAIL_UNAVAILABLE` (the O6.2 run with bank A stopped: its two rails were the only healthy routes, and 14 transfers failed when both breakers opened).

**Trying a config before applying it** (orchestrator O2.5): `POST /routing/simulate` returns the engine v2's decision for one transfer with the live or a candidate `routing.yaml`, and `money-out-middleware routing simulate --file NEW.yaml --replay DATE` replays a day's routed transfers through both, with the route health of each transfer's minute rebuilt from `route_stats` (RUNBOOK §3b). Both only read.

An answer for an attempt that's no longer current is a **late event**. If it says money moved, the transfer is parked as a possible double payment (alert `money-out-late-event`), never finished silently.

### 3.5 The transactional outbox and its relay

```mermaid
sequenceDiagram
    participant S as a service (MOM, payout-adapter)
    participant DB as its database
    participant R as relay (leader job)
    participant K as Kafka
    participant C as a consumer
    S->>DB: BEGIN; state change; INSERT outbox rows; COMMIT
    S-->>R: NOTIFY (or the poll)
    R->>DB: unpublished rows, in id order
    R->>K: publish (acks=all, idempotent producer)
    R->>DB: mark published
    K->>C: at least once
    C->>C: dedupe on event_id; order on (stream_id, stream_version); commit the offset after
```

**A crash between the commit and the publish loses nothing.** The rows stay unpublished, and the next leader publishes them (P§5 #14, ADR 003). **A crash between the publish and the mark republishes**, and consumers drop the duplicate by `event_id`.

The relay is the core's `internal/outbox` relay, unchanged. MOM's `OutboxRepo` serves both MOM's `outbox` table and payout-adapter's `payout.outbox`.

### 3.6 The daily reconciliation

```mermaid
sequenceDiagram
    participant J as recon (leader job, 01:00 WIB; or the CLI)
    participant DB as money_out
    participant B as bank middlewares
    participant L as ledger-api
    participant K as Kafka
    J->>DB: lock the date; recon_runs (running)
    J->>DB: D's transfers and attempts that reached a bank
    J->>B: 1. status inquiry per attempt (within inquiry_lookback_days)
    J->>L: 2. each acknowledged core transaction (client money-out, read)
    J->>K: 2. commands of D; 3. the journal from D
    J->>DB: 4. stale transfers
    Note over J: 5. StatementSource: not implemented (no contract has statements)
    J->>DB: per new exception: recon_exceptions, ReconExceptionRaised, NEEDS_MANUAL_REVIEW if not final
    J->>DB: recon_runs (ok, totals)
```

**It reports and flags; it never moves money or changes a terminal state.**
- **A re-run raises nothing twice:** exceptions are unique per date.
- **The report** is `GET /reconciliation/{date}`, plus one `transfer.recon` summary line. RUNBOOK §1 covers reading it.

## 4. Routing (engine v2) and circuit breakers

`config/money-out/routing.yaml` (version 2, CONFIGURATION.md) defines the routes and the chain: the rails in `rail_order`, crossed with the bank middlewares that implement them, give the candidates; **filters** drop candidates, **scorers** rank the ones left, and a **distribution** step may change the first route. MOM stores the whole decision on the transfer and works down it, re-ranking at a failover.

```mermaid
flowchart LR
    T[transfer<br/>class, client, amount] --> C[candidates<br/>rail x bank middleware]
    C --> F[filters<br/>keep or drop, never the last for the health ones]
    F --> S[scorers<br/>risk, speed, cost, preference<br/>weighted per class]
    S --> D[distribution<br/>ramp, max_share, exploration]
    D --> R[(decision on the transfer:<br/>every candidate and why)]
    R --> DS[dispatcher<br/>bulkheads, time budget]
    DS -->|definite failure| F
```

`MOM_ROUTING_MODE` (orchestrator O2.3, T§8.5) picks the engine that acts:
- `v1`: routing as before the orchestrator, derived from the same file (below);
- `shadow`: routing v1 acts, and the engine v2's decision is stored as `routing_shadow` and compared on `transfer.route` (`shadow_diff`);
- `active` (the compose default since O3): the engine v2 acts. Everything in §5 that says "active mode" needs it.

### 4.1 Filters

| Filter (shipped order) | Drops a candidate when |
| :--- | :--- |
| `bmw_enabled` | the bank middleware has `enabled: false` (the kill switch) |
| `rail_capability` | it doesn't implement the rail, or `INTRABANK` isn't to its `home_bank` |
| `amount_rail_limits` | the amount is outside the rail's `min`/`max` (P§3.1: above BIFAST's 250,000,000 → SKNBI/RTGS) |
| `rail_window` | the rail is outside its WIB window (`windows:`). If only that leaves no candidate, the result is `CUTOFF` |
| `maintenance_window` | its bank is in a `maintenance:` window it declares (WIB). Engine v2 only |
| `route_drained` | an operator drained the route (`route drain`, RUNBOOK §3a), as the instance's health snapshot last saw it |
| `client_policy` | the transfer's client excludes it, or pins other routes (a hard pin always; a soft pin only while a route it names is up). Engine v2 only (orchestrator O4.2) |
| `route_quota` | its daily `quota` can't take the transfer, by today's usage in the instance's snapshot (§4.3). It may leave no route. Engine v2 only (orchestrator O5.6) |
| `breaker_open` | the candidate's breaker is OPEN and still cooling down |
| `health_gate` | a better route state remains (reason `degraded` or `down`: healthy before degraded before down), or, after that, its risk is above the class's `max_risk` and a route under it remains (`above_max_risk`). Never drops the last candidate. Engine v2 only (orchestrator O5.1) |
| `sla_feasible` | its expected time to final (measured p95 with `min_calls` finals, else `declared_sla.p95_final`) ends after the transfer's `sla_deadline`, and a route that fits remains (`past_deadline`). A route whose time isn't known fits. Engine v2 only (orchestrator O5.2) |

In a version 1 file, `rules` may also name `intrabank_preference`: it never drops, it's the `home_bank` scorer (§4.2) under its version 1 name.

**Filters, then scorers** (orchestrator T§8.1). The rules above that drop are filters (`routing.Filter`; `routing.Rule` is its old name). Scorers (`routing.Scorer`) give each candidate left a component in [0, 1], and the chain orders the candidates by the weighted sum of their components. With a version 1 file the only scorer is `home_bank` (1 for the bank middleware whose `home_bank` is the beneficiary's bank, else 0), named `intrabank_preference` in `rules` with weight 1, and equal scores keep the configured order: an `INTRABANK` candidate for the beneficiary's bank, and that bank middleware's other rails, go first, exactly as before the orchestrator. The golden matrix `internal/moneyout/routing/testdata/v1-matrix.json` holds that. The shipped `routing.yaml` is version 2 (O2.2); MOM derives this routing v1 chain from it (`Config.V1Rules`, CONFIGURATION.md). `MOM_ROUTING_MODE` (O2.3, T§8.5) picks the engine that acts: `v1`; `shadow`, where routing v1 acts and the engine v2's decision is stored as `routing_shadow` and compared on `transfer.route` (`shadow_diff`); or `active`, where the engine v2 acts. `routing.Watcher` builds both chains from each version of the file and swaps them together. A decision v2 (the engine v2 on a version 2 file) also stores each candidate's score, components and weights, and orders equal scores by a hash of the transfer and the route.

### 4.2 Scorers

Each class in `routing.yaml` weighs four scorers (`weights`, summing to 1); each gives a candidate a component in [0, 1]:

| Scorer | Component | From |
| :--- | :--- | :--- |
| `risk` | 1 − the estimated probability that an attempt isn't final within the class target: a Beta estimate whose prior, from the bank middleware's `declared_sla.availability`, is worth `health.prior_weight` calls (T§5.4) | the health snapshot (§5.1) |
| `speed` | 1 − min(1, p95 time to final / class target): the measured p95 once the window has `health.min_calls` finals, else `declared_sla.p95_final` | the health snapshot |
| `cost` | 1 − (cost − min) / (max − min) over the decision's candidates (§5.3) | `pricing`, the month's usage |
| `preference` | 1 for the beneficiary's home bank (routing v1's `intrabank_preference`), a route a client's soft pin or prefer names, then a payout's one-off `routing_hint` (§5.4) | `home_bank`, client policies, the transfer |

The shipped weights favour risk for `instant` (0.5) and `high_value` (0.6), and cost for `standard` (0.5).

### 4.3 Distribution and quotas

**The distribution step spreads transfers** (orchestrator O5.6, T§9.6, §9.7). After the order, a distribution step (`routing.yaml` `distribution`) may change the first route, at most once per decision: a route back from degraded or down stays first for only 5 %, 25 %, then 50 % of its transfers, a step per health window (`recovery_ramp`); a route that carried more than `max_share` of the window's calls among the transfer's candidates stays first for only enough of them to settle at `max_share` while another healthy route exists, which keeps the second-best route warm and limits the damage when the favourite fails silently; and `exploration` sends a small share to a healthy route that isn't first, so every route keeps fresh measurements. A demoted route moves behind the next healthy one; only healthy routes are promoted; every draw is a hash of the transfer id, so a replay decides the same. It never acts when a client policy or a routing hint applies, nor at a failover.

**Quotas cap a route** (orchestrator O5.6, T§9.7). A route's daily `quota` (`daily_amount`, `daily_count` per WIB business date, usually the prefunded money in the source account at that bank) is counted in `route_usage_daily` by the transaction that claims an attempt, which refuses the claim when it would go over: the transfer takes its next route (`skipped_quota`), so of two claims racing for the last of a quota exactly one gets it, in every routing mode. The `route_quota` filter keeps new transfers off a used-up route at routing time, from the instance's snapshot (up to `MOM_HEALTH_INTERVAL` behind, which is why the claim decides). An attempt that never reached the bank gives its usage back, as before (O3.1).

### 4.4 Decisions, reloads and trying a change

**Every decision is stored on the transfer.** `routing` records every candidate kept or dropped, by which rule, and the config version. A decision v2 also stores each candidate's score, components and weights, and the failover re-rankings are appended to `reroutes` (§3.4).

**Reloading the file.** MOM rereads it every `MOM_ROUTING_RELOAD`. A version that doesn't parse or validate is refused and logged once (`transfer.routing_config`), and the live chain stays. `routing.Watcher` builds the v1 and v2 chains from each version and swaps them together.

**Trying a config before applying it**: `POST /routing/simulate` and `money-out-middleware routing simulate --replay DATE` (§3.4, RUNBOOK §3b).

### 4.5 Circuit breakers

**Circuit breakers, one per (bank middleware, rail).** They're kept in the `breakers` table, shared by every MOM instance, and updated by compare-and-set:

```mermaid
stateDiagram-v2
    CLOSED --> OPEN: MOM_BREAKER_FAILURES in a row, or ERROR_RATE % of ≥ MIN_CALLS in WINDOW
    OPEN --> HALF_OPEN: after MOM_BREAKER_COOLDOWN, on the next dispatch
    HALF_OPEN --> CLOSED: the probe succeeds
    HALF_OPEN --> OPEN: the probe fails
    CLOSED --> OPEN: forced (operator)
    OPEN --> CLOSED: forced (operator)
```

**What counts as a failure:**
- **Counted:** connection failures, timeouts, middleware 5xx, `UNKNOWN`, and `RAIL_UNAVAILABLE` / `BANK_REJECTED` / `AUTH_ERROR`.
- **Never counted:** a business refusal such as `INVALID_ACCOUNT`, which is the bank working.

**An open breaker never stops an inquiry**, so an `UNKNOWN` transfer on that bank still resolves. Each transition is a `BreakerChanged` event on the journal, with stream `breaker`, key `<bank_middleware>/<rail>`. The state is in `GET /bank-middlewares/health`.

## 5. Health, cost, policies and the SLA

The orchestrator (TRD `2026-12-10 TRD - MOM Orchestrator.md`, phases O1 to O6) makes routing depend on what each route is doing now, what it costs, and who is asking, and measures the result against a per-class SLA.

### 5.1 Route health

**Route health is shared** (orchestrator O2.2). Every instance refreshes a snapshot of `route_stats` and `route_health` every `MOM_HEALTH_INTERVAL`. When its numbers, the breaker, a maintenance window or a drain change a route's state (healthy, degraded, down), the instance writes it to `route_health` by compare-and-set on `version` and journals `RouteHealthChanged` (stream `route`), so each change is written and logged once whichever instance sees it first. Routing reads the snapshot, never the table. The numbers come from the leader job `route_stats`, which folds new attempt outcomes into per-minute `route_stats` rows on the same interval and purges old ones (a failed fold or purge is `transfer.route_stats`, error level; nothing of that batch is counted, and the next run retries it). `GET /routes/health` shows each route's state, reason, numbers over the window and the day (calls, success and unknown rates, p50 and p95 to the first answer and to final), breaker, drain, pricing, usage and quota, and each class's routes (`classes`).

**A degraded route is tried again** (orchestrator O6.2). The health gate keeps transfers off a degraded route while a healthy one remains, so its window empties. After a full `health.window` degraded with fewer than `health.min_calls` calls, it goes back to `healthy` (`no_recent_calls`) and onto the recovery ramp: a small share of transfers judges it again. Before, it stayed degraded for good, and its traffic went to dearer routes (the O6.2 run's bank C).

**A bank's routes share its trouble** (orchestrator O5.1). A route judges itself only with `health.min_calls` calls in the window. Until then it takes its bank middleware's worst state on evidence: `degraded` when another of its routes is degraded on its own numbers, `down` when another's breaker is open (reasons `bank_degraded`, `bank_down`; back with `bank_recovered`), and its risk is computed from those routes' calls, so a slow bank A doesn't hand A/BIFAST's traffic to A/RTOL on RTOL's prior. **A late event quarantines its route**: when a bank says money moved on an attempt MOM had given up on (`transfer.late_event`), the dispatcher marks the route `degraded` with reason `late_event` for `health.late_event_quarantine` (30 min), whatever its numbers; `health_gate` then routes elsewhere while another route remains. A route already down is left as it is.

**A class down to one route is flagged** (orchestrator O6.1, T§11.3). Every refresh also counts, per service class in its hours, the routes that can carry it (its rails on each enabled bank middleware, inside their windows; INTRABANK left out) and those not `down`. When a class with two or more open routes has one left up, or none, `transfer.class_routes` says so (`single_route`, `no_route`), and alert `money-out-single-route` follows after 5 min. A class whose windows open only one route isn't flagged while that route is up (`high_value` has only RTGS from 06:30 until SKNBI opens at 08:00); `no_route` if it goes down.

### 5.2 Time budget and bulkheads

**Each transfer has a time budget** (orchestrator O5.2, T§9.2). Its `sla_deadline` is set at intake from its class's `deadline`. In `active` mode the dispatcher doesn't start a same-node retry, a failover or a hard pin's deferral that couldn't finish by then, judged by the route's expected time to final (`transfer.sla` `no_time`): it fails over instead of retrying, or fails with the attempt's result. A transfer whose deadline passes before an attempt is open fails (`deadline_failed`), and the core voids the debit. A transfer with an attempt open at its deadline is **never** failed for it: the bank may be paying, so it goes on being inquired, and `transfer.sla` `deadline_passed_open` is logged once (`transfers.sla_overdue_at`, in every mode).

**One slow bank delays only its own transfers** (orchestrator O5.3, T§9.5). The dispatcher keeps a pool of calls in flight per bank middleware (`routing.yaml` `limits.concurrency`, else 16) and, when one is set, a rate (`limits.rate_per_s`, a token bucket holding one second's worth), shared by its transfers and its status inquiries; a call takes a place before the transfer is claimed and gives it back when the call ends. A transfer whose best route's pool is full waits for a later run, unless it was received `MOM_POOL_PATIENCE` (500 ms) ago, or waiting about a second would make it miss its class's `target_p95` (counted from when it was received) or its `sla_deadline`, whichever comes first: then, in `active` mode, it takes its next route with room (`skipped_full_pools` in the journal detail). A waiting transfer comes up again only after about one run (`next_dispatch_at`), behind the transfers routed meanwhile, so a batch's worth of transfers waiting for one bank never holds back the others (found by the O6.2 load run with bank C slow, where transfers to banks B and D waited about 100 s). A due inquiry whose pool is full stays due. A dispatcher or inquiries run waits at most `MOM_DISPATCH_WAIT` for its calls: the ones still out finish in the background, their transfers held (`DISPATCHING`, or the inquiry's claim), so no later run picks them again, and the next run starts on time. Before O5.3 a run waited for its whole batch, so one bank answering in 15 s held every bank's transfers (the O1 baseline). A bank middleware's `limits.timeout` bounds its calls below `MOM_BMW_TIMEOUT` (validated below `MOM_STALE_DISPATCH`); a call that runs past it is `UNKNOWN` and inquired, never re-sent, as with any timeout. Bulkheads apply in every routing mode; each time without room is one `transfer.bulkhead` event when it starts and one when it ends. Every call is one `transfer.dispatch` (or `transfer.inquiry`) event with its outcome and `duration_ms`; a pending or `UNKNOWN` attempt is inquired on its class's `inquiry` schedule (O5.4: increasing delays from its first answer), else every `MOM_INQUIRY_INTERVAL`.

### 5.3 Cost

**Cost comes after quality** (orchestrator T§6.2, O3.1). The `cost` scorer prices every candidate with `routing.yaml`'s `pricing` (the month's count from the instance's snapshot of `route_usage_daily`, for volume tiers) and normalises over the decision's candidates. It runs after the filters, and a route whose risk is above the class's `max_risk` gets no credit for being cheap, so a cheap route likely to miss the SLA never wins on price. Its weight is per class: light for `instant` and `high_value`, heavy for `standard`. The dispatcher counts each attempt in `route_usage_daily` in the transaction that claims it, records the attempt's `expected_cost`, and gives the count back when the attempt fails without reaching the bank. A success's `transfer.state_change` carries `cost` and `cheapest_cost` (SLI-5). A bank middleware may report what the bank actually charged, as an optional `fee` on its result (O3.2); MOM stores it as the attempt's `actual_fee` from whichever answer carries it, and it replaces the expected cost as the success's `cost`. A fee MOM can't use (another currency, not money) is logged as `transfer.fee` and ignored, never a reason to refuse the status. Because MOM refuses unknown fields on `money-out.bank-events.v1`, MOM ships this field before any bank middleware sends it (bank C first, O3.3).

### 5.4 Client policies and hints

**Client policies are a table, cached in every instance** (orchestrator T§7, O4.1). `client_policies` holds each client's pins, prefers and excludes, each with an expiry, who and why; rows are retired, never deleted (a trigger allows only the retirement). `money-out-middleware policy add|retire` changes them in one transaction with a `PolicyChanged` journal event (stream `policy`) and a `NOTIFY policy_changed`, which makes every instance's `policy.Cache` reload at once; it also rereads every `MOM_POLICY_RELOAD`. Two pins of one client that would send the same transfer to different routes are refused when added, checked under a per-client advisory lock. Routing applies the cached policies and never queries for them (O4.2): the router matches the transfer's `client_id`, beneficiary bank, amount and class against the live policies once per decision (and again at a failover's re-scoring); the `client_policy` filter drops excluded routes and the routes a pin doesn't name, and the `preference` scorer gives 1 to a route a soft pin or prefer names. A policy never overrides a safety filter: it runs after the windows, maintenance and drains, and `breaker_open` still drops a pinned route. The ids of the policies that dropped or favoured a route are stored in the decision (`policies` on a dropped candidate and on a score) and logged on `transfer.route` and `transfer.reroute`. Each instance loads the policies before it routes anything, so a restart never routes without an existing hard pin.

**A hard pin that says `defer` waits instead of failing** (O4.3, T§9.4): when its pinned routes are all unusable for now (a window, maintenance, a drain, an open breaker, the kill switch), the decision's `pin.wait` is true and the transfer stays `ROUTED` with `next_dispatch_at` (no new state; journaled `TransferDeferred`). The dispatcher picks it up then, runs the engine v2 again over the routes not tried, and either appends the routes it finds as a reroute (cause `deferral_ended`), waits another `MOM_DEFER_RECHECK`, or, at `sla_deadline`, fails it with one result, so the core voids the debit. The same applies when the pinned routes' breakers open between routing and the dispatch. Routing v1 never defers.

**A one-off hint is softer than any policy** (O4.4, T§7.3, Q8): a payout from a client in `PAYOUT_ROUTE_HINT_CLIENTS` may carry `routing_hint {prefer_bank_middleware}`; payout-adapter stores it and sends it in the command's `origin`, MOM stores it on the transfer (`routing_hint`), and the engine v2's `preference` scorer gives that bank middleware's routes 1 (reason `hint`) at routing and at every re-scoring, after the client's soft pins and prefers. It never brings back a route a filter or a policy dropped. Routing v1 ignores it.

### 5.5 The SLA

Each class in `routing.yaml` has a `target_p95` and a `deadline` (shipped: `instant` up to 250 M, 60 s and 15 min; `high_value` above, 30 min and 30 min; `standard`, asked for only, 4 h and 8 h). Intake stamps each transfer with its class, its target (`sla_target_ms`) and its deadline (`sla_deadline`), so a later change of the file doesn't move a transfer's goal. The SLIs (TRD §3.1, targets set from the O1 baseline):

| SLI | What | Target | Measured by |
| :--- | :--- | :--- | :--- |
| SLI-1 | decision latency: received to the first dispatch | p99 < 2 s | `GET /sla` (`decision_p50_ms`, `decision_p99_ms`) |
| SLI-2 | share of a class's transfers `SUCCEEDED` or `FAILED` within the target they were received with | `instant` 95 % within 60 s and 99 % within 5 min; `high_value` 95 % within 30 min inside its window | `GET /sla` (`attainment` = `met` / `with_target`); `transfer.state_change` `sla_met`, alert `money-out-sla-burn` (page) |
| SLI-3 | success rate: `SUCCEEDED` over terminal transfers, beneficiary refusals (`INVALID_ACCOUNT`, `ACCOUNT_CLOSED`, `NAME_MISMATCH`) left out | ≥ 99.5 % | `GET /sla` (`success_ratio`); `transfer.state_change` `result_reason` |
| SLI-4 | ambiguity: transfers that went to `NEEDS_MANUAL_REVIEW` (an outcome nobody could settle in time) over all | < 0.1 % | `GET /sla` (`ambiguity_ratio`) |
| SLI-5 | cost efficiency: over successes whose cost is known, the cost (the fee the bank reported, else the expected cost) over the expected cost of the cheapest route the decision kept | reported, no target | `GET /sla` (`cost_efficiency`, `avg_cost`); `transfer.state_change` `cost`, `cheapest_cost` |

`GET /sla?from=&to=&class=` computes them from the transfers table for any window; the "Orchestrator" row of the `money-out overview` dashboard shows them live from logs, with the burn rate per class. The alerts are `money-out-sla-burn` (page), `money-out-route-degraded`, `money-out-single-route` and `money-out-pin-unavailable` (tickets); RUNBOOK §3k says what to do.

**What the SLA covers** (TRD §3.2, §3.3). It holds when any one bank middleware is slow or down, because routing, the health gate, bulkheads and failover move a class's traffic to another bank (measured in the O6.2 SLA report, `2026-12-13 Orchestrator SLA Report.md`). It can't cover a transfer whose outcome is `UNKNOWN`: that transfer belongs to the bank holding it until the bank answers, which is why SLI-4 is measured on its own. A class whose routes all belong to one bank has that bank's SLA: today `high_value` (bank D: SKNBI, RTGS) and RTOL (bank A). `GET /sla` lists the routes each class used and names the bank middleware when there was only one (`single_bank_middleware`), and `money-out-single-route` fires when any class is down to one route.

## 6. Adding a bank

1. **The bank package:** `internal/bankmw/stub<x>` implements `bankmw.Bank`, whose two methods are:
   - `Transfer(ctx, contract.TransferRequest) contract.BankResult`
   - `InquireStatus(ctx, transferID, requestID) contract.BankResult`

   Map every bank answer to the canonical model in a table, in the README and in a test.
   - **Never `FAILED` unless no money can have moved.** When unsure, the answer is `UNKNOWN`.
   - **Set `reached_bank: false` only when the request provably never left.**

   The shared runtime gives you the rest: request verification, the nonce cache, `bank.*` events, the Kafka emitter for asynchronous statuses, and masking.
2. **The binary:** `cmd/bank-middleware-<x>`, a few lines like the others: `bankmw.Main(name, build)`, where `build` makes the bank from its env config (`ConfigFromEnv`).
3. **A simulator** for its contract in `internal/banksim/stub<x>` (`SIM_BANK=<x>`), with its steps open to the fault actions.
4. **Configuration, never code, in MOM:**
   - add the middleware to `bank_middlewares` in `routing.yaml`, with its rails, `home_bank` for `INTRABANK`, `same_node_retries` and `inquiry_lookback_days`;
   - add its URL to `MOM_BANK_MIDDLEWARES`;
   - give it MOM's public key through `MOM_PUBLIC_KEYS`.

   There's no MOM code change. P§8 requires that no bank-specific field, code or concept is in MOM.
5. **Compose services** for the middleware and its simulator (profile `money-out`), and the same in `deploy/e2e/money-out.yml`. Add an e2e scenario for its happy path and its distinctive failure.
6. **A README** with its flow, its status mapping table, its configuration, and the assumptions marked **(A)**.

## 7. Where the money is (H1)

| Moment | Core entry | `payout_clearing` |
| :--- | :--- | :--- |
| Payout requested | `DEBIT` user → `payout_clearing` (key `payout:<transfer_id>`, `reference = transfer_id`) | + amount |
| `SUCCEEDED` | none: the debit was the final debit | unchanged |
| `FAILED` | `VOID` of the debit (key `payout-release:<transfer_id>`, `reference = transfer_id`) | − amount |

**What `payout_clearing` holds.** Its balance is the money in flight plus everything paid out. `SUCCEEDED` makes no entry, so paid-out money stays there. The money still in flight is `payout_clearing` minus the sum of `SUCCEEDED` payouts, apart from manual corrections. This is accepted (T§2.2, Q11). Reconciliation's check 2 matches each terminal transfer with its one core entry.

**Money held too long (S4).** Since the balance can't show how old the money in flight is, payout-adapter's leader job `payout_in_flight` reads the payouts themselves every `PAYOUT_IN_FLIGHT_CHECK` (1m): those in `DEBITING`, `REQUESTED` or `RELEASING`, per currency. Any older than `PAYOUT_IN_FLIGHT_MAX_AGE` (2h) make `payout.in_flight` an error, and alert `money-out-in-flight` (ticket) fires until they finish.

**Fraud rules (#109).** The core's fraud engine sees these entries on `ledger.events.v1` like any other. A payout's debit is requested by ledger client `payout`, so it is judged by its own rule, `payout_volume` (default: more than 10 payouts or Rp 500 m in an hour freezes the account), not by the spending rule `debit_volume` (Rp 50 m). The `VOID` of a failed payout takes its debit back out of the window. A freeze blocks the account's next debits; it never stops a payout whose debit already settled. Settings: `FRAUD_PAYOUT_*` in the core TRD's configuration table.
