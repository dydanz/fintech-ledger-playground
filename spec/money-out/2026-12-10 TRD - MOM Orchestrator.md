# TRD: money-out-middleware as an orchestrator (routing, SLA, cost and resiliency)

| | |
| :--- | :--- |
| **Status** | **Built** (2026-12-10 to 2026-12-13): phases O1 to O6 of the [Development Plan - MOM Orchestrator](<2026-12-10 Development Plan - MOM Orchestrator.md>), issues #151, #157, #166, #171, #176 and #183; measured in the [O1 baseline](<2026-12-10 Orchestrator Baseline.md>) and the [O6 SLA report](<2026-12-13 Orchestrator SLA Report.md>). Approved 2026-12-10 (#149), with the §13 recommendations taken as accepted. Sections changed while planning or building are marked *Amended*. What the code does now is in [ARCHITECTURE.md](ARCHITECTURE.md) §4 and §5 and [CONFIGURATION.md](CONFIGURATION.md); this document keeps the reasons. Its `A§` references are to ARCHITECTURE.md as it was at `4649439`. |
| **Date** | 2026-12-10 |
| **Builds on** | [TRD: Money-Out](<2026-11-25 TRD - Money-Out Bank Transfer.md>) (`T§`), [ARCHITECTURE.md](ARCHITECTURE.md) (`A§`), [CONFIGURATION.md](CONFIGURATION.md), the code on `main` at `4649439` |
| **Logging rules** | `.claude/rules/observability-logging.md` |

Today MOM routes a transfer once, through a fixed chain of yes/no rules, and then works down that list. It reacts to failure (breakers, failover) but knows nothing about how fast, how reliable or how expensive each bank is, nor about who is asking. This document proposes how MOM becomes an **orchestrator**: it picks the route for each transfer from measured health, declared SLAs, cost and client policy, and it commits to an **end-to-end SLA** that holds when any one bank middleware degrades.

## Contents

