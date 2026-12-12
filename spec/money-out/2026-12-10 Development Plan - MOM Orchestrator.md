# MOM Orchestrator Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

| | |
| :--- | :--- |
| **Status** | **Draft for review.** The TRD was merged 2026-12-10 (#149, "LGTM"); this plan takes its §13 recommendations Q1–Q11 as accepted. Say so in the review if any should differ. Execution: **native**, with a manual gate (full regression on `main`, a summary, your go-ahead) after every phase. |
| **Date** | 2026-12-10 |
| **Spec** | [TRD: MOM Orchestrator](<2026-12-10 TRD - MOM Orchestrator.md>), cited `T§n`; [TRD: Money-Out](<2026-11-25 TRD - Money-Out Bank Transfer.md>), cited `MO§n`; [ARCHITECTURE.md](ARCHITECTURE.md), cited `A§n` |
| **Repo** | `github.com/dydanz/fintech-ledger-playground`, from `main` at `66d1ce9` |

**Goal:** MOM chooses each transfer's route from measured route health, declared bank SLAs, cost and client policy, and holds an end-to-end SLA per service class when any one bank middleware is slow or down (T§3).

**Architecture:**
- Everything lives inside money-out-middleware (T§4). New packages `internal/moneyout/health`, `pricing` and `policy`; `routing` gains scorers beside its filters; the router and the dispatcher use them.
- The router and the dispatcher are already `worker.Runner` jobs, each with one leader across instances (`cmd/money-out-middleware/main.go`). So per-bank bulkheads are in-process limits on the dispatcher's leader, not a shared counter.
- Health is read like the breakers are today: every instance refreshes an in-memory snapshot (`breakers.RunRefresh` is the pattern), and routing never queries for it.
- Routing v1 keeps deciding until O2 has run in shadow and you switch it to active.

**Tech Stack:** Go (module `go 1.26.0`), Gin via `api.NewBaseEngine`, pgx v5, golang-migrate (`migrations/money_out/`, `migrations/payout/`), franz-go, `go.yaml.in/yaml/v3`, k6 for load. The repo's `internal/worker`, `internal/outbox`, `internal/logger`, `internal/testutil/pgtest`, the bank simulators' fault API (`/_sim/faults`) and the money-out e2e harness (`e2e/moneyout`) are reused. No new dependency.

Phases O1–O6 follow T§12.
- **One phase = one GitHub issue.**
- **One issue = one or more PRs**, each leaving `main` green.
- **After each phase:** the full regression on `main` (as after every IAM phase), a summary on the issue, and a stop for your go-ahead.

### Changes to the TRD made while planning

These are applied to the TRD in the same docs PR as this plan.

1. **MOM derives the service class, not payout-adapter** (T§7.4, Q4). The amount bands belong with the rails in `routing.yaml`, which only MOM reads (no rail or bank knowledge leaves MOM, MO§4). payout-adapter only forwards a class the caller asked for. O1 adds an optional `service_classes` section to `routing.yaml` version 1 for this; version 2 extends it.
2. **Deferral reuses `transfers.next_dispatch_at`** (T§9.4, T§10.1). The column already exists for same-node backoff (`migrations/money_out/002`), and the dispatcher's queue (`ListDispatchable`) already honours it. No `dispatch_after` column.
3. **Deferral is built in O4, not O5.** A hard pin with `on_unavailable: defer` (O4) needs it. O5 then uses it for cut-offs (Q7).
4. **Shadow decisions get their own column**, `transfers.routing_shadow`, so `transfers.routing` stays the decision that acted (T§8.5, T§10.1).
5. **The roll-up job is called `route_stats`**, after its table. `route_health` is the table of route states and drains (T§5.1).
6. **A route quota counts an attempt in the transaction that claims it, and gives it back when the attempt fails without reaching the bank** (T§9.7), so liquidity isn't used up by transfers that provably never left.
7. **New e2e scenarios are named `TestOrch_NN_*`** in `e2e/moneyout/orchestrator_test.go`, beside the existing `TestP5_NN_*`. T§14's numbers 17–24 become `TestOrch_01`–`08`; later phases add more.

---

## Global Constraints

- **The invariants of T§2 hold in every PR:** one open attempt per transfer; the bank is called only after the `DISPATCHING` transaction commits; `UNKNOWN` never fails over; one result per transfer; no bank-specific code in MOM; every decision stored and journaled. A PR that needs to bend one stops and asks.
- **No hedged requests.** No code path creates an attempt while another attempt of the same transfer is open. The partial unique index on `attempts` stays as the backstop.
- **Money is `int64` minor units.** Percent fees are basis points (`percent_bp`). `float64` is allowed only for scores and rates, never for an amount or a fee.
- **Routing v1 doesn't change** until O2.3's switch: with `MOM_ROUTING_MODE=v1` (the default until O2 ends) every existing test and e2e scenario passes unchanged. A version 1 `routing.yaml` gives the same order under v2 (Review Focus 5).
- **Consumer first for every additive field** (T§10.2): `contract.DecodePayload` refuses unknown fields. MOM accepts `origin` (commands) and `fee` (bank events) before anyone sends them; payout-adapter accepts new result fields before MOM sends them. Each producer change is its own PR, merged after the consumer's.
- **Every new event** is in the catalog in `.claude/rules/observability-logging.md` in the same PR, at the right level, with a panel in `deploy/grafana/dashboards/money-out.json` for error-level ones and a test asserting `event`, `outcome` and `reason` for each failure, denied or partial path. Never logged: account numbers (last 4 only), policy reason text, tokens.
- **Every operator action records who and why:** `--by` and `--reason` (10–500 characters) on `route drain`, `policy add` and `policy retire`, as on `breaker` and `resolve` today.
- **Workflow:**
  - a branch `<type>/<desc>` and a PR per task, e.g. `feat/mom-o1-1-origin-intake`; never pushed to `main`, never merged by the agent;
  - every PR has `## Test evidence` with real output, the commit SHA and the environment (`.claude/rules/pr-test-evidence.md`);
  - integration and e2e tests run in isolated compose projects only;
  - scripts live under `.local/`, never in temp dirs.

## Review Focus

1. **A failover that would open a second attempt.** The re-scored route is picked while the first attempt is still `UNKNOWN` (a bank event and the dispatcher race). Expected: no second attempt; the transfer waits for the inquiry. Test in **O2.4**: `TestRerouteNeverWhileAttemptOpen`, plus the index refusing a forced insert.
2. **The deadline passes with an attempt open.** Expected: the transfer is **not** failed and nothing is voided; it stays on inquiry and logs `transfer.sla` `deadline_passed_open`. Test in **O5.2**: `TestDeadlineKeepsOpenAttempt`.
3. **A hard pin whose route is degraded, breaker open or drained.** Expected: never another route; deferred until the deadline, then `FAILED RAIL_UNAVAILABLE` and voided. Test in **O4.2**: `TestHardPinNeverViolated` (property test, 10,000 random transfers and route states).
4. **Herding.** All routes healthy, one clearly best. Expected: it gets at most `max_share` of a window's transfers; the others keep getting some. Test in **O5.6**: `TestMaxShareHolds` over a 1,000-transfer simulation.
5. **A version 1 config under the v2 engine.** Expected: the same candidates in the same order, and the same dropped candidates with the same reasons, as v1, for every combination in the golden matrix (amount bands × bank codes × WIB times × breaker states). Test in **O2.1**: `TestV1ConfigSameDecisions`.
6. **Quota under concurrency.** Two dispatches race for the last of a route's daily amount. Expected: one gets it, the other goes to the next route; the counter equals the sum of attempts that reached the bank. Test in **O3.1**: `TestQuotaCountsInClaimTx`.

---

## 1. Phase overview

| Phase | Issue scope | PRs |
| :--- | :--- | :--- |
| **O1** Measure | T§3, T§5.1, T§7.4, T§11 (reads), T§12 O1 | O1.1 MOM accepts `origin`; O1.2 payout-adapter sends it; O1.3 attempt timing and `route_stats`; O1.4 health and SLA reads; O1.5 dashboard row and baseline run |
| **O2** Engine v2 | T§5.2, T§8, T§10.3 | O2.1 filters and scorers; O2.2 `routing.yaml` v2, maintenance, drain, risk and speed; O2.3 shadow mode; O2.4 re-scoring at failover; O2.5 simulate and replay |
| **O3** Cost | T§6 | O3.1 pricing, usage, cost scorer; O3.2 MOM accepts `fee`; O3.3 bank C reports it |
| **O4** Client policies | T§7 | O4.1 policy store and CLI; O4.2 the policy filter and preference; O4.3 deferral; O4.4 one-off hints |
| **O5** Resiliency | T§9 | O5.1 health gate; O5.2 time budget; O5.3 bulkheads and per-route timeouts; O5.4 inquiry schedule; O5.5 deferral on cut-off; O5.6 share, exploration, ramp, quotas |
| **O6** SLA proof | T§11.3, T§12 O6 | O6.1 alerts; O6.2 chaos and load report; O6.3 docs |

## 2. Working conventions

- **Tests:**
  - unit: `make vet test` (`go vet ./...`, `go test -race -count=1 ./...`);
  - integration: `make test-integration` with `TEST_DATABASE_URL` / `TEST_KAFKA_BROKERS` pointing at an isolated compose project;
  - e2e: `make test-money-out-e2e` (its own compose project, torn down after);
  - `make check-alerts` on a fresh stack whenever a rule or dashboard changes; `make lint-openapi` whenever `spec/money-out/openapi/` changes.
- **New integration tests** carry `//go:build integration` and use `pgtest.New(t)`.
- **MOM migrations** continue at `007` in `migrations/money_out/`; payout-adapter's at `012` in `migrations/payout/`. Each has a down migration and a case in `migrations/money_out_schema_test.go` or `payout_schema_test.go`.
- **Mutation checks** listed in a task are run by hand before the PR, listed in the evidence with the failure each produced, then reverted.
- **Regression gate after each phase:** on the Mac, the full set from the IAM phases: `make vet test`, `make test-web`, `make test-integration`, the four smokes, `make check-alerts`, `make test-money-out-e2e`.

---

## 3. Phases

### O1: Measure

Nothing about routing changes in O1. It plumbs who and what class each transfer is, records how long every attempt takes, and shows per-route SLIs, so O2 starts from measured numbers and Q3's targets can be set from them.

#### Task O1.1: MOM accepts `origin` and records class and deadline

**Files:**
- Modify: `internal/moneyout/contract/events.go`: `TransferRequested.Origin *Origin` (`client_id`, `service_class`, `routing_hint`, all optional, `omitempty`); `Origin.Validate` (a known class name or empty; `client_id` ≤ 64 characters, `[a-z0-9_-]`).
- Modify: `internal/moneyout/service/intake.go`: store `client_id`, the class (asked, or derived from the amount by the config's `service_classes`), `sla_deadline`. The payload hash covers `origin` only when present, so a command from before O1 hashes as it did.
- Modify: `internal/moneyout/routing/config.go`: optional `service_classes` in version 1 (`match: {min, max}`, `deadline`, `target_p95`); default when absent: one class `instant` for every amount, deadline `MOM_INQUIRY_FOR`.
- Modify: `config/money-out/routing.yaml`, `deploy/e2e/money-out/routing.yaml`: `instant` up to 250,000,000, `high_value` above (T§3.1's starting numbers).
- Create: `migrations/money_out/007_transfer_origin.up.sql`, `.down.sql`: `transfers.client_id TEXT NOT NULL DEFAULT ''`, `service_class TEXT NOT NULL DEFAULT 'instant'`, `sla_deadline TIMESTAMPTZ`.
- Modify: `internal/moneyout/api/router.go` (`GET /transfers/{id}` shows them), `spec/money-out/openapi/money-out-middleware.yaml`, `spec/money-out/asyncapi.yaml`.

- [ ] **Step 1: Write the failing tests:** `TestIntakeAcceptsOrigin`, `TestIntakeWithoutOriginDerivesClass`, `TestOriginInPayloadHash` (same command with and without `origin` is a conflict; a pre-O1 command replayed is a duplicate, not a conflict), `TestOriginRejectsUnknownClass` (`transfer.receive` `invalid_input`), `TestServiceClassesConfig` (bands overlap or leave a gap: refused).
- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun; then `make test-integration` and `make test-money-out-e2e`. Expected: PASS, the 18 existing e2e tests unchanged.
- [ ] **Step 5:** Commit `feat(money-out): accept origin on do_transfer; record client, class and deadline`.

#### Task O1.2: payout-adapter sends `origin`

Merged only after O1.1.

**Files:**
- Modify: `internal/payout/api.go`, `payout.go`: optional `service_class` on `POST /internal/v1/payouts` (`instant` / `standard` / `high_value`, else `400 invalid_input`); the request hash covers it only when present.
- Create: `migrations/payout/012_payout_origin.up.sql`, `.down.sql`: `payout.payouts.service_class TEXT` (NULL when not asked), so `payout_debit_resume` rebuilds the same command.
- Modify: `internal/payout/payout.go` (the command builder): `origin {client_id, service_class}`.
- Modify: `spec/money-out/openapi/payout-adapter.yaml`, `CONFIGURATION.md`.

- [ ] **Step 1: Write the failing tests:** `TestPayoutCommandCarriesOrigin`, `TestPayoutServiceClassValidated`, `TestPayoutHashUnchangedWithoutClass` (a retry of a pre-O1.2 payout still replays), `TestResumedDebitKeepsClass` (integration).
- [ ] **Step 2–4:** FAIL, implement, PASS; `make test-money-out-e2e` green.
- [ ] **Step 5:** Commit `feat(payout): send origin (client, asked class) with do_transfer`.

#### Task O1.3: Attempt timing and `route_stats`

**Files:**
- Create: `migrations/money_out/008_route_stats.up.sql`, `.down.sql`: `attempts.first_answer_at`, `attempts.final_at`; table `route_stats` (T§10.1) with `first_answer_hist` and `final_hist` as `INT[]` over fixed bucket bounds (100 ms, 250 ms, 500 ms, 1 s, 2 s, 5 s, 10 s, 20 s, 30 s, 60 s, 5 min, +inf); index on `minute`.
- Modify: `internal/moneyout/service/dispatch.go`: set `first_answer_at` on the first answer of any kind (sync response, bank event, inquiry), `final_at` on `SUCCEEDED` / `FAILED`.
- Create: `internal/moneyout/health/stats.go` (bucket maths, the fold of attempts into a minute row, percentiles from histograms), `job.go` (leader job `route_stats`, every `MOM_HEALTH_INTERVAL` = 10 s: folds attempts that became final or got their first answer since its watermark; purges rows older than 30 days), `snapshot.go` (`Snapshot.Route(bmw, rail) RouteHealth` with rates and p50/p95 over `MOM_HEALTH_WINDOW` and 24 h; refreshed on every instance like `breakers.RunRefresh`), `state.go` (healthy / degraded / down per T§5.3, computed and shown, not yet acted on).
- Modify: `cmd/money-out-middleware/main.go` (the job, the refresh goroutine), `internal/config` (`MOM_HEALTH_INTERVAL`, `MOM_HEALTH_WINDOW`), `CONFIGURATION.md`.

- [ ] **Step 1: Write the failing tests:**
  - unit: `TestHistogramPercentiles`, `TestFoldCountsEachAttemptOnce` (an attempt counted when it first answers and again only for its final outcome), `TestBeneficiaryRefusalNotCounted` (`INVALID_ACCOUNT` isn't `failed_counted`), `TestStateHysteresis` (a route at 96.9 % / 97.1 % alternating doesn't flap with `recover_margin`).
  - integration: `TestRouteStatsJobWatermark` (two runs, no double count; restart from the watermark), `TestSnapshotRefreshOnEveryInstance`.
- [ ] **Step 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Mutation checks: count `UNKNOWN` as success (the fold test fails); drop the watermark (the double-count test fails).
- [ ] **Step 6:** Commit `feat(money-out): attempt timing and per-route stats`.

#### Task O1.4: Health and SLA reads, SLI fields on terminal events

**Files:**
- Modify: `internal/moneyout/api/router.go`: `GET /routes/health` (T§11.1, without cost and quota until O3), `GET /sla?class=&from=&to=` (SLI-1 to SLI-4 from `transfers` and `attempts`; per class the routes it used and whether any class depended on one bank, T§3.3).
- Modify: `internal/moneyout/service/terminal.go`: `transfer.state_change` for `SUCCEEDED` / `FAILED` adds `age_ms`, `service_class`, `sla_met`.
- Modify: `.claude/rules/observability-logging.md` (the fields), `spec/money-out/openapi/money-out-middleware.yaml`.

- [ ] **Step 1: Write the failing tests:** `TestRoutesHealthShowsEveryRoute` (configured routes with no traffic are listed with the prior), `TestSLAExcludesBeneficiaryRefusals` (SLI-3), `TestSLAFlagsSingleBankClass` (a class whose only routes are one bank's is flagged), `TestTerminalEventCarriesAge`.
- [ ] **Step 2–4:** FAIL, implement, PASS; `make lint-openapi` clean.
- [ ] **Step 5:** Commit `feat(money-out): route health and SLA reads; SLI fields on terminal events`.

#### Task O1.5: Orchestrator dashboard row and the baseline run

**Files:**
- Modify: `deploy/grafana/dashboards/money-out.json`: row "Orchestrator": time to final p50/p95/p99 per class (`transfer.state_change` `age_ms`), SLI-2 attainment against target, SLI-3, share of transfers per route (`transfer.dispatch`), first-answer p95 per route. `scripts/check-alerts.sh`: the new panels' queries in `DASHBOARDS`.
- Create: `scripts/load/money-out.js` (k6 through payout-adapter: a mix of amounts and bank codes; account top-ups first, like `ledger-credits.js`), `scripts/load/money-out-faults.sh` (applies and clears simulator faults on one bank during the run: `delay`, then `5xx`, then `timeout`).
- Create: `spec/money-out/2026-12-xx Orchestrator Baseline.md`: the runs, SLIs per class and per route, the single-bank classes, and **proposed SLA targets** for Q3.

- [ ] **Step 1:** `make check-alerts` on a fresh `-p momo1` stack: the new panels return data after a short load.
- [ ] **Step 2:** Run the load with all banks healthy, then with bank C delayed by 15 s, then with bank A answering `5xx`, each 10 min, on the Mac under `caffeinate -i`.
- [ ] **Step 3:** Write the baseline doc from the dashboard and `GET /sla` output (real numbers only).
- [ ] **Step 4:** Commit `test(money-out): orchestrator dashboard row and baseline SLIs`.

**End of O1:** regression gate, the baseline summary on the issue, your answer on the SLA targets, and a stop for your go-ahead.

### O2: Engine v2

#### Task O2.1: Filters and scorers

Pure refactor of `internal/moneyout/routing`; no behaviour change.

**Files:**
- Modify: `routing.go`: `Filter` (today's `Rule`, renamed with an alias kept for one release), `Scorer` (`Name()`, `Score(ctx, req, cand) (Component, string)` with `Component` in [0, 1]), `Chain.Route` runs filters, scorers, then orders by weighted sum, ties by `fnv64(transfer_id|bmw|rail)`. `Result` v2: `Version: 2`, per candidate `Score`, `Components`, `Weights`, `Health`, `Risk`, `ExpectedCost`, `Policies`, `SnapshotAt`. v1 results still decode.
- Modify: `rules.go`: `intrabank_preference` becomes the `home_bank` scorer; under a version 1 config the chain gives it weight 1 and every other weight 0, which reproduces v1's order.
- Create: `routing/golden_test.go` and `testdata/v1-matrix.json` (generated once from v1 on `main` and committed).

- [ ] **Step 1: Write the failing tests:** `TestV1ConfigSameDecisions` (Review Focus 5) against the golden file; `TestTieBreakStableAndSpread` (the same transfer always orders the same; 10,000 transfers spread within ±3 % across equal routes); `TestScorerOutOfRangeRefused`.
- [ ] **Step 2–4:** FAIL (the interfaces don't exist), implement, PASS; every existing routing and router test passes unchanged.
- [ ] **Step 5:** Mutation check: drop the tie-break (the stability test fails).
- [ ] **Step 6:** Commit `refactor(money-out): routing chain of filters and scorers (v1 order kept)`.

#### Task O2.2: `routing.yaml` version 2; maintenance, drain, risk and speed

**Files:**
- Modify: `routing/config.go`: version 2 (T§10.3): `service_classes` (rails, targets, deadline, `max_risk`, weights, `deferrable`, `inquiry`), per bank middleware `declared_sla` and `maintenance`, `health`, `filters`, `scorers`; validation (weights sum to 1 ± 0.001, known rails and classes, positive durations, maintenance windows parse). Version 1 still loads.
- Create: `routing/maintenance.go` (filter `maintenance_window`, WIB, overnight windows), `routing/drain.go` (filter `route_drained`, from the snapshot), `routing/scorers.go` (`risk`: T§5.4's Beta estimate with the prior from `declared_sla`; `speed`: p95 final against the class target).
- Create: `migrations/money_out/009_routing_v2.up.sql`, `.down.sql`: table `route_health` (T§10.1); `transfers.routing_shadow JSONB`, `transfers.routing_mode TEXT`.
- Modify: `internal/moneyout/health/state.go`: the state also reads `route_health` (drained) and maintenance; each change of state is written by compare-and-set and journaled as `RouteHealthChanged` (stream `route`). Event `transfer.route_health` (T§11.2), catalog entry.
- Modify: `cmd/money-out-middleware/main.go`: `money-out-middleware route drain|undrain <bmw>/<rail> --by --reason`.
- Modify: `config/money-out/routing.yaml` → version 2 with today's behaviour (weights that reproduce v1; `health_gate` not listed yet). `RUNBOOK.md`: draining a route.

- [ ] **Step 1: Write the failing tests:** `TestConfigV2Validation` (table of bad files), `TestConfigV1StillLoads`, `TestMaintenanceOvernightWindow`, `TestRiskPrior` (0, 5 and 500 calls), `TestDrainJournaledAndLogged` (integration: one `RouteHealthChanged`, one `transfer.route_health`, `--reason` required), `TestDrainSkipsRouteButNotInquiries` (e2e `TestOrch_01_DrainedRouteGetsNoNewTransfers`).
- [ ] **Step 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(money-out): routing.yaml v2, maintenance windows, route drain, risk and speed scorers`.

#### Task O2.3: Shadow mode

**Files:**
- Modify: `internal/moneyout/service/router.go`: `MOM_ROUTING_MODE` = `v1` (default) | `shadow` | `active`. In `shadow`, the v1 result acts and the v2 result is stored in `routing_shadow`; in `active`, v2 acts.
- Modify: `transfer.route`: adds `service_class`, `client_id`, `score`, `risk`, `shadow_diff` (T§11.2); catalog entry updated.
- Modify: `money-out.json`: a "shadow differences" panel (`transfer.route` `shadow_diff=true` by first candidate). `CONFIGURATION.md`.

- [ ] **Step 1: Write the failing tests:** `TestShadowStoresBothActsOnV1`, `TestActiveActsOnV2`, `TestShadowDiffLogged`.
- [ ] **Step 2–4:** FAIL, implement, PASS; e2e green in all three modes (`E2E_ROUTING_MODE`).
- [ ] **Step 5:** Commit `feat(money-out): routing v2 shadow mode`.

#### Task O2.4: Re-scoring at failover

**Files:**
- Modify: `internal/moneyout/service/dispatch.go`: in `active` mode, the next attempt after a definite failure (`retry_elsewhere`) runs the chain again over routes not yet tried, with the current snapshot; the result is appended to the transfer and journaled as `TransferRerouted`; event `transfer.reroute`. A same-node retry doesn't re-score. In `v1` and `shadow` mode, `candidate_index` behaves as today.
- Modify: `internal/moneyout/transfer`: no new state; `TransferRerouted` is a no-state-change journal event (it advances the version, like `BankStatusReceived`).

- [ ] **Step 1: Write the failing tests:** `TestFailoverPicksBestNow` (the stored second is degraded at failover time: the third is chosen), `TestRerouteNeverWhileAttemptOpen` (Review Focus 1), `TestRerouteEmptyFails` (nothing left: `FAILED` with the last reason, as today), e2e `TestOrch_02_FailoverGoesToBestRouteNow`.
- [ ] **Step 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Mutation check: use the stored list in `active` mode (the e2e scenario fails).
- [ ] **Step 6:** Commit `feat(money-out): re-score routes at failover`.

#### Task O2.5: Simulate and replay

**Files:**
- Modify: `internal/moneyout/api/router.go`: `POST /routing/simulate` (read-only, ops token): a transfer, optional `at`, optional candidate `routing.yaml` body; returns the decision v2.
- Modify: `cmd/money-out-middleware/main.go`: `routing simulate --file new.yaml --replay YYYY-MM-DD`: the day's transfers through the live and the candidate config with that day's stored snapshots; prints how many change first route, by route, and (from O3) the change in expected cost.
- Modify: `spec/money-out/openapi/money-out-middleware.yaml`, `RUNBOOK.md` (trying a config change before applying it).

- [ ] **Step 1: Write the failing tests:** `TestSimulateMatchesRouter` (simulate and the router agree for the same inputs), `TestSimulateRefusesInvalidConfig` (`400` with every problem), `TestReplayCountsChanges` (integration).
- [ ] **Step 2–4:** FAIL, implement, PASS; `make lint-openapi`.
- [ ] **Step 5:** Commit `feat(money-out): routing simulate and replay`.

**End of O2:** a shadow run (O1.5's load and fault runs with `MOM_ROUTING_MODE=shadow`), every first-route difference explained in the summary, the regression gate in `active` mode, and your go-ahead to make `active` the compose default (Q11).

*Done 2026-12-11 (summary on #157):* 12,003 transfers in shadow, no first-route difference while healthy, every difference under a fault traced; regression green in `active`. Decided 2026-12-12: `active` is the compose and e2e default (the binary's default stays `v1`; RUNBOOK §3c), and O5.1 gains the bank-level signal below, because the run showed that a fault of a whole bank is invisible on its rails without traffic.

### O3: Cost

#### Task O3.1: Pricing, usage and the cost scorer

**Files:**
- Create: `internal/moneyout/pricing/pricing.go`: schedules `flat`, `percent_bp` with `min`/`max`, `tiers` by `from_month_count`; `Expected(route, amount, monthCount) int64` with integer maths only.
- Modify: `routing/config.go` (`pricing`, validated: every priced route exists, tiers ascending), `routing/scorers.go` (`cost`: T§8.3's normalisation; 1 for all when costs are equal).
- Create: `migrations/money_out/010_cost.up.sql`, `.down.sql`: `attempts.expected_cost BIGINT`, `actual_fee BIGINT`, `fee_currency TEXT`; table `route_usage_daily` (T§10.1).
- Modify: `dispatch.go`: in the claim transaction, `expected_cost` on the attempt and `route_usage_daily` incremented (count, amount); decremented when the attempt fails with `reached_bank = false` (planning change 6). `GET /routes/health` and `GET /sla` gain cost and SLI-5.
- Modify: `config/money-out/routing.yaml`: illustrative prices, marked **(A)**; `money-out.json`: cost per transfer, SLI-5.

- [ ] **Step 1: Write the failing tests:** `TestFeeSchedules` (table, including rounding of `percent_bp` down to the minor unit and clamping), `TestTierUsesMonthCount`, `TestCheaperWinsWhenEquallyHealthy`, `TestCheapButRiskyLoses` (above `max_risk`, the cost doesn't matter), `TestQuotaCountsInClaimTx` (Review Focus 6, integration), e2e `TestOrch_03_CheaperHealthyRouteWins`.
- [ ] **Step 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Mutation check: score cost before the risk gate (the risky-loses test fails).
- [ ] **Step 6:** Commit `feat(money-out): route pricing, daily usage and the cost scorer`.

#### Task O3.2: MOM accepts `fee`

**Files:** `internal/moneyout/contract/status.go` (`BankResult.Fee *Amount`, validated as money in the transfer's currency), `dispatch.go` (stores `actual_fee` from any answer), `asyncapi.yaml`, `openapi/bank-middleware.yaml`.

- [ ] **Step 1–4:** `TestBankEventWithFeeAccepted`, `TestFeeInOtherCurrencyRefused` (logged, fee ignored, status still applied); FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(money-out): accept a reported bank fee`.

#### Task O3.3: Bank C reports its fee

Merged only after O3.2.

**Files:** `internal/bankmw/stubc` (`fee_amt` from initiate → `BankResult.Fee` on its final status), its README's mapping table.

- [ ] **Step 1–4:** `TestStubCReportsFee`; e2e `TestOrch_10_BankCFeeRecorded` (`actual_fee` set for bank C, empty for A, B, D); FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(bank-middleware-c): report the bank's fee`.

**End of O3:** regression gate, summary (expected vs actual fee on a load run), go-ahead.

### O4: Client policies

#### Task O4.1: Policy store and CLI

**Files:**
- Create: `migrations/money_out/011_client_policies.up.sql`, `.down.sql`: `client_policies` (T§10.1), CHECKs on `kind`, `mode`, `on_unavailable`, `valid_until > valid_from`, reason 10–500 characters; no `DELETE` (a trigger, like the journal tables).
- Create: `internal/moneyout/policy/policy.go` (types, `Validate`, `Match(req) []Policy` with T§7.1's precedence), `store.go` (add, retire, list; conflict check under a per-client advisory lock), `cache.go` (reload every `MOM_POLICY_RELOAD` and on `NOTIFY policy_changed`).
- Modify: `cmd/money-out-middleware/main.go`: `policy add|list|retire … --by --reason`; each change journaled as `PolicyChanged` (stream `policy`) and logged as `transfer.policy_change` (C1). Catalog entry; panel by outcome in `money-out.json`.
- Modify: `RUNBOOK.md` (adding an ad-hoc pin), `CONFIGURATION.md` (`MOM_POLICY_RELOAD`, `MOM_POLICY_MAX_DAYS`).

- [ ] **Step 1: Write the failing tests:** `TestPolicyValidation` (table: missing reason, expiry past or over 90 days, unknown route, conflicting pins), `TestPolicyPrecedence` (exclude > pin > prefer), `TestPolicyRetireNotDelete`, `TestPolicyCacheReloadsOnNotify` (integration, within 1 s), `TestPolicyChangeEvent` (denied and failure paths asserted on `event`, `outcome`, `reason`; the reason text never logged).
- [ ] **Step 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(money-out): client routing policies with CLI, audit and expiry`.

#### Task O4.2: The policy filter and preference

**Files:** `routing/policy.go` (filter `client_policy`: exclude, hard pin; scorer `preference`: prefer, soft pin, home bank), `routing/config.go` (`client_policy` in `filters`, `preference` replaces `home_bank` in `scorers`), decision v2 records the policy ids.

- [ ] **Step 1: Write the failing tests:** `TestHardPinNeverViolated` (Review Focus 3, property test), `TestSoftPinFallsBackOnlyWhenDown`, `TestPinNeverBeatsSafetyFilters` (a pin to a rail out of its window or a route with an open breaker isn't used), `TestExpiredPolicyIgnored`.
- [ ] **Step 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Mutation check: let a hard pin fall back (the property test fails).
- [ ] **Step 6:** Commit `feat(money-out): apply client policies in routing`.

#### Task O4.3: Deferral

**Files:**
- Modify: `internal/moneyout/service/router.go`, `dispatch.go`: when no candidate is left and the transfer may wait (a hard pin with `on_unavailable: defer` now; deferrable classes in O5.5), it stays `ROUTED` with `next_dispatch_at` = the earliest of: a window opening, the pinned route's breaker cooldown, `MOM_DEFER_RECHECK` (30 s); journaled `TransferDeferred`; event `transfer.defer`. At `sla_deadline` with no attempt ever opened: `FAILED RAIL_UNAVAILABLE` (`CUTOFF` if a window was the cause), one result, the core voids.
- `transfer.route` denied `policy_unsatisfiable` for `on_unavailable: fail`.

- [ ] **Step 1: Write the failing tests:** `TestDeferredUntilRouteReturns`, `TestDeferredFailsAtDeadline` (one `TransferFailed`, the adapter voids: integration), `TestPinFailFast`, e2e `TestOrch_04_HardPinBankDownDefersThenFails` and `TestOrch_05_SoftPinFallsBack`.
- [ ] **Step 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(money-out): defer a transfer until a route is available or its deadline`.

#### Task O4.4: One-off hints

**Files:** `internal/payout/api.go`, `payout.go` (optional `routing_hint {prefer_bank_middleware}`; `400 invalid_input` unless the client is in `PAYOUT_ROUTE_HINT_CLIENTS`; in the command's `origin`), `migrations/payout/013_payout_hint`, MOM's `preference` scorer reads it (soft only), `openapi/payout-adapter.yaml`, `CONFIGURATION.md`.

- [ ] **Step 1–4:** `TestHintRefusedWithoutGrant`, `TestHintIsSoft` (a hinted route that's down isn't used); FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(payout): soft routing hints for granted clients`.

**End of O4:** regression gate, summary, go-ahead.

### O5: Resiliency

#### Task O5.1: Health gate and late-event quarantine

**Files:** `routing/health.go` (filter `health_gate`: drops `degraded` routes and those over the class's `max_risk` only when another remains), `health/state.go` (a late event sets `degraded` for `late_event_quarantine`), `config/money-out/routing.yaml` (`health_gate` added to `filters`). `transfer.route_health` failure paths (`low_success`, `high_unknown`, `high_latency`, `late_event`) tested.

**Bank-level signal** (added at the end of O2): health is per route, so a rail with too few calls is scored on its prior even when the same bank middleware's other rails are `degraded` or `down`. In the end-of-O2 shadow run, bank A slowed down by 15 s and the engine v2 moved instant traffic from A/BIFAST to A/RTOL, the same bank with the same fault, until RTOL would have collected `min_calls`. `health/state.go`: a route below `min_calls` takes the worst state of its bank middleware's observed routes (`degraded` or `down`, reason `bank_degraded` / `bank_down` on `transfer.route_health`), and its risk prior moves the same way. Test `TestBankSignalReachesUnobservedRail`; e2e `TestOrch_06` also checks that the faulty bank's other rail gets no new transfers.

- [ ] **Step 1–4:** `TestGateKeepsLastRoute`, `TestLateEventQuarantines`, `TestBankSignalReachesUnobservedRail`, e2e `TestOrch_06_DegradedBankAvoidedBeforeBreaker` (simulator `delay` on bank C: new transfers go elsewhere before C's breaker opens); FAIL, implement, PASS.
- [ ] **Step 5:** Mutation check: remove `health_gate` from the chain (the e2e scenario fails).
- [ ] **Step 6:** Commit `feat(money-out): health gate and late-event quarantine`.

#### Task O5.2: Time budget

**Files:** `dispatch.go` (no same-node retry, failover or deferral that can't finish by `sla_deadline`, judged by the route's p95 final; at the deadline with no attempt open: fail as O4.3; with one open: keep inquiring and log `transfer.sla` `deadline_passed_open` once), `routing/sla.go` (filter `sla_feasible`), catalog `transfer.sla`.

- [ ] **Step 1–4:** `TestDeadlineKeepsOpenAttempt` (Review Focus 2), `TestNoRetryPastDeadline`, `TestSLAFeasibleKeepsLastRoute`; FAIL, implement, PASS.
- [ ] **Step 5:** Mutation check: let the deadline fail an open transfer (the invariant test fails).
- [ ] **Step 6:** Commit `feat(money-out): per-transfer time budget`.

#### Task O5.3: Bulkheads and per-route timeouts

**Files:** `dispatch.go` (one semaphore of `limits.concurrency` and one token bucket of `limits.rate_per_s` per bank middleware on the dispatcher's leader; a transfer whose route is full waits for the next run, or takes the next route if waiting would break `sla_feasible`), `bmwclient/client.go` (a per-call context timeout = the route's `limits.timeout`, at most `MOM_BMW_TIMEOUT`), `routing/config.go` (validated: `timeout` < `MOM_STALE_DISPATCH`).

- [ ] **Step 1–4:** `TestBulkheadIsolatesSlowBank` (bank C's calls hang: transfers to A finish at their normal latency), e2e `TestOrch_07_HungBankDoesNotDelayOthers`; `TestRouteTimeoutMeansUnknown` (never re-sent); FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(money-out): per-bank concurrency and rate limits, per-route timeouts`.

#### Task O5.4: Inquiry schedule

**Files:** `dispatch.go` (`next_inquiry_at` from the class's `inquiry` list, last step repeated; total still `MOM_INQUIRY_FOR`), `routing/config.go`.

- [ ] **Step 1–4:** `TestInquirySchedule`, `TestInquiryDefaultUnchanged` (no list: every `MOM_INQUIRY_INTERVAL`, as today); FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(money-out): inquiry schedule per service class`.

#### Task O5.5: Deferral on cut-off (Q7)

**Files:** `router.go` (a `deferrable` class with no candidate because of `rail_window` or `maintenance_window` defers through O4.3 instead of failing at once). `ARCHITECTURE.md` §2 notes the behaviour change; `instant` still fails fast, so `TestP5_11` is unchanged.

- [ ] **Step 1–4:** `TestStandardAfterCutoffWaits`, `TestInstantStillFailsFast`, e2e `TestOrch_08_StandardAfterCutoffWaitsForWindow` (the harness rewrites the mounted routing file with a window that opens a minute later and waits for `MOM_ROUTING_RELOAD`; if that proves flaky, the scenario becomes an integration test with a fixed clock, said in the PR); FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(money-out): deferrable classes wait for the next window`.

#### Task O5.6: Share, exploration, recovery ramp and quotas

**Files:** `routing/distribution.go` (after ordering: `max_share` from the snapshot's per-route share in the window; exploration with probability from `fnv64(transfer_id)`, so it's replayable; the ramp after `down`/`degraded`), `routing/quota.go` (filter `route_quota` from `route_usage_daily`), `money-out.json` (share per route against `max_share`).

- [ ] **Step 1–4:** `TestMaxShareHolds` (Review Focus 4), `TestExplorationNeverToDegradedOrAgainstPolicy`, `TestRecoveryRamp`, `TestQuotaExhaustedMovesTraffic`; e2e `TestOrch_09_QuotaExhaustedMovesTraffic`; FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(money-out): share limit, exploration, recovery ramp and route quotas`.

**End of O5:** regression gate, summary, go-ahead.

### O6: SLA proof

#### Task O6.1: Alerts

**Files:** `deploy/grafana/provisioning/alerting/ledger.yaml`: `money-out-sla-burn` (page; multi-window burn rate on SLI-2 per class), `money-out-route-degraded`, `money-out-single-route`, `money-out-pin-unavailable` (tickets) (T§11.3). `scripts/check-alerts.sh`: the rules and synthetic lines shaped like the real events.

- [ ] **Step 1:** `make check-alerts` on a fresh `-p momo6` stack. Expected: `all alert checks passed`, each new rule quiet at baseline and firing on its synthetic lines.
- [ ] **Step 2:** Commit `feat(money-out): SLA burn and route alerts`.

#### Task O6.2: Chaos and load report

**Files:** `spec/money-out/2026-12-xx Orchestrator SLA Report.md`, raw k6 summaries beside it.

- [ ] **Step 1:** O1.5's runs again, in `active` mode, plus each of A, C and D in turn down (stopped) and slow (`delay`), each 10 min.
- [ ] **Step 2:** Report SLI-1 to SLI-5 per class for every run, against O1's baseline and the targets you set; state the single-bank classes (T§3.3). Pass: SLI-2 for `instant` holds with any one of A, C, D down or slow. A miss becomes a new task, not a lower bar.
- [ ] **Step 3:** Commit `test(money-out): orchestrator SLA report`.

#### Task O6.3: Docs

**Files:** `ARCHITECTURE.md` (§4 routing rewritten for v2; a section on health, cost, policies and the SLA), `CONFIGURATION.md` (every new variable and `routing.yaml` v2), `RUNBOOK.md` (reading `/routes/health` and `/sla`, burn alert response, policies, drains), the TRD's status (built), `README.md`.

- [ ] **Step 1:** Every new variable, route, event and alert appears in the docs (a grep list in the PR evidence).
- [ ] **Step 2:** Commit `docs(money-out): orchestrator architecture, configuration and runbook`.

**End of O6:** regression gate, the program summary on the issues, and a stop.

---

## 4. Risks

| Risk | Mitigation |
| :--- | :--- |
| v2 changes routing in a way nobody noticed | v1 golden matrix (O2.1), shadow mode with every difference explained (O2.3), and `MOM_ROUTING_MODE=v1` as the way back |
| The health snapshot is wrong or stale and routing follows it | Breakers are still read from the database before each attempt; the gate and feasibility filters never empty the list; the snapshot's age is on `/routes/health` |
| Herding and flapping | Hysteresis (O1.3), `max_share` and the ramp (O5.6), tested with Review Focus 4 |
| An additive field shipped producer-first breaks a consumer | The consumer-first rule in Global Constraints; each producer change is its own later PR |
| Deferral holds users' money longer | Bounded by the class deadline; `payout.in_flight` (2 h) still alerts; `PAYOUT_IN_FLIGHT_MAX_AGE` must stay above every class deadline, a rule written in CONFIGURATION.md as it already is for `MOM_INQUIRY_FOR` |
| Load runs on the Mac are noisy (sleep, OOM when building all services) | `caffeinate -i`, build the images first, compare runs only within one session, raw summaries committed |
| The program is long | Each phase stands alone: O1 alone gives the SLA dashboards; O2 alone gives explainable routing |
