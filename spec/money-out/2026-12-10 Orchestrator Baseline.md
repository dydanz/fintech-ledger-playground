# Money-out orchestrator: O1 baseline

Orchestrator phase O1, task O1.5 (issue #151; plan: `2026-12-10 Development Plan - MOM Orchestrator.md`; TRD: `2026-12-10 TRD - MOM Orchestrator.md`, T§3.1, Q3).

O1 doesn't change routing. This document measures today's routing (v1: strict preference, rule chain, breakers) under load and three faults, so the SLA targets of T§3.1 can be fixed from numbers (Q3), and O2 and O5 start from what is measured.

Every number below comes from one run, `make load-money-out` (`scripts/load/money-out-baseline.sh`), copied from its `report.md`. Nothing was edited or estimated by hand.

## 1. How it was run

| | |
| :--- | :--- |
| Code | commit `69946e3` (O1.1 to O1.5 on top of `main` 4649439; routing v1 unchanged) |
| Where | the cloud development container, 4 CPUs, 16 GB, one `docker compose -p momo1 --profile money-out` stack (one money-out-middleware instance, the four bank middlewares and simulators, payout-adapter, ledger-api, ledger-worker, iam-api, Loki, Alloy, Grafana) |
| Load | `scripts/load/money-out.js`: 5 payouts/s through payout-adapter for 10 min per scenario, 3,001 per scenario, 12,004 in all; every one accepted (201) |
| Mix | 70 % 10 k–1 M IDR to another bank (BIFAST), 15 % to bank 014 (INTRABANK, bank B), 10 % 50–250 M (BIFAST), 5 % 300–900 M (`high_value`: SKNBI, bank D) |
| When | 2026-12-10 06:27–07:14 UTC, 13:27–14:14 WIB, a Thursday: inside the SKNBI window, so `high_value` went to SKNBI and never failed `CUTOFF` |
| Classes | `routing.yaml` as in O1.1: `instant` up to 250 M (target_p95 60 s), `high_value` above (target_p95 30 min); `standard` isn't configured |
| Readings | MOM's `GET /sla` for each scenario's window, `GET /routes/health` at its end; 90 s of drain after each run, with the faults cleared |

| Scenario | Fault (`scripts/load/money-out-faults.sh`), on every transfer call for the whole run |
| :--- | :--- |
| healthy | none |
| delay-a | bank A (first choice for BIFAST) answers after 15 s |
| delay-c | bank C (second choice for BIFAST) answers after 15 s |
| 5xx-a | bank A answers `503` without processing |

The bank simulators answer in a few milliseconds, so the healthy latencies are MOM's own overhead, not a bank's. That makes them a floor, not a forecast.

## 2. SLIs per scenario and class (`GET /sla`)

| Scenario | Class | Transfers | Terminal | Decision p50 / p99 | Final p50 / p95 / p99 | SLI-2 met | SLI-3 success | SLI-4 ambiguity | Single bank |
| :--- | :--- | ---: | ---: | :--- | :--- | ---: | ---: | ---: | :--- |
| healthy | high_value | 147 | 147 | 217 ms / 390 ms | 5.7 s / 6.2 s / 6.3 s | 100.0 % (147/147) | 100.0 % | 0.0 % (0) | bank-middleware-d |
| healthy | instant | 2854 | 2854 | 217 ms / 393 ms | 227 ms / 367 ms / 408 ms | 100.0 % (2854/2854) | 100.0 % | 0.0 % (0) | – |
| delay-a | high_value | 144 | 144 | 243.1 s / 451.2 s | 248.6 s / 435.0 s / 457.3 s | 100.0 % (144/144) | 100.0 % | 0.0 % (0) | bank-middleware-d |
| delay-a | instant | 2857 | 2857 | 235.6 s / 447.5 s | 238.8 s / 432.8 s / 450.7 s | 7.9 % (226/2857) | 100.0 % | 0.0 % (0) | – |
| delay-c | high_value | 146 | 146 | 223 ms / 402 ms | 5.7 s / 6.2 s / 6.3 s | 100.0 % (146/146) | 100.0 % | 0.0 % (0) | bank-middleware-d |
| delay-c | instant | 2855 | 2855 | 219 ms / 403 ms | 229 ms / 376 ms / 415 ms | 100.0 % (2855/2855) | 100.0 % | 0.0 % (0) | – |
| 5xx-a | high_value | 168 | 168 | 223 ms / 400 ms | 5.8 s / 6.2 s / 6.3 s | 100.0 % (168/168) | 100.0 % | 0.0 % (0) | bank-middleware-d |
| 5xx-a | instant | 2833 | 2833 | 221 ms / 400 ms | 634 ms / 806 ms / 879 ms | 100.0 % (2833/2833) | 100.0 % | 0.0 % (0) | – |

## 3. Routes used (attempts per route and class)

| Scenario | Class | Route | Attempts | Succeeded | Share of the class's attempts |
| :--- | :--- | :--- | ---: | ---: | ---: |
| healthy | high_value | bank-middleware-d SKNBI | 147 | 147 | 100.0 % |
| healthy | instant | bank-middleware-a BIFAST | 2420 | 2420 | 84.8 % |
| healthy | instant | bank-middleware-b INTRABANK | 434 | 434 | 15.2 % |
| delay-a | high_value | bank-middleware-d SKNBI | 144 | 144 | 100.0 % |
| delay-a | instant | bank-middleware-a BIFAST | 2410 | 2410 | 84.4 % |
| delay-a | instant | bank-middleware-b INTRABANK | 447 | 447 | 15.6 % |
| delay-c | high_value | bank-middleware-d SKNBI | 146 | 146 | 100.0 % |
| delay-c | instant | bank-middleware-a BIFAST | 2421 | 2421 | 84.8 % |
| delay-c | instant | bank-middleware-b INTRABANK | 434 | 434 | 15.2 % |
| 5xx-a | high_value | bank-middleware-d SKNBI | 168 | 168 | 100.0 % |
| 5xx-a | instant | bank-middleware-a BIFAST | 24 | 0 | 0.8 % |
| 5xx-a | instant | bank-middleware-b INTRABANK | 448 | 448 | 15.7 % |
| 5xx-a | instant | bank-middleware-c BIFAST | 2385 | 2385 | 83.5 % |

## 4. Route health at the end of each scenario (`GET /routes/health`, 5 min window)

| Scenario | Route | State | Reason | Breaker | Calls | Success | Unknown | First answer p95 |
| :--- | :--- | :--- | :--- | :--- | ---: | ---: | ---: | :--- |
| healthy | bank-middleware-a BIFAST | healthy | recovered | CLOSED | 753 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-b INTRABANK | healthy | – | CLOSED | 123 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-d SKNBI | healthy | – | CLOSED | 51 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-a BIFAST | degraded | high_latency | CLOSED | 1977 | 100.0 % | 0.0 % | 14.5 s |
| delay-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 366 | 100.0 % | 0.0 % | 99 ms |
| delay-a | bank-middleware-d SKNBI | healthy | – | CLOSED | 107 | 100.0 % | 0.0 % | 150 ms |
| delay-c | bank-middleware-a BIFAST | healthy | recovered | CLOSED | 847 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 125 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-d SKNBI | healthy | – | CLOSED | 41 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-a BIFAST | healthy | breaker_closed | OPEN | 6 | – | 100.0 % | 95 ms |
| 5xx-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 141 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-c BIFAST | healthy | – | CLOSED | 712 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-d SKNBI | healthy | – | CLOSED | 52 | 100.0 % | 0.0 % | 95 ms |

How to read it:
- "95 ms" is the interpolated p95 inside route_stats' first histogram bucket (0–100 ms): the simulators answer faster than the buckets can tell apart. Real banks answer in hundreds of milliseconds or more, where the buckets are finer.
- The window is the last 5 min, so a scenario's first minutes still count the one before it ("recovered" after delay-a).
- In 5xx-a the stored breaker is still `OPEN` (no traffic reached bank A after the run to probe it), but its 30 s cooldown had passed, so the routing view (and the health state, which reads the same view) lets the next call through as a probe: `breaker_closed`. Both are right; the two columns answer different questions. O5.1's health gate should show the cooldown, so an operator doesn't read them as a contradiction.

## 5. What the numbers say

1. **Healthy, MOM adds about 0.2 s.** Decision p99 is 0.39 s (target 2 s), and `instant` is final in 0.41 s at p99. Most of it is the two 200 ms job intervals (router, then dispatcher). `high_value` takes 6 s because bank D's SKNBI only settles after its status polls.
2. **One slow bank delays every bank's transfers.** With bank A answering in 15 s, `instant` met its 60 s target for 7.9 % of transfers, and the decision itself took 236 s at p50. Transfers to bank B (INTRABANK) and bank D (SKNBI), whose banks were healthy, waited just as long: `high_value` went from 6 s to 249 s at p50 with bank D answering in 150 ms. The dispatcher runs one batch at a time (`RunDispatch`: up to 100 transfers, 16 calls in flight) and waits for the whole batch, so one slow call holds every other bank's next transfer. This is a v1 property, not a fault of the simulators, and it is the biggest risk to any SLA: **no SLI-2 target holds today while one bank is slow, whatever the number.** O5.3 (bulkheads: a pool per bank middleware) fixes the cause; O2's health-aware scoring (bank A was `degraded`, `high_latency`) would move BIFAST traffic away from it.
3. **The second BIFAST route gets no traffic.** With bank C 15 s slow, nothing changed: in v1, C only sees a transfer after A fails it. Three BIFAST routes exist, but 84.8 % of `instant` attempts go to bank A and the rest to bank B's INTRABANK. So in practice `instant` depends on one bank for BIFAST, and C's and D's BIFAST routes are never measured. O5.6's `max_share` (default 70 %) and exploration are what keep a second route warm and known.
4. **Definite failures are covered.** With bank A answering `503`, its breaker opened 10 s into the run after 4 consecutive failures, then let one probe through every 30 s cooldown (each failed): 24 attempts reached bank A in all. BIFAST moved to bank C, and every transfer still succeeded: `instant` p95 went from 0.37 s to 0.81 s. No transfer became ambiguous (`503` is answered without processing).
5. **`high_value` is one bank's** (`single_bank_middleware: bank-middleware-d`), as T§3.3 says. Its SLA is bank D's until a second SKNBI/RTGS bank middleware exists.
6. **Not measured here:** ambiguous outcomes (no scenario produced `UNKNOWN` that lasted; `timeout` is in the faults script for O6.2), the RTGS route and RTOL (the mix never chose them), `CUTOFF` (the run was inside the windows), and real bank latency.

## 6. Proposed SLA targets (Q3)

The measured floor is far under the TRD's starting numbers, but it is a floor with simulated banks. The starting numbers stay; what O1 adds is when they can be promised.

| SLI | TRD starting point | Measured (healthy / worst fault) | Proposal |
| :--- | :--- | :--- | :--- |
| SLI-1 decision latency | p99 < 2 s | 0.39 s / 451 s (delay-a) | **Keep p99 < 2 s.** Commit it after O5.3; today one slow bank breaks it. |
| SLI-2 `instant` | 95 % within 60 s, 99 % within 5 min | p95 0.37 s / 433 s (delay-a); 7.9 % met | **Keep 95 % / 60 s and 99 % / 5 min**, measured over 28 days, committed after O5.3 and O2 are live. Set `target_p95: 60s` as it is. |
| SLI-2 `high_value` | 95 % within 30 min inside the RTGS window | p95 6.2 s / 435 s (delay-a) | **Keep 95 % / 30 min**, stated as bank D's SLA (single bank) until a second bank middleware exists. |
| SLI-2 `standard` | 99 % same business day | not configured, not measured | **Leave unconfigured until O2.2** adds deferral to windows; no target before then. |
| SLI-3 success | ≥ 99.5 % | 100 % in every scenario | **Keep ≥ 99.5 %.** |
| SLI-4 ambiguity | < 0.1 % | 0 % (no ambiguous scenario) | **Keep < 0.1 %**, and measure it with the `timeout` fault in O6.2 before committing. |

**Decided (2026-12-10):** the targets above are accepted as proposed, and the plan keeps its order: O5.3 (bulkheads) stays third in O5, after the health gate and the time budget. Until O5.3 is live, a slow bank still delays every class (§5 point 2), so SLI-2 isn't committed before then.

**Rerun this baseline after O2 and after O5.3**, with the same command, so each phase shows its effect on these tables.

## 7. Rerunning it

```bash
make up-money-out                    # the stack, with money-out (profile money-out)
make load-money-out                  # 4 scenarios × 10 min at 5/s; caffeinate on macOS
# RATE, DURATION, SCENARIOS="healthy 5xx-a", DRAIN, MOM_URL, OPS_TOKEN override the defaults
```

Results land in `load-results/money-out-<run>/` (git-ignored): `env.txt`, `progress.txt`, `report.md`, and per scenario `sla.json`, `routes-health.json`, `k6.txt`, `faults.txt`, `window.json`. The dashboard row "Orchestrator" in `money-out overview` shows the same SLIs from logs while a run is going.