1. [What exists today](#1-what-exists-today)
2. [Goals and non-goals](#2-goals-and-non-goals)
3. [The SLA: what MOM can promise, and what it can't](#3-the-sla-what-mom-can-promise-and-what-it-cant)
4. [Design overview](#4-design-overview)
5. [Route health and performance](#5-route-health-and-performance)
6. [Cost and pricing](#6-cost-and-pricing)
7. [Client policies and ad-hoc requests](#7-client-policies-and-ad-hoc-requests)
8. [The routing engine v2](#8-the-routing-engine-v2)
9. [Resiliency](#9-resiliency)
10. [Data model, contracts and configuration](#10-data-model-contracts-and-configuration)
11. [Operations and observability](#11-operations-and-observability)
12. [Milestones](#12-milestones)
13. [Open questions](#13-open-questions)
14. [Testing](#14-testing)
15. [Risks](#15-risks)

---

## 1. What exists today

| Area | Today (code on `main`) | Gap for an orchestrator |
| :--- | :--- | :--- |
| **Routing** | `internal/moneyout/routing`: candidates are `rail_order × bank_middlewares`, narrowed by six rules (`bmw_enabled`, `rail_capability`, `amount_rail_limits`, `rail_window`, `intrabank_preference`, `breaker_open`). The router job runs the chain **once**, at `RECEIVED → ROUTED`, and stores the list and every decision on `transfers.routing` (A§4). | Rules can only keep, drop or move a candidate. There's no notion of "better": the order is the config order. The list is frozen at routing time, so a failover 20 minutes later goes to whatever was second then, healthy or not. |
| **Availability** | One circuit breaker per `(bank_middleware, rail)` in the `breakers` table, shared by every instance: 5 consecutive failures, or 50 % of ≥ 10 calls in 1 min, opens it for 30 s (`MOM_BREAKER_*`). | Binary and late: a bank is used at full share until it has already failed several transfers. A bank that is slow but not failing is never avoided. |
| **Performance** | `transfer.dispatch` and `transfer.inquiry` log `duration_ms`. `attempts` has timestamps. | Nothing aggregates them, and MOM doesn't read them back. There's no declared SLA per bank and no maintenance calendar. |
| **Cost** | None. T§12.1 #7 notes bank C charges `fee_amt` on top of the amount; who bears it was left out (T Q9). | No price per route, so routing can't prefer the cheaper of two equally good routes. |
| **Client** | payout-adapter knows the caller (`client_id`, from `PAYOUT_CLIENTS`). The `do_transfer` command (`contract.TransferRequested`) doesn't carry it, and MOM refuses an unknown field (`transfer.receive` `invalid_input`). | MOM can't tell who a transfer is for, so it can't apply "client X uses only bank ABC". |
| **Retry** | Same-node retry only when `reached_bank` is false (backoff `MOM_RETRY_BASE`…`MAX`, `same_node_retries` default 2). Failover only on `FAILED` with `retry_elsewhere`. `UNKNOWN` is inquired every 5 s for up to 30 min, never failed over, then `NEEDS_MANUAL_REVIEW` (T§6.3). | Sound and kept as is. What's missing is a time budget per transfer, a retry budget per bank, and a limit on how much work one slow bank can hold. |
| **Concurrency** | One dispatcher job with `Concurrency` calls in flight, shared by every bank. `MOM_BMW_TIMEOUT` 25 s. | A hung bank can hold most of the dispatcher's slots for 25 s each and delay transfers headed to healthy banks. |
| **SLA** | None defined. The time to a result is whatever the chosen bank takes. | The goal of this document. |

**Coverage today** (`config/money-out/routing.yaml`) decides how much an orchestrator can do, because it can only choose between routes that exist:

| Amount (IDR) | Eligible routes | Banks |
| :--- | :--- | :--- |
| ≤ 50 M | BIFAST (A, C, D), RTOL (A) | 3 |
| 50 M – 100 M | BIFAST (A, C, D) | 3 |
| 100 M – 250 M | BIFAST (A, C, D), SKNBI (D), RTGS (D) | 3 |
| 250 M – 1 B | SKNBI (D), RTGS (D), both weekdays 06:30/08:00–15:00 WIB only | **1** |
| > 1 B | RTGS (D), weekdays 06:30–15:00 WIB only | **1** |
| To bank 014 | INTRABANK (B) first, then the BIFAST routes above | 4 |

Above 250 M, every transfer depends on bank D, and outside its windows there is no route at all (`FAILED CUTOFF`). No routing logic can give those transfers an SLA independent of bank D (§3.3, Q9).

## 2. Goals and non-goals

**Goals**
- **G1 Rule-based routing engine.** Hard rules decide which routes are allowed; a transparent score orders the allowed ones. Every decision is stored with its inputs, can be replayed, and can be tried out before a config change goes live.
- **G2 Availability and performance per route.** MOM measures each `(bank_middleware, rail)` from its own attempts: success rate, `UNKNOWN` rate, time to the first answer, time to a final status. It compares them with the SLA each bank declares, and knows each bank's maintenance windows.
- **G3 Cost per route.** A fee schedule per route (flat, percentage with a cap, volume tiers), the expected cost on each attempt, and the actual fee when a bank reports one.
- **G4 Client policies.** Pin, prefer or exclude routes per client, with expiry, an actor and a reason, changed at runtime without a deploy.
- **G5 Resiliency.** Avoid a degrading route *before* its breaker opens; re-score at every failover; a time budget per transfer and a retry budget per route; a concurrency limit per bank middleware so one slow bank can't starve the others.
- **G6 End-to-end SLA.** MOM commits to a time to final status and a success ratio per service class, measured from the command to the result, that holds when any one bank middleware is slow or down (within the limits of §3.3).

**Non-goals**
- **No hedged requests.** MOM never sends the same transfer to two banks at once, even to beat a slow one. Two banks could both pay. The partial unique index on open attempts (T§5) already forbids it, and stays.
- **No failover from `UNKNOWN`.** The money may have moved (T§6.3). The orchestrator lowers how often transfers end up there; it doesn't change what happens when they do.
- **No change to the core, H1, the bank middleware contracts or signing.** One optional, additive field (`fee`) on the canonical result (§6.3), and one additive section on the command (§10.2).
- **No machine learning.** Scores are formulas an operator can check by hand. A learned model could replace the risk estimate later, behind the same interface.
- **No charging fees to users** or booking them in the ledger. Cost here is MOM's cost of a route, used to choose routes and recorded for reporting. Booking fees stays out, as in T Q9 (§13 Q5).
- **No batching or netting** of transfers.

**Invariants kept from T§6** (any design below that breaks one is wrong):
1. At most one open attempt per transfer.
2. The bank is called only after the transaction that records `DISPATCHING` commits.
3. `UNKNOWN` is resolved by inquiry at the same bank, never by failover.
4. Exactly one result per transfer, in the transaction that makes it terminal.
5. No bank-specific code in MOM: everything about a bank is configuration.
6. Every routing decision is stored on the transfer and journaled.

## 3. The SLA: what MOM can promise, and what it can't

### 3.1 Service classes and indicators

A transfer gets a **service class** at intake (§7.4). Each class has its own targets, measured over 28 days:

| Class | Rails, in order | SLI-2 target: time to final status | Deadline (then deferral ends, §9.4) |
| :--- | :--- | :--- | :--- |
| `instant` | INTRABANK, BIFAST, RTOL | 95 % within 60 s, 99 % within 5 min | 15 min |
| `standard` | SKNBI, then `instant`'s rails if allowed | 99 % the same business day if received before 14:00 WIB | 15:00 WIB that day, else next business day |
| `high_value` | RTGS, then BIFAST when ≤ 250 M | 95 % within 30 min inside the RTGS window | the RTGS window close |

The numbers are a starting point (Q3). O1 measures today's routes before any target is committed.

| SLI | Definition | Target (starting point) |
| :--- | :--- | :--- |
| **SLI-1** Decision latency | Command received → first dispatch | p99 < 2 s |
| **SLI-2** Time to final | Command received → result published (`SUCCEEDED` / `FAILED`), per class | the table above |
| **SLI-3** Success ratio | `SUCCEEDED` ÷ (all terminal − beneficiary refusals). A correct refusal (`INVALID_ACCOUNT`, `ACCOUNT_CLOSED`, `NAME_MISMATCH`) isn't a failure of the service. | ≥ 99.5 % |
| **SLI-4** Ambiguity ratio | Transfers that reach `NEEDS_MANUAL_REVIEW` ÷ all | < 0.1 % |
| **SLI-5** Cost efficiency | Actual cost ÷ cost of the cheapest route that was eligible | reported, no target |

### 3.2 Why an SLA can be independent of one bank

A transfer misses its SLA for one of three reasons:
1. **No healthy route when it's routed.** With *n* independent routes for its class, each healthy a fraction *a* of the time, the chance that none is healthy is (1 − *a*)ⁿ. Three BIFAST routes at 99 % each leave 0.0001 %. This part is fully independent of any one bank, **provided MOM stops sending to a route as soon as it degrades** (§5), rather than after five failures.
2. **A definite failure on the chosen route.** Failover covers it, as today. The orchestrator adds re-scoring, so the second try goes to the best route *now* (§8.4), and a time budget, so a failover that can't finish in time isn't attempted (§9.2).
3. **An ambiguous outcome (`UNKNOWN`) on the chosen route.** From here the transfer's fate belongs to the bank that holds it, until that bank answers (invariant 3). This is the only part MOM can't route around after the fact. What it can do is keep it rare: send fewer transfers to a route whose `UNKNOWN` rate or latency is rising (§5.3), inquire sooner (§9.3), and hold less work on a slow bank (§9.5).

So the promise is: **the SLA is independent of any single bank middleware for routing and for definite failures, and for ambiguous outcomes MOM bounds the exposure by keeping traffic off a route whose ambiguity rises.** SLI-4 measures that exposure, and is the honest number to watch.

### 3.3 Where the SLA is still one bank's

A class whose eligible routes all belong to one bank has that bank's SLA, whatever MOM does. Today that's every transfer above 250 M (bank D only, §1) and RTOL (bank A only). The SLA report states this per class rather than hiding it in an average (Q9). Adding a second RTGS-capable bank middleware is a config change in MOM (A§5) once a bank contract exists.

## 4. Design overview

**Recommended: the orchestrator lives inside MOM**, as new packages beside routing, not as a new service. A separate service would need MOM's attempts, breakers and transfer states to decide anything, so it would either share MOM's database (two writers) or add a network call to every routing decision.

```mermaid
flowchart LR
    PA[payout-adapter] -->|do_transfer + origin: client_id, service_class| IN[Intake]
    subgraph MOM [money-out-middleware]
      IN --> R[Routing engine v2<br/>eligibility, then score]
      POL[(Client policies)] --> R
      PRC[Pricing config] --> R
      HS[Route health snapshot] --> R
      BRK[(Breakers)] --> R
      R --> D[Dispatcher<br/>per-BMW bulkheads]
      D --> ATT[(attempts)]
      ATT --> AGG[Health job<br/>route_stats per minute]
      AGG --> HS
      D -->|definite failure| R
    end
    D -->|signed HTTP| BMW[bank-middleware-a..d]
```

| Package (new or changed) | What it does |
| :--- | :--- |
| `internal/moneyout/routing` (changed) | Rules split into **filters** (keep or drop) and **scorers** (a number per candidate). The chain runs filters, then scorers, then orders (§8). Rule classes stay registered by name and chosen in `routing.yaml`. |
| `internal/moneyout/health` (new) | Rolls attempts up into `route_stats`, keeps an in-memory snapshot per instance, works out each route's state (`healthy`, `degraded`, `down`) and its risk (§5). |
| `internal/moneyout/pricing` (new) | Expected cost of a candidate from the fee schedule and this month's volume (§6). |
| `internal/moneyout/policy` (new) | Client policies: store, validation, matching, and the CLI behind them (§7). |
| `internal/moneyout/service` (changed) | The router stores decision v2; the dispatcher re-scores on failover, enforces bulkheads and the transfer's deadline, and defers when the class allows (§9). |

The breakers stay exactly as they are, as the hard stop. Health is the soft signal that acts earlier (§5.3).

## 5. Route health and performance

### 5.1 What is measured

MOM measures from its **own database**, never from Loki: routing must not depend on the observability stack being up. Every attempt already has `bank_middleware`, `rail`, `status`, `reason`, `reached_bank` and timestamps. O1 adds `first_answer_at` and `final_at` to `attempts`; SLI-2 starts from the transfer's `created_at`.

A leader job `route_stats` (*Amended:* named after its table; every 10 s, on `worker.Runner`) folds new attempt outcomes into `route_stats`, one row per route per minute:

| Column | Meaning |
| :--- | :--- |
| `calls` | Attempts dispatched |
| `succeeded`, `failed_definitive` | Final outcomes on this route |
| `failed_counted` | Failures the breaker counts (A§4): our side or the bank's, never the beneficiary's |
| `unknown` | Attempts that became `UNKNOWN` |
| `first_answer_ms` | A small histogram (fixed buckets: 100 ms … 30 s) of the time to the middleware's first answer |
| `final_ms` | Histogram of the time from dispatch to a final status, including async settlement (C's webhooks, D's polling) |

Each instance loads the last `MOM_HEALTH_WINDOW` (default 5 min) and the last 24 h into memory every 10 s. Routing reads the snapshot, never the table, so a decision costs no query. The price is that health is up to about 20 s old (job interval plus reload); breakers, which are read from the database before each attempt, still act at once.

### 5.2 Declared SLA and maintenance

Each bank middleware declares what its bank promises, in `routing.yaml` (§10.3):
- `declared_sla`: availability and p95 time to final status, as the bank contract states them (all **(A)** today: no stub contract states an SLA).
- `maintenance`: windows in WIB when the bank is known to be down (end-of-day batch, monthly maintenance). A new filter `maintenance_window` drops the route then, before any transfer fails on it.

The declared SLA is the prior; measurements replace it as volume builds up (§5.4). The health report shows both, so a bank that doesn't meet its own SLA is visible to whoever manages the bank relationship.

### 5.3 Route state: healthy, degraded, down

| State | When | Effect on routing |
| :--- | :--- | :--- |
| `healthy` | none of the below | scored normally |
| `degraded` | over `MOM_HEALTH_WINDOW`, with at least `min_calls`: success rate below `degraded.success_below`, or `UNKNOWN` rate above `degraded.unknown_above`, or p95 `first_answer_ms` above `degraded.latency_above` | dropped by the filter `health_gate` when another route that isn't degraded is eligible; otherwise kept, with a lower score |
| `down` | its breaker is OPEN, or it's in a maintenance window, or an operator drained it (§11.1) | dropped (`breaker_open`, `maintenance_window`, `route_drained`) |

**Hysteresis:** a route enters `degraded` at the threshold and leaves only when it is better than the threshold by a margin (`recover_margin`) for a full window. Without it, the route that just recovered gets all the traffic, degrades, and flaps.

Each change of state is one `RouteHealthChanged` event on the journal (stream `route`, key `<bank_middleware>/<rail>`, like `BreakerChanged`) and one `transfer.route_health` log line (§11.2).

### 5.4 Risk of failure

Each route has a **risk**: the estimated probability that a new attempt does not reach a final status within the class target. It is estimated with a Beta prior, so a route with few calls is neither trusted nor condemned on two data points:

```
risk = (bad + α) / (calls + α + β)
bad  = failed_counted + unknown + succeeded-but-slower-than-target
α, β = from declared_sla, worth `prior_weight` calls (default 50)
```

Risk is computed per route and per amount band when the band has enough volume (`min_calls`), because some banks fail large amounts more often (liquidity, limits). Beneficiary refusals don't count: they're the beneficiary's problem and would fail on any route.

## 6. Cost and pricing

### 6.1 The fee schedule

Each route has a fee schedule in `routing.yaml` (§10.3). All values are **(A)**: no stub contract states a price.

| Form | Example | Cost of a transfer |
| :--- | :--- | :--- |
| `flat` | BIFAST via A: `flat: 2500` | 2,500 |
| `percent` with `min` / `max` | RTGS via D: `percent: 0.01, min: 25000, max: 100000` | the percentage of the amount, clamped |
| `tiers` by monthly count | BIFAST via C: 2,500 up to 100,000 transfers a month, then 1,500 | the tier this month's count is in |

Amounts stay `int64` minor units; percentages are basis points in the code, never `float64` (repo rule). The month's count comes from `route_usage_daily` (§10.1).

### 6.2 How cost enters a decision

**Recommended: quality first, then cost.** Cost only orders routes that are already good enough. A cheap route that is likely to miss the SLA is not a saving.
1. Filters remove routes that are not allowed or `down` (§8.2).
2. Routes whose risk is above the class's `max_risk` are dropped, unless that would leave nothing.
3. The score (§8.3) weighs risk, speed, cost and preference, with weights per class. `instant` weighs cost lightly; `standard` weighs it heavily.

### 6.3 Actual fees

A bank middleware may report what the bank charged, in a new optional field `fee` (an `Amount`) on `contract.BankResult`. Bank C knows it (`fee_amt`); A, B and D leave it empty, and MOM records the expected cost instead. MOM stores `expected_cost` and `actual_fee` on the attempt, and reconciliation can later compare them with a bank's invoice (no contract has one today, T§8 #5).

## 7. Client policies and ad-hoc requests

### 7.1 What a policy says

| Field | Meaning |
| :--- | :--- |
| `client_id` | The payout-adapter client (`PAYOUT_CLIENTS`), e.g. `payments` |
| `kind` | `pin` (only these routes), `prefer` (these first), `exclude` (never these) |
| `bank_middlewares`, `rails` | The routes it names; a missing list means any |
| `match` (optional) | Narrows when it applies: `beneficiary_bank`, `amount` range, `service_class` |
| `mode` | For `pin`: `hard` (never another route) or `soft` (others only when the pinned routes are `down`) |
| `on_unavailable` | For a hard pin with every pinned route down: `defer` (wait, up to the class deadline) or `fail` (`FAILED RAIL_UNAVAILABLE` now) (Q2) |
| `valid_from`, `valid_until` | Ad-hoc requests usually expire. `valid_until` is required, at most `MOM_POLICY_MAX_DAYS` (default 90) away. |
| `reason`, `created_by` | Why, and who, as in IAM changes (10–500 characters) |

Example: "client `payments` uses only bank A for BIFAST until the end of the year" is `{client_id: payments, kind: pin, mode: hard, bank_middlewares: [bank-middleware-a], rails: [BIFAST], on_unavailable: defer, valid_until: 2026-12-31}`.

**Precedence:** `exclude` beats everything; then `pin`; then `prefer`. Two policies of the same kind for the same client and scope are refused when they conflict (a pin to A and a pin to C), so the outcome never depends on which row was read first. Policies never override the safety filters: a hard pin to a rail outside its window, or a route whose breaker is open, is still not used.

### 7.2 Where policies live

**Recommended: a table in MOM's database, changed by a CLI that records who and why** (Q1), like `money-out-middleware breaker --by`. Ad-hoc requests change often and need an audit trail; a YAML change needs a deploy and a review for something an operator does on a phone call. Each change is journaled as `PolicyChanged` (stream `policy`, key = policy id) and logged as `transfer.policy_change`. Later, an ops API and a console screen can manage them behind IAM access codes (`mom_policy_read`, `mom_policy_write`), as the IAM screens did (M4).

Policies are cached in each instance and reloaded every `MOM_POLICY_RELOAD` (5 s) and on `NOTIFY policy_changed`, so a change applies within seconds without a restart.

### 7.3 One-off hints on a single payout

A caller may also ask for a route on one payout: `routing_hint: {prefer_bank_middleware: "bank-middleware-a"}` on `POST /internal/v1/payouts`. **Recommended: only for clients granted it** (a `route_hint` flag in `PAYOUT_CLIENTS`), and always soft: a hint orders routes, it never forces one past a filter (Q8). Anything stronger is a policy, with its reason and actor.

### 7.4 Getting the client and class to MOM

The command needs to say who the transfer is for. **Recommended:** an additive `origin` object in the `TransferRequested` payload, filled in by payout-adapter:

```json
"origin": {"client_id": "payments", "service_class": "instant", "routing_hint": null}
```

- MOM refuses unknown fields today, so **MOM ships first** accepting `origin` as optional; payout-adapter starts sending it in the next release. A command without it gets `client_id = ""` (no policy applies) and a class derived from the amount (§3.1).
- *Amended:* `service_class` is sent only when the caller asked for one (Q4). Otherwise **MOM** derives it from the amount bands in `routing.yaml`'s `service_classes`, so rail knowledge stays in MOM. `origin` is part of the idempotency hash, so a retry with a different class is a conflict, as a different amount is today.

## 8. The routing engine v2

### 8.1 Shape of the chain

```
candidates (rail_order × bank_middlewares)
  → filters, in order: each keeps or drops, with a reason
  → scorers: each adds a component in [0, 1]
  → order: by total score, then a stable tie-break
  → exploration and share limits (§9.6)
  → decision v2, stored on the transfer
```

The `Rule` interface stays for filters. Scorers are a second interface, `Scorer.Score(ctx, req, cand) (float, string)`, registered the same way. Scores are computed with `float64`, which is fine: they order routes, they never touch money.

### 8.2 Filters

The six rules of today, plus five, in this order:

| Filter | Drops a candidate when | New? |
| :--- | :--- | :--- |
| `bmw_enabled` | the kill switch is off | |
| `rail_capability` | the rail isn't offered, or INTRABANK isn't to its home bank | |
| `amount_rail_limits` | the amount is outside the rail's limits | |
| `rail_window` | the rail is outside its window | |
| `maintenance_window` | the bank is in a declared maintenance window | new |
| `route_drained` | an operator drained the route (§11.1) | new |
| `client_policy` | an `exclude` matches, or a hard `pin` doesn't include it | new |
| `route_quota` | the route's daily amount or count cap is used up (§9.7) | new |
| `breaker_open` | the breaker is OPEN | |
| `health_gate` | the route is `degraded` and a route that isn't degraded remains, or its risk is above the class's `max_risk` and a route under it remains | new |
| `sla_feasible` | the route's p95 time to final is longer than the time left before the transfer's deadline, and a route that fits remains | new |

`intrabank_preference` becomes a scorer (§8.3), since it orders rather than filters. Filters that would empty the list on their own (`health_gate`, `sla_feasible`) only drop "when another remains": being late on a degraded route is better than failing on no route.

### 8.3 Score

```
score = w_risk · (1 − risk)
      + w_speed · (1 − min(1, p95_final / class_target))
      + w_cost · (1 − (cost − min_cost) / (max_cost − min_cost))   // 1 when all cost the same
      + w_pref · preference                                        // 1 for prefer/soft-pin/hint/home bank, else 0
```

Weights per class come from `routing.yaml`. Suggested start: `instant` 0.5 / 0.3 / 0.1 / 0.1; `standard` 0.35 / 0.05 / 0.5 / 0.1; `high_value` 0.6 / 0.2 / 0.1 / 0.1. The tie-break is a hash of `(transfer_id, bank_middleware, rail)`, so the same transfer always orders the same way (replayable), while equal routes share traffic.

The decision v2 keeps today's fields (`config_version`, `candidates`, `decisions`) and adds, per candidate, the components, the weights, the health state, the risk, the expected cost, the policy ids that applied and the snapshot time. `GET /transfers/{id}` shows it, so "why did this go to C?" has a stored answer.

### 8.4 Re-scoring at failover

Today a failover takes the next entry of the list made at routing time (`candidate_index`). **Recommended:** at each new attempt after the first, the dispatcher runs the chain again over the routes not yet tried, with the current health and the time left, and appends the result to the transfer as a `TransferRerouted` journal event (logged as `transfer.reroute`). The first attempt still uses the stored decision. If the re-run leaves nothing, the transfer fails as today (`FAILED` with the last attempt's reason), or defers if its class allows (§9.4).

### 8.5 Shadow mode

`MOM_ROUTING_MODE=shadow` runs v2 beside v1: v1 still decides, v2's decision is stored next to it, and a `transfer.route` line carries `shadow_diff: true` when the first candidate differs. This proves v2 on real traffic before it acts (Q11). `active` switches over; `v1` turns v2 off.

### 8.6 Simulation

`POST /routing/simulate` (ops API, read-only) takes a transfer (amount, bank code, client, class, optional time) and returns the decision v2 under the live config, health and policies, or under a candidate `routing.yaml` sent with it. `money-out-middleware routing simulate --file new.yaml --replay 2026-12-09` replays a day's transfers through a new config and reports how many would route differently, and the change in expected cost. Nothing is dispatched.

## 9. Resiliency

### 9.1 What happens to each kind of failure

| Failure | Today | Proposed |
| :--- | :--- | :--- |
| Never reached the bank (connection refused, BMW refused before the bank) | same-node retry with backoff, then next candidate | same, but a retry that can't finish before the deadline isn't scheduled: failover now |
| Definite failure, `retry_elsewhere` | next candidate in the frozen list | **re-scored** next candidate (§8.4), within the deadline |
| Definite failure, no `retry_elsewhere` | `FAILED` | same |
| `UNKNOWN` (timeout, 5xx) | inquire every 5 s up to 30 min, then `NEEDS_MANUAL_REVIEW` | inquire on a **schedule** (§9.3); the route's risk and health record it |
| Late event saying money moved | `NEEDS_MANUAL_REVIEW`, alert | same, and the route is marked `degraded` for `late_event_quarantine` (default 30 min) |
| Route degrading | used at full share until the breaker opens | dropped by `health_gate` as soon as it is `degraded` (§5.3) |

### 9.2 A time budget per transfer

Each transfer gets `sla_deadline` = received + its class deadline. The dispatcher doesn't start a same-node retry, a failover or a deferral that can't finish by then, judged by the route's p95 time to final. When the deadline passes with no attempt open, the transfer fails (`FAILED`, the last reason, or `RAIL_UNAVAILABLE` if none was tried) and the core voids the debit, so the money is back with the user. A transfer with an attempt open at the deadline is **not** failed: the bank may be paying. It continues on inquiry, and a `transfer.sla` warning is logged (§11.2).

### 9.3 Inquiry schedule

`MOM_INQUIRY_INTERVAL` (one fixed 5 s) becomes a schedule per class, e.g. `instant: [2s, 3s, 5s, 10s, 30s, 1m…]`: most ambiguous answers resolve within seconds, so the first inquiries come fast, and later ones back off to spare a struggling bank. The total stays `MOM_INQUIRY_FOR`.

### 9.4 Deferral instead of failure

Today a transfer with no candidate fails at once (`CUTOFF` or `RAIL_UNAVAILABLE`). **Recommended (Q7):** a class marked `deferrable` (`standard`, and `instant` under a hard pin with `on_unavailable: defer`) waits instead, in `ROUTED` with `next_dispatch_at` (*Amended:* the column the same-node backoff already uses), and is routed again when a window opens, a breaker closes or a drained route returns, until its deadline. No new state is needed: `ROUTED → DISPATCHING` and `ROUTED → FAILED` already exist. A deferral is journaled (`TransferDeferred`) and logged.

### 9.5 Bulkheads

Each bank middleware gets its own `concurrency` (calls in flight) and `rate_per_s` in `routing.yaml`. The dispatcher keeps a pool per bank middleware instead of one shared pool, so a bank holding calls for 25 s fills only its own pool. A transfer whose best route's pool is full waits for the next run, or goes to the next route if the wait would break `sla_feasible`. *Amended (O6.2):* in `active` mode the wait is bounded by `MOM_POOL_PATIENCE` (500 ms after the transfer was received, so the wait stays inside SLI-1's 2 s; a pool that stays full is a slow bank) and by the class's `target_p95` as well as the deadline, and a waiting transfer goes behind the others in the queue: with only the deadline (15 min for `instant`), one slow bank's backlog missed a 60 s target. Per-route `timeout` can be shorter than the global `MOM_BMW_TIMEOUT` for fast rails (BIFAST answers in seconds); a timeout still means `UNKNOWN` and an inquiry, never a re-send.

### 9.6 Spreading load and keeping measurements fresh

- **`max_share`** (default 70 %): no route takes more than this share of a class's transfers in a window while another healthy route exists. It limits the damage when the favourite route fails silently, and it is what keeps the second-best route warm.
- **Exploration** (default 2 %): a small share of transfers goes to a healthy route that isn't first, so every route keeps fresh measurements. Never to a `degraded` or `down` route, and never against a client policy.
- **Recovery ramp:** a route leaving `down` or `degraded` gets a rising share (5 %, 25 %, 50 %, then normal, a step per window) rather than all of its old traffic at once.

### 9.7 Quotas and liquidity

A route can have `daily_amount` and `daily_count` caps (`route_quota`), counted in `route_usage_daily` in the transaction that claims an attempt, and given back when the attempt fails without reaching the bank (*Amended*). Their main use is prefunded liquidity: a source account at a bank holds a known amount, and D's `INSUFFICIENT_SOURCE_FUNDS` today is learned one failed transfer at a time. The cap is configuration; reading balances from the banks needs contracts they don't have (Q10).

## 10. Data model, contracts and configuration

### 10.1 MOM database (`money_out`, additive migrations from `007`)

| Change | Columns | Notes |
| :--- | :--- | :--- |
| `transfers` + | `client_id`, `service_class`, `sla_deadline`, `routing_mode`, `routing_shadow` | `routing` keeps the decision that acted, now v2; `routing_shadow` the v2 decision in shadow mode (*Amended*). Deferral uses the existing `next_dispatch_at`. |
| `attempts` + | `first_answer_at`, `final_at`, `score`, `risk`, `expected_cost`, `actual_fee`, `fee_currency` | Filled from O1 (timing) and O3 (cost) |
| `route_stats` new | `(bank_middleware, rail, minute)` PK, `calls`, `succeeded`, `failed_definitive`, `failed_counted`, `unknown`, `first_answer_hist`, `final_hist` (int arrays) | Written by the health job only; kept 30 days |
| `route_health` new | `(bank_middleware, rail)` PK, `state`, `since`, `drained_by`, `drain_reason`, `version` | Changed by compare-and-set, each change journaled, like `breakers` |
| `route_usage_daily` new | `(bank_middleware, rail, business_date)` PK, `count`, `amount` | Quotas and volume tiers |
| `client_policies` new | `policy_id`, `client_id`, `kind`, `mode`, `bank_middlewares[]`, `rails[]`, `match` JSONB, `on_unavailable`, `valid_from`, `valid_until`, `reason`, `created_by`, `created_at`, `retired_at`, `retired_by`, `version` | Rows are retired, never deleted |

### 10.2 Contracts

| Contract | Change | Compatibility |
| :--- | :--- | :--- |
| `TransferRequested` payload | optional `origin {client_id, service_class, routing_hint}` | MOM accepts it before payout-adapter sends it (§7.4). `schema_version` stays 1. |
| `POST /internal/v1/payouts` | optional `service_class`, `routing_hint` | Additive; `routing_hint` refused with `invalid_input` for a client without the grant |
| `contract.BankResult` | optional `fee` (`Amount`) | MOM reads HTTP answers leniently, but refuses unknown fields in `BankStatusReported` (`DecodePayload`), so **MOM ships first**, then the bank middlewares |
| `TransferSucceeded` / `TransferFailed` | optional `sla_met`, `service_class` | payout-adapter refuses unknown fields in results (`payout.result_applied` `invalid_input`), so **payout-adapter ships first**, then MOM |
| Journal | new event types `TransferRerouted`, `TransferDeferred`, `RouteHealthChanged` (stream `route`), `PolicyChanged` (stream `policy`) | New types; existing readers skip what they don't know |

### 10.3 `routing.yaml` version 2

Version 1 files still load, with every new section at its default (no cost, no classes beyond `instant`, health gate off). An excerpt of version 2; values are **(A)**:

```yaml
version: 2
currency: IDR
rail_order: [INTRABANK, BIFAST, RTOL, SKNBI, RTGS]

service_classes:
  instant:    {rails: [INTRABANK, BIFAST, RTOL], target_p95: 60s, deadline: 15m, max_risk: 0.05,
               inquiry: [2s, 3s, 5s, 10s, 30s, 1m], deferrable: false,
               weights: {risk: 0.5, speed: 0.3, cost: 0.1, preference: 0.1}}
  standard:   {rails: [SKNBI, BIFAST], target_p95: 4h, deadline: "15:00", max_risk: 0.10, deferrable: true,
               weights: {risk: 0.35, speed: 0.05, cost: 0.5, preference: 0.1}}
  high_value: {rails: [RTGS, BIFAST], target_p95: 30m, deadline: window_close, max_risk: 0.02, deferrable: true,
               weights: {risk: 0.6, speed: 0.2, cost: 0.1, preference: 0.1}}

bank_middlewares:
  - name: bank-middleware-a
    rails: [BIFAST, RTOL]
    declared_sla: {availability: 99.5, p95_final: 10s}
    maintenance: [{weekday: SUN, open: "23:00", close: "01:00"}]
    limits: {concurrency: 20, rate_per_s: 50, timeout: 15s}
    quota: {BIFAST: {daily_amount: 50000000000}}
  - name: bank-middleware-c
    rails: [BIFAST]
    declared_sla: {availability: 99.0, p95_final: 45s}    # async: ACK-1, ACK-2, execute
    limits: {concurrency: 10, rate_per_s: 20}

pricing:
  bank-middleware-a: {BIFAST: {flat: 2500}, RTOL: {flat: 6500}}
  bank-middleware-c: {BIFAST: {flat: 2500, tiers: [{from_month_count: 100000, flat: 1500}]}}
  bank-middleware-d: {BIFAST: {flat: 2500}, SKNBI: {flat: 2900}, RTGS: {percent_bp: 1, min: 25000, max: 100000}}

health:
  window: 5m
  min_calls: 20
  prior_weight: 50
  degraded: {success_below: 0.97, unknown_above: 0.01, latency_above: 8s}
  recover_margin: 0.01
  late_event_quarantine: 30m

distribution: {max_share: 0.7, exploration: 0.02, recovery_ramp: [0.05, 0.25, 0.5]}

filters: [bmw_enabled, rail_capability, amount_rail_limits, rail_window, maintenance_window,
          route_drained, client_policy, route_quota, breaker_open, health_gate, sla_feasible]
scorers: [risk, speed, cost, preference]
```

The whole file is validated before it's used, as today: a weight set must sum to 1, every priced route must exist, every class's rails must be known, every duration positive. A bad file is refused and the live one stays (`transfer.routing_config` `invalid_config`).

## 11. Operations and observability

### 11.1 Ops API and CLI

| | What |
| :--- | :--- |
| `GET /routes/health` | Every route: state, breaker, risk, success and `UNKNOWN` rates, p50/p95 first answer and final, declared SLA, expected cost, today's usage and quota, share in the last window. `GET /bank-middlewares/health` stays, as a subset. |
| `GET /sla?class=&from=&to=` | SLI-1 to SLI-5 per class, and per class the routes it depended on (§3.3) |
| `POST /routing/simulate` | §8.6 |
| `money-out-middleware route drain|undrain <bmw>/<rail> --by --reason` | Takes a route out of new routing without forcing its breaker; inquiries continue. For planned work the maintenance calendar doesn't cover. |
| `money-out-middleware policy add|list|retire …  --by --reason` | §7.2 |
| `money-out-middleware routing simulate --file --replay <date>` | §8.6 |

RUNBOOK gains: reading a route's health; draining a bank before maintenance; adding an ad-hoc client pin and its expiry; what an SLA burn alert means and what to do.

### 11.2 Log events (draft catalog entries)

All in the `transfer` domain (money-out-middleware), following the convention. Error-level ones get a panel in `money-out.json`, and the C1 one is countable by outcome.

| `event` | Class | Level by outcome | `reason` values | Notes |
| :--- | :--- | :--- | :--- | :--- |
| `transfer.route` (extended) | C2 | as today | as today, plus denied `policy_unsatisfiable` (a hard pin with `on_unavailable: fail` and no pinned route up) | Adds `service_class`, `client_id`, `score`, `risk`, `expected_cost`, `policies`, `shadow_diff`. No rename. |
| `transfer.reroute` | C2 | success=info | `failover`, `deferral_ended` | `transfer_id`, `attempt_no`, `from`, `to` routes, `score` |
| `transfer.defer` | C2 | success=info, failure=warn (deadline reached: `FAILED`) | `no_route`, `pin_unavailable`, `quota_exhausted`; failure: `deadline` | `next_dispatch_at`, `sla_deadline` |
| `transfer.route_health` | C4 | success=info (back to `healthy`), failure=warn (`degraded`), failure=error (`down` by breaker, or quarantined) | `low_success`, `high_unknown`, `high_latency`, `late_event`, `drained`, `maintenance`, `breaker_open` | `bank_middleware`, `rail`, `from_state`, `to_state`, `success_rate`, `unknown_rate`, `p95_ms` |
| `transfer.policy_change` | C1 | success=info, denied=warn, failure=error | denied: `invalid_input`, `reason_required`, `conflict`, `not_found`; failure: `pg_error` | `policy_id`, `client_id`, `kind`, `actor`; never the reason text |
| `transfer.sla` | C3 | failure=warn | `deadline_passed_open` (an attempt still open at the deadline), `deadline_failed` (failed at the deadline, voided) | `service_class`, `age_ms`, `bank_middleware` |
| `transfer.state_change` (extended) | C2 | as today | – | Terminal states add `age_ms` (since received), `service_class` and `sla_met`, so SLI-2 can be counted from logs |

### 11.3 Dashboards and alerts

- **`money-out.json`, new row "Orchestrator":** SLI attainment per class against target; time to final p50/p95/p99 per class; share of transfers per route; route state timeline; risk per route; cost per transfer and SLI-5; policy matches; reroutes and deferrals.
- **Alerts** in `deploy/grafana/provisioning/alerting/ledger.yaml` (checked with `make check-alerts`):
  - `money-out-sla-burn` (page): SLI-2 error budget burning at 14× over 1 h and 5 min (multi-window burn rate), per class.
  - `money-out-route-degraded` (ticket): a route `degraded` or quarantined for over 15 min.
  - `money-out-single-route` (ticket): a class with only one route not `down` during its hours. *Amended (O6, Mac regression):* only when the others that are open went down; a class whose rail windows open a single route (`high_value`: RTGS from 06:30, SKNBI from 08:00) isn't flagged while that route is up.
  - `money-out-pin-unavailable` (ticket): transfers deferred or failed because a hard pin's routes are down.

## 12. Milestones

Each milestone is one or more PRs with test evidence, and the full regression runs on main before the next one starts.

| Milestone | What | Done when |
| :--- | :--- | :--- |
| **O0** This TRD | Review, answers to §13 | Approved |
| **O1** Measure | `origin` on the command (MOM first, then payout-adapter); `client_id`, `service_class`, `sla_deadline` on transfers; attempt timing; `route_stats` and the health job; `GET /routes/health`, `GET /sla`; the terminal `age_ms` fields; the Orchestrator dashboard row. **Routing unchanged.** | A load run (k6 through payout-adapter) and a fault run (simulator `delay` on one bank) show per-route SLIs on the dashboard; the 16 money-out e2e scenarios still pass |
| **O2** Engine v2 | Filters and scorers; `routing.yaml` v2 (v1 still loads); decision v2; re-scoring at failover; `maintenance_window`, `route_drained`; shadow mode; `routing simulate` | Shadow run: every difference from v1 explained; v1 config gives v1 decisions; e2e green with `active` |
| **O3** Cost | `pricing`; expected cost on attempts; `fee` on `BankResult` (bank C first); the cost scorer; SLI-5 | With two equally healthy routes, the cheaper one gets the traffic; with the cheaper one degraded, it doesn't |
| **O4** Client policies | `client_policies`, the CLI, `PolicyChanged`, `client_policy` filter and preference; deferral (*Amended:* moved from O5, a hard pin needs it); payout `routing_hint` for granted clients; IAM codes reserved for a later console screen | Hard pin never violated (property test); exclude beats pin; expiry ends a policy within one reload |
| **O5** Resiliency | `health_gate` with hysteresis; per-BMW bulkheads and timeouts; time budget and `sla_feasible`; inquiry schedule; deferral on cut-off for deferrable classes; `max_share`, exploration, recovery ramp; quotas; late-event quarantine | The chaos scenarios in §14 pass |
| **O6** SLA proof | Burn-rate and route alerts; RUNBOOK; a report like the November load test: SLIs with all banks healthy, with each bank in turn degraded and down, and the cost of each | SLI-2 holds for `instant` with any one of A, C, D down or slow; the report states the single-bank classes (§3.3) |

## 13. Open questions

| # | Question | Recommended |
| :--- | :--- | :--- |
| **Q1** | Client policies: in `routing.yaml` (reviewed, deployed) or in MOM's database with a CLI (immediate, audited)? | **Database with CLI**, actor, reason and expiry (§7.2) |
| **Q2** | A hard pin whose routes are all down: wait, fail, or use another bank? | **Wait up to the class deadline, then fail** (the debit is voided). Falling back is the `soft` mode, chosen per policy. |
| **Q3** | The service classes and their targets (§3.1) | **Accept as a starting point**, fix the numbers after O1 measures today's routes |
| **Q4** | Who picks the class: the caller, or derived from the amount? | **Derived by default**; the caller may ask for `standard` or `instant` |
| **Q5** | Fees: only for choosing routes, or also charged to the client or booked in the ledger? | **Only for routing and reporting** in this program; booking stays a later decision (T Q9) |
| **Q6** | Active health probes (a non-money call to each bank every minute) as well as measurements? | **No for now.** Passive measurements plus breakers. A probe that isn't a transfer doesn't prove transfers work. |
| **Q7** | Defer instead of failing at once when no route is open (`CUTOFF`)? This changes today's behaviour. | **Yes for deferrable classes**, within their deadline; `instant` keeps failing fast |
| **Q8** | One-off route hints on a payout | **Soft, and only for clients granted it** |
| **Q9** | Classes served by one bank only (> 250 M: D; RTOL: A) | **State the caveat in the SLA report**; plan a second RTGS route when a contract exists |
| **Q10** | Liquidity per bank: configured caps, or real balances? | **Configured daily caps** now; balances need bank contracts |
| **Q11** | Shadow mode before v2 acts? | **Yes**, at least one load and one fault run |

## 14. Testing

Follows the repo's rules: TDD, isolated compose projects, real output in each PR's test evidence.

| Area | Tests |
| :--- | :--- |
| **Filters and scorers** | Table tests per filter and scorer; v1 config through v2 gives v1's order; the tie-break is stable for a transfer and spreads across transfers |
| **Health** | Roll-up from attempts; Beta prior with 0, few and many calls; hysteresis (no flapping on a route oscillating around the threshold); staleness bound |
| **Policies** | Precedence; conflicts refused; expiry; a hard pin is never violated over 10,000 random transfers and route states (property test) |
| **Invariants** | Never two open attempts (the index refuses a hedge); never a failover from `UNKNOWN`; deadline never fails a transfer with an open attempt |
| **e2e** (`make test-money-out-e2e`, new scenarios; *Amended:* named `TestOrch_NN_*` in the plan) | 17 a degraded bank (simulator `delay`) stops getting new transfers before its breaker opens; 18 failover goes to the best route at the time, not the stored second; 19 hard pin with its bank down defers, then fails at the deadline and the debit is voided; 20 soft pin falls back; 21 cheaper of two healthy routes wins; 22 quota exhausted moves traffic; 23 `standard` received after cutoff waits for the window; 24 bulkhead: one hung bank doesn't delay transfers to the others |
| **Chaos and load** | k6 through payout-adapter with the simulators' faults (`delay`, `timeout`, `5xx`, `pending-then-success`) applied to one bank at a time; SLI-2 per class from the dashboard; the O6 report |
| **Mutation checks** | Remove `health_gate` → scenario 17 fails; freeze the candidate list again → 18 fails; let a hard pin fall back → the property test fails; let the deadline fail an open transfer → the invariant test fails |

## 15. Risks

| Risk | Mitigation |
| :--- | :--- |
| **Herding and flapping:** every instance moves all traffic to the same "best" route, overloads it, and swings back | One shared snapshot (the health job), hysteresis, `max_share`, the recovery ramp |
| **Stale or thin data** on a route that gets little traffic | The Beta prior from the declared SLA, exploration, `min_calls` before a state change |
| **Cost optimisation hurting the SLA** | Quality first: `max_risk` and the health gate run before the cost scorer (§6.2) |
| **Client pins concentrating risk** on one bank | `money-out-pin-unavailable` alert, expiry required, pins never beat safety filters |
| **Hard-to-explain decisions** | Decision v2 stores every component; `simulate` and replay answer "what if" before a change |
| **More ambiguous outcomes from shorter timeouts** | A timeout is still `UNKNOWN` and an inquiry; SLI-4 tracks it; per-route timeouts are opt-in |
| **Config mistakes** reaching production | Validation, shadow mode, replay of a past day before applying |
| **Scope**: six milestones touch the heart of MOM | O1 changes no routing, O2 runs in shadow first, and each milestone stands on its own if the program stops there |
