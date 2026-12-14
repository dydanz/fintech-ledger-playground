# Money-out orchestrator: O6 SLA report

Orchestrator phase O6, task O6.2 (issue #183; plan: `2026-12-10 Development Plan - MOM Orchestrator.md`; TRD: `2026-12-10 TRD - MOM Orchestrator.md`, T§3, T§12 O6). It reruns the O1 baseline's load (`2026-12-10 Orchestrator Baseline.md`) with the orchestrator acting (`MOM_ROUTING_MODE=active`), adds each of banks A, C and D in turn slow, down and timing out, and reports SLI-1 to SLI-5 per class against the O1 baseline and the targets set in Q3.

**The pass bar** (plan, O6.2 step 2): SLI-2 for `instant` holds with any one of A, C, D down or slow. A miss becomes a new task, not a lower bar.

Every number below comes from a run of `make load-money-out` (`scripts/load/money-out-baseline.sh`), copied from its `report.md` or computed from the same saved JSON (`GET /sla`, `GET /routes/health`). Nothing was edited or estimated by hand. The raw files of every pass are in the folder beside this report.

## 1. Result

**Pass.** In the final pass `instant` met every target in all eleven scenarios, with each of banks A, C and D in turn slow, down and timing out:

- SLI-2 (final within 60 s, target 95 %): 98.5 % at worst (bank C slow), 100 % in eight of eleven.
- SLI-1 (received to first dispatch, p99 under 2 s): 1.1 s at worst.
- SLI-3 (success, 99.5 %): 100 % in every scenario. Every one of the pass's 31,430 transfers that could be paid was paid; the other 1,579 were `high_value` on a Sunday (§6).
- SLI-4 (parked for review, under 0.1 %): none, in any scenario.

It took four passes. Pass 1 missed with bank C slow (76.3 %) and bank A down (SLI-3 99.2 %); each miss became a fix (#185, #186, #187, #188) and the scenarios were rerun on a fresh stack (§5). Not measured: `high_value` on SKNBI and RTGS, closed on a Sunday, and `standard`, which the load mix doesn't reach (§6, §8).

## 2. How it was run

| | |
| :--- | :--- |
| Code | the final pass: the O6.2 branch, `main` (O1 to O5, O6.1 #184) with the fixes #185, #186, #187 and #188 merged in (`MOM_POOL_PATIENCE` 500 ms) |
| Where | the cloud development container, 4 CPUs, 16 GB, one fresh `docker compose -p momo1 --profile money-out` stack per pass (volumes removed): one money-out-middleware instance, the four bank middlewares and simulators, payout-adapter, ledger-api, ledger-worker, iam-api, Loki, Alloy, Grafana |
| Routing | `MOM_ROUTING_MODE=active` (the compose default), the shipped `config/money-out/routing.yaml` |
| Load | `scripts/load/money-out.js`: 5 payouts/s through payout-adapter for 10 min per scenario, about 3,000 per scenario |
| Mix | as O1: 70 % 10 k–1 M IDR to another bank (BIFAST), 15 % to bank 014 (INTRABANK, bank B), 10 % 50–250 M, 5 % 300–900 M (`high_value`) |
| When | a Sunday (WIB): outside the SKNBI and RTGS windows, so every `high_value` transfer failed `CUTOFF` at once (§6) |
| Readings | MOM's `GET /sla` for each scenario's window and `GET /routes/health` at its end, after 90 s of drain with the faults cleared |

```
run: cloud-o6-pass4-20261213-0616
commit: 929ba3f (0 local changes)
host: Linux 6.18.44-fc-v1607 x86_64
docker: 4 CPUs, 16868585472 bytes, server 29.9.3
scenarios: healthy delay-a delay-c 5xx-a delay-d down-a down-c down-d timeout-a timeout-c timeout-d
rate: 5/s, duration: 10m, accounts: 20, drain: 90s
started: 2026-12-13T06:17:37Z (Sun 13:17 WIB: SKNBI/RTGS windows decide high_value)
```

| Scenario | Fault (`scripts/load/money-out-faults.sh` or `docker compose stop`), for the whole 10 min |
| :--- | :--- |
| healthy | none |
| delay-a, delay-c, delay-d | that bank answers every transfer call after 15 s |
| 5xx-a | bank A answers `503` without processing |
| down-a, down-c, down-d | that bank's simulator is stopped: its bank middleware can't reach the bank |
| timeout-a, timeout-c, timeout-d | that bank processes the transfer, then holds its answer 30 s, past its bank middleware's `BMW_BANK_TIMEOUT` (20 s): MOM gets no answer in time (`UNKNOWN`) and its status inquiries find the result |

New since O1: `delay-d`, the `down-*` and `timeout-*` scenarios (`scripts/load/money-out-baseline.sh`).

## 3. `instant` against its targets

SLI-1 is received to the first dispatch; SLI-2 is the share final within 60 s; SLI-3 leaves beneficiary refusals out; SLI-4 is the share parked in `NEEDS_MANUAL_REVIEW`; SLI-5 is the cost paid over the cheapest kept route's expected cost (ARCHITECTURE §5.5).

| Scenario | SLI-1 decision p99 (< 2 s) | SLI-2 within 60 s (≥ 95 %) | final p95 / p99 | SLI-3 success (≥ 99.5 %) | SLI-4 parked (< 0.1 %) | SLI-5 cost efficiency |
| :--- | ---: | ---: | :--- | ---: | ---: | ---: |
| healthy | ✅ 384 ms | ✅ 100.0 % (2860/2860) | 5.3 s / 5.4 s | ✅ 100.0 % | ✅ 0.0 % (0) | 101.4 % |
| delay-a | ✅ 964 ms | ✅ 100.0 % (2872/2872) | 5.3 s / 17.7 s | ✅ 100.0 % | ✅ 0.0 % (0) | 101.2 % |
| delay-c | ✅ 1.0 s | ✅ 98.5 % (2827/2870) | 5.6 s / 127.6 s | ✅ 100.0 % | ✅ 0.0 % (0) | 102.1 % |
| delay-d | ✅ 1.1 s | ✅ 100.0 % (2857/2857) | 832 ms / 20.3 s | ✅ 100.0 % | ✅ 0.0 % (0) | 100.7 % |
| 5xx-a | ✅ 391 ms | ✅ 100.0 % (2836/2836) | 5.3 s / 5.4 s | ✅ 100.0 % | ✅ 0.0 % (0) | 100.2 % |
| down-a | ✅ 395 ms | ✅ 100.0 % (2830/2830) | 5.3 s / 5.4 s | ✅ 100.0 % | ✅ 0.0 % (0) | 100.3 % |
| down-c | ✅ 391 ms | ✅ 100.0 % (2862/2862) | 5.4 s / 5.4 s | ✅ 100.0 % | ✅ 0.0 % (0) | 152.8 % |
| down-d | ✅ 397 ms | ✅ 100.0 % (2872/2872) | 696 ms / 808 ms | ✅ 100.0 % | ✅ 0.0 % (0) | 136.5 % |
| timeout-a | ✅ 711 ms | ✅ 100.0 % (2847/2847) | 5.3 s / 5.4 s | ✅ 100.0 % | ✅ 0.0 % (0) | 101.8 % |
| timeout-c | ✅ 697 ms | ✅ 99.5 % (2846/2860) | 5.4 s / 5.7 s | ✅ 100.0 % | ✅ 0.0 % (0) | 133.2 % |
| timeout-d | ✅ 805 ms | ✅ 100.0 % (2864/2864) | 740 ms / 1.4 s | ✅ 100.0 % | ✅ 0.0 % (0) | 128.8 % |

- **Slow** (`delay-*`): the slow bank's first transfers wait out its 15 s answer, then the health gate moves traffic off it. Bank C slow is the lowest, 98.5 %: its 43 misses are the transfers sent to C before it was judged, and a few sent again by the recovery ramp (§8).
- **Down** (`down-*`) and **5xx**: a refused or failing call is failed over at once, so nothing waits: 100 %.
- **Timeouts** (`timeout-*`, for SLI-4): the bank holds its answer past the bank middleware's 20 s timeout, so MOM gets `UNKNOWN` and its status inquiries find the result. Timeouts count for the breaker (P§3.3): bank D's breaker opened 33 s into `timeout-d` and its route was `degraded` on `high_unknown` at 63 s, so the timing-out route took only 23 (A), 14 (C) and 23 (D) attempts in 10 minutes. Every A and D attempt was found `SUCCEEDED` by an inquiry (D: 25.5 s on average). Bank C's 14 ended `FAILED` (`OTHER`) after about 131 s, when bank C reported their sessions `EXPIRED` (its held answer outlived the session), and were then failed over and paid elsewhere: those are `timeout-c`'s 14 misses (99.5 %). No transfer reached `MOM_INQUIRY_FOR`, so none was parked: SLI-4 0 %.
- With A's BIFAST quota used up from `down-c` on (§7), bank A's `instant` share in `timeout-a` was its RTOL route.

The attempt-level numbers here and in §7 and §8 were read from the run's database before the stack was stopped: the queries and their output are in the final pass's `db-queries/` folder (`pass4-queries.txt`; `late4-delay-c.txt` from `late2.sql`, `sli1-delay-c-pass4.txt` from `sli1.sql`). The breaker and route-health transitions are money-out-middleware's `transfer.breaker` and `transfer.route_health` log lines (`pass4-timeout-transitions.jsonl`, the fields that matter).

## 4. Against the O1 baseline

O1 ran routing v1 (strict preference, no health, no bulkheads) on the same mix and rate, on a Thursday afternoon.

| Scenario | O1 `instant` SLI-2 / final p95 | O6 `instant` SLI-2 / final p95 | O1 `high_value` final p95 |
| :--- | ---: | ---: | ---: |
| healthy | 100.0 % / 367 ms | 100.0 % / 5.3 s | 6.2 s |
| delay-a | 7.9 % / 432.8 s | 100.0 % / 5.3 s | 435.0 s |
| delay-c | 100.0 % / 376 ms | 98.5 % / 5.6 s | 6.2 s |
| 5xx-a | 100.0 % / 806 ms | 100.0 % / 5.3 s | 6.2 s |

O1's routing v1 sent every `instant` transfer to bank A first, so a slow A held all of them (7.9 % within 60 s). The orchestrator moves traffic off a slow route within its first minute (`health_gate`, O5.1) and keeps the waiting ones off a full pool (bulkheads, O5.3, and the fixes in §5): 100 %.

The healthy `instant` final p95 went from 367 ms to 5.3 s, still well inside the 60 s target. That is the distribution (O5.6) at work, not a slowdown: `max_share` 0.7 sends about a quarter of `instant` to bank D's BIFAST, which settles only after the bank middleware's status polls (about 5 s), where v1 sent nearly all of it to A, which answers at once. With D down, the p95 falls back to 696 ms. The price buys a second route kept warm, measured and ready, which is what made the slow-A and down-A scenarios hold.

O1 ran only four scenarios, so the others have no O1 row.

## 5. How the misses were found and fixed

The run was made four times. Each miss became its own fix, as the plan asks, and the next pass reran every scenario on a fresh stack. `instant`, SLI-2 / SLI-1 p99 / SLI-3 per pass ("not run": the pass didn't reach it):

| Scenario | Pass 1: before the fixes | Pass 2: #185 first commit, #186, #187 | Pass 3: + `MOM_POOL_PATIENCE` 2 s | Pass 4: final, 500 ms |
| :--- | ---: | ---: | ---: | ---: |
| healthy | 100.0 % / 389 ms / 100.0 % | 100.0 % / 382 ms / 100.0 % | 100.0 % / 380 ms / 100.0 % | 100.0 % / 384 ms / 100.0 % |
| delay-a | 100.0 % / 891 ms / 100.0 % | 100.0 % / 1.4 s / 100.0 % | 100.0 % / 1.3 s / 100.0 % | 100.0 % / 964 ms / 100.0 % |
| delay-c | 76.3 % / 239.4 s / 100.0 % | 91.1 % / 59.4 s / 100.0 % | 98.4 % / 2.2 s / 100.0 % | 98.5 % / 1.0 s / 100.0 % |
| delay-d | 97.0 % / 76.9 s / 100.0 % | not run | not run | 100.0 % / 1.1 s / 100.0 % |
| 5xx-a | 100.0 % / 404 ms / 100.0 % | 100.0 % / 397 ms / 100.0 % | not run | 100.0 % / 391 ms / 100.0 % |
| down-a | 100.0 % / 406 ms / 99.2 % | not run | not run | 100.0 % / 395 ms / 100.0 % |
| down-c | 100.0 % / 401 ms / 100.0 % | not run | not run | 100.0 % / 391 ms / 100.0 % |
| down-d | 100.0 % / 399 ms / 99.9 % | not run | not run | 100.0 % / 397 ms / 100.0 % |
| timeout-a | not run | not run | not run | 100.0 % / 711 ms / 100.0 % |
| timeout-c | not run | not run | not run | 99.5 % / 697 ms / 100.0 % |
| timeout-d | not run | not run | not run | 100.0 % / 805 ms / 100.0 % |

- **Pass 1** (the code as merged after O5 and O6.1): bank C slow put 76.3 % of `instant` within 60 s, a miss. Two causes. (1) Head-of-line blocking: a transfer waiting for C's full pool went back to the dispatcher's queue without its place moving, and the queue is read oldest first, 100 at a time, so once 100 transfers waited for C every other bank's transfers waited too (B and D transfers waited about 100 s for their first attempt). (2) A transfer waited for a full pool as long as its `sla_deadline` (15 min for `instant`) allowed, not its class's `target_p95` (60 s, TRD §9.5). Bank A down also missed SLI-3 (99.2 %): a degraded route with too few calls to judge never came back, and a transfer whose stored routes had all become unusable failed instead of being routed again. Fixes: #185 (no head-of-line blocking; the wait is bounded by the target), #186 (a degraded route with too few calls for a whole `health.window` comes back on the recovery ramp, `no_recent_calls`), #187 (when every remaining stored route is unusable, routing v2 runs again over the untried ones, `no_route_left`).
- **Pass 2** (with #185's first commit, #186, #187): bank C slow reached 91.1 %, still a miss. About 160 transfers routed to C first waited up to the full 60 s for C's pool before trying another route. Fix: `MOM_POOL_PATIENCE`, a transfer received longer ago than that takes the next route with room. The container was restarted during this pass, so it stopped after four scenarios.
- **Pass 3** (patience 2 s): bank C slow reached 98.4 %, but SLI-1's p99 rose to 2.2 s, over its 2 s target: SLI-1 counts from receipt to the first dispatch, so the 2 to 3.1 s that 172 transfers waited before spilling to D counted against it. Fix: the default patience is 500 ms (#188). Stopped after three scenarios.
- **Pass 4** (500 ms, the final code): every scenario on a fresh stack.

## 6. Single-bank classes and `high_value` (T§3.3)

The routes that can carry each class are its `routing.yaml` rails on each enabled bank middleware (INTRABANK left out). `GET /routes/health` `classes` shows them, and `transfer.class_routes` / the `money-out-single-route` alert (O6.1) watch them.

| Class | Routes | With one bank down |
| :--- | :--- | :--- |
| `instant` | A BIFAST, A RTOL, C BIFAST, D BIFAST | three or two routes left: never single-bank |
| `standard` | A BIFAST, C BIFAST, D BIFAST (SKNBI only at D) | two routes left |
| `high_value` | D SKNBI, D RTGS | **single-bank**: only bank D has SKNBI and RTGS. With D down there is no route: `money-out-single-route` raises a `no_route` ticket, and a D outage fails or defers every `high_value` transfer (deferrable, 30 min deadline). The alert counts routes, not banks, so it doesn't flag the single bank while D's two routes are up, nor RTGS alone before SKNBI opens (*corrected after the report: the first version said it raised a ticket all day*) |

No class used a single bank middleware in any scenario of the final pass (`single_bank_middleware`, set only when a class used one, is absent from every `GET /sla` row), because `high_value` never reached a bank: the run was on a Sunday, outside the SKNBI and RTGS windows, so every `high_value` transfer failed `CUTOFF` at routing (SLI-3 0 %, decided within 200 ms; SLI-2 counts them as final in time). Its SLA under D down or slow is therefore not measured by this report. The plan's single-bank answer for it is the class_routes ticket, not a second route: no other bank stub offers SKNBI or RTGS.

| Scenario | Transfers | Final p95 | SLI-2 | SLI-3 |
| :--- | ---: | :--- | ---: | ---: |
| healthy | 141 | 194 ms | 100.0 % | 0.0 % |
| delay-a | 129 | 195 ms | 100.0 % | 0.0 % |
| delay-c | 131 | 198 ms | 100.0 % | 0.0 % |
| delay-d | 143 | 196 ms | 100.0 % | 0.0 % |
| 5xx-a | 165 | 193 ms | 100.0 % | 0.0 % |
| down-a | 171 | 200 ms | 100.0 % | 0.0 % |
| down-c | 139 | 196 ms | 100.0 % | 0.0 % |
| down-d | 129 | 195 ms | 100.0 % | 0.0 % |
| timeout-a | 154 | 197 ms | 100.0 % | 0.0 % |
| timeout-c | 140 | 192 ms | 100.0 % | 0.0 % |
| timeout-d | 137 | 187 ms | 100.0 % | 0.0 % |

## 7. Cost (SLI-5)

SLI-5 is the fee paid (bank C reports its own; the others' expected cost) over the expected cost of the cheapest route each transfer's decision kept, for successful transfers. `instant`, final pass:

| Scenario | Cost paid (IDR) | Cheapest kept (IDR) | SLI-5 |
| :--- | ---: | ---: | ---: |
| healthy | 6,080,000 | 5,995,000 | 101.4 % |
| delay-a | 6,050,000 | 5,980,000 | 101.2 % |
| delay-c | 6,200,000 | 6,075,000 | 102.1 % |
| delay-d | 6,061,500 | 6,017,500 | 100.7 % |
| 5xx-a | 6,002,500 | 5,992,500 | 100.2 % |
| down-a | 5,977,500 | 5,957,500 | 100.3 % |
| down-c | 9,246,500 | 6,052,500 | 152.8 % |
| down-d | 14,006,000 | 10,258,000 | 136.5 % |
| timeout-a | 6,092,000 | 5,985,000 | 101.8 % |
| timeout-c | 7,829,500 | 5,877,500 | 133.2 % |
| timeout-d | 13,173,000 | 10,224,000 | 128.8 % |

In seven scenarios `instant` paid 0.2 % to 2.1 % over the cheapest kept route: the distribution's moves and failovers, at the same 2,500 IDR BIFAST fee on A, C and D. The four over 128 % (`down-c`, `down-d`, `timeout-c`, `timeout-d`) are not routing getting worse. A's BIFAST route has a daily quota of 50 bn IDR (`routing.yaml`, T§10.3's example), and the whole pass ran on one WIB business date on one stack: its use passed 49.998 bn IDR at 14:29 WIB, two minutes into `down-c`, after which only a few small transfers still fitted (49,999,999,774 IDR by the end: the cap held to the rupiah) and `route_quota` skipped it. From then on, with C or D down or timing out, the only cheap BIFAST route left was the other bank's, and `max_share` sent the rest to A's RTOL at 6,500 IDR (796, 1,989, 478 and 1,772 attempts in those four), against a cheapest kept route of 2,500. That is the configured trade: a second route kept in use is worth its fee. A run that wants SLI-5 alone should start each scenario on a fresh business date, or raise the quota.

## 8. Other findings

- **Judging a slow route costs a few dozen transfers.** In `delay-c`, the 43 `instant` transfers that missed 60 s (1.5 %) are exactly the 43 whose first attempt went to C (`db-queries/late4-delay-c.txt`): 31 in the scenario's first 70 s, before C's numbers marked it degraded, and 12 five to six minutes later, when the recovery ramp (#186) sent C a few transfers again after a quiet `health.window`. Each of those waits out C's slow answer and its inquiries (final p99 127.6 s). That is the expected price of measuring, inside the 5 % budget.
- **Bank A starved after a short fault.** Before pass 1, a one-minute dry run of `down-a` left A with under 1 % of traffic for a whole scenario afterwards: A's `declared_sla` p95 (10 s) is slower than C's and D's measured times, so once A's measurements aged out the speed scorer ranked it last, and the recovery ramp gives it only 5 %, then 25 %, then 50 %. A fresh stack per pass avoided it. The declared numbers are assumptions (A) in `routing.yaml`; they should be replaced by measured ones before production.
- **A breaker after its cooldown looks healthy.** `GET /routes/health` shows a route `healthy` (`breaker_closed`) when its breaker moves from OPEN to HALF_OPEN after the cooldown, before the probe succeeds; known since O1.
- **That view flips under timeouts.** In `timeout-d` bank D's breaker opened on 4 consecutive failures, then cycled OPEN, HALF_OPEN (30 s cooldown), probe failed, OPEN for the rest of the scenario, as it should. `transfer.route_health` meanwhile logged D's BIFAST `down` (`breaker_open`) and `healthy` (`breaker_closed`) in turn every 30 to 60 s, because the health view reads HALF_OPEN as closed. Routing wasn't misled (the breaker still gates each call), but the route-health panel and a person reading `GET /routes/health` would be. Worth a small fix: show HALF_OPEN as `down` until the probe succeeds.
- **`standard` had no traffic.** The load mix sends 50 to 250 M IDR, which `instant` matches (`max` 250 M), so `standard` was never exercised and has no rows in §9.

## 9. The final pass in full

The tables of the final pass's `report.md` (run `money-out-cloud-o6-pass4-20261213-0616`), unchanged.

### SLIs per scenario and class (`GET /sla`)

| Scenario | Class | Transfers | Terminal | Decision p50 / p99 | Final p50 / p95 / p99 | SLI-2 met | SLI-3 success | SLI-4 ambiguity | SLI-5 cost efficiency | Avg cost | Single bank |
| :--- | :--- | ---: | ---: | :--- | :--- | ---: | ---: | ---: | ---: | ---: | :--- |
| healthy | high_value | 141 | 141 | – / – | 107 ms / 194 ms / 199 ms | 100.0 % (141/141) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| healthy | instant | 2860 | 2860 | 212 ms / 384 ms | 251 ms / 5.3 s / 5.4 s | 100.0 % (2860/2860) | 100.0 % | 0.0 % (0) | 101.4 % (2860) | 2,126 IDR | – |
| delay-a | high_value | 129 | 129 | – / – | 102 ms / 195 ms / 204 ms | 100.0 % (129/129) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-a | instant | 2872 | 2872 | 215 ms / 964 ms | 662 ms / 5.3 s / 17.7 s | 100.0 % (2872/2872) | 100.0 % | 0.0 % (0) | 101.2 % (2872) | 2,107 IDR | – |
| delay-c | high_value | 131 | 131 | – / – | 90 ms / 198 ms / 205 ms | 100.0 % (131/131) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-c | instant | 2870 | 2870 | 222 ms / 1.0 s | 5.2 s / 5.6 s / 127.6 s | 98.5 % (2827/2870) | 100.0 % | 0.0 % (0) | 102.1 % (2870) | 2,160 IDR | – |
| 5xx-a | high_value | 165 | 165 | – / – | 106 ms / 193 ms / 205 ms | 100.0 % (165/165) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| 5xx-a | instant | 2836 | 2836 | 212 ms / 391 ms | 5.1 s / 5.3 s / 5.4 s | 100.0 % (2836/2836) | 100.0 % | 0.0 % (0) | 100.2 % (2836) | 2,117 IDR | – |
| delay-d | high_value | 143 | 143 | – / – | 103 ms / 196 ms / 202 ms | 100.0 % (143/143) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-d | instant | 2857 | 2857 | 221 ms / 1.1 s | 594 ms / 832 ms / 20.3 s | 100.0 % (2857/2857) | 100.0 % | 0.0 % (0) | 100.7 % (2857) | 2,122 IDR | – |
| down-a | high_value | 171 | 171 | – / – | 113 ms / 200 ms / 205 ms | 100.0 % (171/171) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| down-a | instant | 2830 | 2830 | 216 ms / 395 ms | 647 ms / 5.3 s / 5.4 s | 100.0 % (2830/2830) | 100.0 % | 0.0 % (0) | 100.3 % (2830) | 2,112 IDR | – |
| down-c | high_value | 139 | 139 | – / – | 104 ms / 196 ms / 204 ms | 100.0 % (139/139) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| down-c | instant | 2862 | 2862 | 218 ms / 391 ms | 5.1 s / 5.4 s / 5.4 s | 100.0 % (2862/2862) | 100.0 % | 0.0 % (0) | 152.8 % (2862) | 3,231 IDR | – |
| down-d | high_value | 129 | 129 | – / – | 112 ms / 195 ms / 204 ms | 100.0 % (129/129) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| down-d | instant | 2872 | 2872 | 217 ms / 397 ms | 245 ms / 696 ms / 808 ms | 100.0 % (2872/2872) | 100.0 % | 0.0 % (0) | 136.5 % (2872) | 4,877 IDR | – |
| timeout-a | high_value | 154 | 154 | – / – | 118 ms / 197 ms / 206 ms | 100.0 % (154/154) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| timeout-a | instant | 2847 | 2847 | 219 ms / 711 ms | 660 ms / 5.3 s / 5.4 s | 100.0 % (2847/2847) | 100.0 % | 0.0 % (0) | 101.8 % (2847) | 2,140 IDR | – |
| timeout-c | high_value | 140 | 140 | – / – | 100 ms / 192 ms / 205 ms | 100.0 % (140/140) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| timeout-c | instant | 2860 | 2860 | 217 ms / 697 ms | 5.2 s / 5.4 s / 5.7 s | 99.5 % (2846/2860) | 100.0 % | 0.0 % (0) | 133.2 % (2860) | 2,738 IDR | – |
| timeout-d | high_value | 137 | 137 | – / – | 97 ms / 187 ms / 197 ms | 100.0 % (137/137) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| timeout-d | instant | 2864 | 2864 | 220 ms / 805 ms | 262 ms / 740 ms / 1.4 s | 100.0 % (2864/2864) | 100.0 % | 0.0 % (0) | 128.8 % (2864) | 4,600 IDR | – |

### Routes used per scenario and class

| Scenario | Class | Route | Attempts | Succeeded | Share of the class's attempts |
| :--- | :--- | :--- | ---: | ---: | ---: |
| healthy | instant | bank-middleware-a BIFAST | 1727 | 1727 | 60.4 % |
| healthy | instant | bank-middleware-a RTOL | 15 | 15 | 0.5 % |
| healthy | instant | bank-middleware-b INTRABANK | 452 | 452 | 15.8 % |
| healthy | instant | bank-middleware-c BIFAST | 13 | 13 | 0.5 % |
| healthy | instant | bank-middleware-d BIFAST | 653 | 653 | 22.8 % |
| delay-a | instant | bank-middleware-a BIFAST | 24 | 24 | 0.8 % |
| delay-a | instant | bank-middleware-a RTOL | 10 | 10 | 0.3 % |
| delay-a | instant | bank-middleware-b INTRABANK | 468 | 468 | 16.3 % |
| delay-a | instant | bank-middleware-c BIFAST | 1666 | 1666 | 58.0 % |
| delay-a | instant | bank-middleware-d BIFAST | 704 | 704 | 24.5 % |
| delay-c | instant | bank-middleware-a BIFAST | 173 | 173 | 5.9 % |
| delay-c | instant | bank-middleware-a RTOL | 25 | 25 | 0.9 % |
| delay-c | instant | bank-middleware-b INTRABANK | 430 | 430 | 14.8 % |
| delay-c | instant | bank-middleware-c BIFAST | 43 | 0 | 1.5 % |
| delay-c | instant | bank-middleware-d BIFAST | 2242 | 2242 | 77.0 % |
| 5xx-a | instant | bank-middleware-a BIFAST | 8 | 0 | 0.3 % |
| 5xx-a | instant | bank-middleware-a RTOL | 9 | 0 | 0.3 % |
| 5xx-a | instant | bank-middleware-b INTRABANK | 435 | 435 | 15.2 % |
| 5xx-a | instant | bank-middleware-c BIFAST | 956 | 956 | 33.5 % |
| 5xx-a | instant | bank-middleware-d BIFAST | 1445 | 1445 | 50.6 % |
| delay-d | instant | bank-middleware-a BIFAST | 501 | 501 | 17.5 % |
| delay-d | instant | bank-middleware-a RTOL | 6 | 6 | 0.2 % |
| delay-d | instant | bank-middleware-b INTRABANK | 442 | 442 | 15.5 % |
| delay-d | instant | bank-middleware-c BIFAST | 1870 | 1870 | 65.5 % |
| delay-d | instant | bank-middleware-d BIFAST | 38 | 38 | 1.3 % |
| down-a | instant | bank-middleware-a BIFAST | 9 | 0 | 0.3 % |
| down-a | instant | bank-middleware-a RTOL | 7 | 0 | 0.2 % |
| down-a | instant | bank-middleware-b INTRABANK | 439 | 439 | 15.4 % |
| down-a | instant | bank-middleware-c BIFAST | 2001 | 2001 | 70.3 % |
| down-a | instant | bank-middleware-d BIFAST | 390 | 390 | 13.7 % |
| down-c | instant | bank-middleware-a BIFAST | 113 | 113 | 3.9 % |
| down-c | instant | bank-middleware-a RTOL | 796 | 796 | 27.7 % |
| down-c | instant | bank-middleware-b INTRABANK | 437 | 437 | 15.2 % |
| down-c | instant | bank-middleware-c BIFAST | 10 | 0 | 0.3 % |
| down-c | instant | bank-middleware-d BIFAST | 1516 | 1516 | 52.8 % |
| down-d | instant | bank-middleware-a BIFAST | 1 | 1 | 0.0 % |
| down-d | instant | bank-middleware-a RTOL | 1989 | 1989 | 69.0 % |
| down-d | instant | bank-middleware-b INTRABANK | 452 | 452 | 15.7 % |
| down-d | instant | bank-middleware-c BIFAST | 430 | 430 | 14.9 % |
| down-d | instant | bank-middleware-d BIFAST | 10 | 0 | 0.3 % |
| timeout-a | instant | bank-middleware-a RTOL | 23 | 23 | 0.8 % |
| timeout-a | instant | bank-middleware-b INTRABANK | 447 | 447 | 15.7 % |
| timeout-a | instant | bank-middleware-c BIFAST | 1827 | 1827 | 64.2 % |
| timeout-a | instant | bank-middleware-d BIFAST | 550 | 550 | 19.3 % |
| timeout-c | instant | bank-middleware-a RTOL | 478 | 478 | 16.6 % |
| timeout-c | instant | bank-middleware-b INTRABANK | 493 | 493 | 17.2 % |
| timeout-c | instant | bank-middleware-c BIFAST | 14 | 0 | 0.5 % |
| timeout-c | instant | bank-middleware-d BIFAST | 1889 | 1889 | 65.7 % |
| timeout-d | instant | bank-middleware-a RTOL | 1772 | 1772 | 61.9 % |
| timeout-d | instant | bank-middleware-b INTRABANK | 430 | 430 | 15.0 % |
| timeout-d | instant | bank-middleware-c BIFAST | 639 | 639 | 22.3 % |
| timeout-d | instant | bank-middleware-d BIFAST | 23 | 23 | 0.8 % |

### Route health at the end of each scenario (`GET /routes/health`, last 5 min)

| Scenario | Route | State | Reason | Breaker | Calls | Success | Unknown | First answer p95 |
| :--- | :--- | :--- | :--- | :--- | ---: | ---: | ---: | :--- |
| healthy | bank-middleware-a BIFAST | healthy | – | CLOSED | 468 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-a RTOL | healthy | – | CLOSED | 5 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-b INTRABANK | healthy | – | CLOSED | 132 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-c BIFAST | healthy | – | CLOSED | 3 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-d BIFAST | healthy | – | CLOSED | 171 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-a BIFAST | healthy | bank_recovered | OPEN | 2 | 100.0 % | 150.0 % | 19.5 s |
| delay-a | bank-middleware-a RTOL | healthy | breaker_closed | OPEN | 2 | 100.0 % | 100.0 % | 19.5 s |
| delay-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 161 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-c BIFAST | healthy | – | CLOSED | 530 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-d BIFAST | healthy | – | CLOSED | 262 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-a BIFAST | healthy | no_recent_calls | CLOSED | 54 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 123 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-d BIFAST | healthy | – | CLOSED | 674 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-a BIFAST | healthy | bank_recovered | OPEN | 1 | – | 100.0 % | 95 ms |
| 5xx-a | bank-middleware-a RTOL | healthy | breaker_closed | OPEN | 1 | – | 100.0 % | 95 ms |
| 5xx-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 90 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-c BIFAST | healthy | no_recent_calls | CLOSED | 383 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-d BIFAST | healthy | – | CLOSED | 240 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-a BIFAST | healthy | bank_recovered | CLOSED | 252 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-a RTOL | healthy | breaker_closed | CLOSED | 2 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-b INTRABANK | healthy | – | CLOSED | 128 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-c BIFAST | healthy | no_recent_calls | CLOSED | 507 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-d BIFAST | healthy | no_recent_calls | CLOSED | 4 | 100.0 % | 0.0 % | 19.5 s |
| down-a | bank-middleware-a RTOL | healthy | breaker_closed | OPEN | 1 | 0.0 % | 0.0 % | 95 ms |
| down-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 117 | 100.0 % | 0.0 % | 95 ms |
| down-a | bank-middleware-c BIFAST | healthy | no_recent_calls | CLOSED | 501 | 100.0 % | 0.0 % | 95 ms |
| down-a | bank-middleware-d BIFAST | healthy | no_recent_calls | CLOSED | 145 | 100.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-a RTOL | healthy | breaker_closed | CLOSED | 142 | 100.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 94 | 100.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-c BIFAST | healthy | breaker_closed | OPEN | 2 | 0.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-d BIFAST | healthy | no_recent_calls | CLOSED | 466 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-a RTOL | healthy | breaker_closed | CLOSED | 611 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-b INTRABANK | healthy | – | CLOSED | 143 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-c BIFAST | healthy | recovered | CLOSED | 154 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-d BIFAST | healthy | breaker_closed | OPEN | 3 | 0.0 % | 0.0 % | 95 ms |
| timeout-a | bank-middleware-a RTOL | healthy | breaker_closed | OPEN | 2 | 100.0 % | 100.0 % | 19.5 s |
| timeout-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 137 | 100.0 % | 0.0 % | 95 ms |
| timeout-a | bank-middleware-c BIFAST | healthy | recovered | CLOSED | 465 | 100.0 % | 0.0 % | 95 ms |
| timeout-a | bank-middleware-d BIFAST | healthy | no_recent_calls | CLOSED | 204 | 100.0 % | 0.0 % | 95 ms |
| timeout-c | bank-middleware-a RTOL | healthy | no_recent_calls | CLOSED | 305 | 100.0 % | 0.0 % | 95 ms |
| timeout-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 179 | 100.0 % | 0.0 % | 95 ms |
| timeout-c | bank-middleware-c BIFAST | healthy | breaker_closed | OPEN | 2 | – | 100.0 % | 29.5 s |
| timeout-c | bank-middleware-d BIFAST | healthy | no_recent_calls | CLOSED | 504 | 100.0 % | 0.0 % | 95 ms |
| timeout-d | bank-middleware-a RTOL | healthy | no_recent_calls | CLOSED | 460 | 100.0 % | 0.0 % | 95 ms |
| timeout-d | bank-middleware-b INTRABANK | healthy | – | CLOSED | 136 | 100.0 % | 0.0 % | 95 ms |
| timeout-d | bank-middleware-c BIFAST | healthy | recovered | CLOSED | 281 | 100.0 % | 0.0 % | 95 ms |
| timeout-d | bank-middleware-d BIFAST | healthy | breaker_closed | OPEN | 2 | 100.0 % | 100.0 % | 29.5 s |

### Load (k6)

| Scenario | Window (UTC) | k6 exit | Payouts |
| :--- | :--- | ---: | :--- |
| healthy | 2026-12-13T06:17:37Z to 2026-12-13T06:29:13Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-a | 2026-12-13T06:29:13Z to 2026-12-13T06:40:49Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-c | 2026-12-13T06:40:49Z to 2026-12-13T06:52:25Z | 0 | 3001 payouts, 3001 accepted (201) |
| 5xx-a | 2026-12-13T06:52:25Z to 2026-12-13T07:04:01Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-d | 2026-12-13T07:04:01Z to 2026-12-13T07:15:37Z | 0 | 3000 payouts, 3000 accepted (201) |
| down-a | 2026-12-13T07:15:37Z to 2026-12-13T07:27:19Z | 0 | 3001 payouts, 3001 accepted (201) |
| down-c | 2026-12-13T07:27:20Z to 2026-12-13T07:39:02Z | 0 | 3001 payouts, 3001 accepted (201) |
| down-d | 2026-12-13T07:39:03Z to 2026-12-13T07:50:44Z | 0 | 3001 payouts, 3001 accepted (201) |
| timeout-a | 2026-12-13T07:50:44Z to 2026-12-13T08:02:21Z | 0 | 3001 payouts, 3001 accepted (201) |
| timeout-c | 2026-12-13T08:02:21Z to 2026-12-13T08:13:57Z | 0 | 3000 payouts, 3000 accepted (201) |
| timeout-d | 2026-12-13T08:13:57Z to 2026-12-13T08:25:33Z | 0 | 3001 payouts, 3001 accepted (201) |

## 10. Rerunning it

```bash
make up-money-out
SCENARIOS="healthy delay-a delay-c 5xx-a delay-d down-a down-c down-d timeout-a timeout-c timeout-d" make load-money-out
```

Results land in `load-results/money-out-<run>/` (git-ignored): `env.txt`, `progress.txt`, `report.md`, and per scenario `sla.json`, `routes-health.json`, `k6.txt`, `faults.txt`, `window.json`. Run it on a weekday between 08:00 and 15:00 WIB to measure `high_value` on SKNBI and RTGS, which this report couldn't.
