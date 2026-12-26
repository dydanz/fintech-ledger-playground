# Chaos Runbook: Immutable Ledger

**Plan step:** P6.3 (`docs/ledger-chaos-runbook`), TRD §13.5 · **Runs:** 2026-11-08 · **Code:** `main` after #37, harness commit `764da16`

This runbook has two uses:
- **To repeat a drill:** §3 has the steps, §4 what to watch.
- **For the recorded results:** §2 is the verdict, §5 the run details, §6 what the drills found.

## 1. What a drill checks

Each drill injects one fault while a client writes 50 credits and debits per second across 100 accounts. The client behaves like a payments caller: a request that gets a 5xx, no response or `409 request_in_progress` is retried every second with the same `Idempotency-Key`, until it gets a final answer.

After the run, `scripts/chaos/check.py` compares the system with what the client was told:

| Check | Passes when |
| :--- | :--- |
| Every request answered | No request was still failing after 180 s of retries |
| Confirmed transactions in Postgres | Every transaction id the client received exists, and no two keys share one |
| States match the answers | A 201 or 202 is SETTLED (a 202 through the sweeper); a 422 is FAILED |
| Nothing extra | No transaction exists for these accounts that the client wasn't told about: no partial or duplicate writes |
| Nothing stuck | No PENDING or PROCESSING left, and no `FAILED processing_timeout` |
| Balances | Each account's balance equals the sum of its confirmed amounts |
| Events | Every outbox row written during the run is on `ledger.events.v1`. Duplicates are allowed (at-least-once delivery) and counted |
| The fault's own expectation | §13.5, listed per fault in §2 |
| Reconciler | A full sweep after the run (forced by restarting `ledger-worker`) finds 0 mismatches |

The runner also samples the outbox and in-flight transactions every second.
- **Stalls:** a gap of more than 5 s between samples means the host slept or the VM froze, and the run is reported `INVALID` (§7).
- **Logs:** it counts every non-success log event from ledger-api, ledger-worker and fraud-engine.

## 2. Verdict

| Fault | §13.5 expects | Result | Status |
| :--- | :--- | :--- | :--- |
| Stop Redis (60 s) | Writes continue; idempotency falls back to Postgres | 9,101 of 9,101 writes answered on the first try. Write time p50 191 ms, p99 235 ms during the outage (5 ms / 55 ms before). Since #60's breaker: p50 2 ms, p99 16–23 ms during it | ✅ Met (latency: fixed, §6.2) |
| Stop Kafka (5 min) | Writes continue; the outbox grows and drains after recovery with no loss | 21,101 of 21,101 answered on the first try, latency unchanged. The outbox grew to 46,320 rows and drained 9 s after Kafka started. 0 of 63,503 events lost, 458 delivered twice | ✅ Met (alerting: §6.1) |
| Kill -9 Postgres (30 s) | 503 `ledger_unavailable`; no partial state; the sweeper finishes any PENDING after recovery | 866 requests failed for up to 34 s. Their 15,303 failed attempts were all `503 ledger_unavailable`, except 1 connection cut at the kill. All 866 succeeded with their keys after recovery: no missing, extra or duplicate transactions. One write had committed only Tx1 and got a 202; the sweeper completed it (`ledger.recover stuck_pending`) | ✅ Met |
| Kill -9 the `ledger-worker` leader | A new leader within 10 s | All 7 jobs taken over by the other replica 2.2 s after the kill; writes unaffected; outbox lag peaked at 1.3 s | ✅ Met |

Every recorded run also passed the common checks in §1 and had no host stalls. Each was followed by a clean full sweep: 0 mismatches over up to 96,962 transactions and 1,100 ledgers.

**Problems found:**
- **Fixed** (`fix/outbox-publish-stall`): a Kafka outage blocked the outbox relay for its whole length, so the relay didn't report lag or escalate errors while it lasted. The lag alert fired 4.5 minutes in, through its "no heartbeat" path. After the fix, the same drill fired the alert on the lag value 2.5 minutes in (§6.1).
- **Fixed** (`fix/worker-hung-leader`, #59): a hung (not dead) worker leader kept its jobs indefinitely. Now the follower takes them over about 10 s into the freeze (§6.3). This is outside §13.5 and was found with an extra probe.

## 3. How to run a drill

Use a throwaway compose project. The drills stop and kill containers, and the accounts they create stay in the database.

```bash
COMPOSE_PROJECT_NAME=chaos make load-up                 # make up, fraud thresholds raised (see below)
COMPOSE_PROJECT_NAME=chaos make chaos FAULT=redis       # about 4 minutes
COMPOSE_PROJECT_NAME=chaos make chaos FAULT=kafka       # about 8 minutes
COMPOSE_PROJECT_NAME=chaos make chaos FAULT=postgres    # about 3 minutes
COMPOSE_PROJECT_NAME=chaos make chaos FAULT=worker      # about 3 minutes
COMPOSE_PROJECT_NAME=chaos docker compose down -v       # remove it afterwards
```

**Fraud thresholds:** `make load-up` raises them. Each account receives about 18 writes a minute, and the real thresholds would freeze the accounts within a minute, so the drill would measure `account_frozen` instead of the fault.

**Host:** keep it awake and on power. On battery, macOS sleeps despite `caffeinate`, and a run with a stall is reported `INVALID` (exit 3).

**Exit code:** `run.sh` exits non-zero when any check fails.

**Results:** each run writes `chaos-results/<run>-<fault>/` with:
- `report.txt`: the timeline, the checks, the log event counts and the reconciler result;
- `k6.txt` and `summary.json`;
- `k6-log.json`: every final answer and failed attempt;
- `samples.txt`: the 1 s samples.

**Settings:** `HOLD`, `WARMUP`, `TAIL`, `RATE`, `ACCOUNTS` and `RETRY_FOR` override the defaults.

### What each fault does

| `FAULT` | Injection | Recovery |
| :--- | :--- | :--- |
| `redis` | `docker compose stop redis`, 30 s after the first write | `start redis` after `HOLD` (60 s) |
| `kafka` | `docker compose stop kafka`. Every 30 s it records the outbox backlog and the state of the alert `Ledger outbox lag above 5 s` | `start kafka` after `HOLD` (300 s); records how long the outbox takes to drain |
| `postgres` | `docker compose kill -s SIGKILL postgres`: a crash, not a clean shutdown | `start postgres` after `HOLD` (30 s); records when it accepts queries and when nothing is PENDING |
| `worker` | Scales `ledger-worker` to 2 replicas, finds the one holding the `outbox_relay` lock, and runs `docker kill -s KILL` on it | Records when the other replica logs `app.leader state=acquired` for each job; scales back to 1 at the end |

### On the kind cluster (plan K5.5)

The same drills run on the kind cluster of `make k8s-up`, through the same client and checks. Use a throwaway cluster: they kill pods and drain a node.

```bash
make k8s-up                                   # or APPS_OVERLAY=ci LOAD_IMAGES=1 IMAGE_TAG=ci, as CI does
export KUBECONFIG=$PWD/.local/kubeconfig      # the runner refuses any context but kind-ledger
RUNTIME=k8s make chaos FAULT=redis            # one drill
make k8s-chaos                                # all five, one after another (FAULTS=... for some)
```

Results go to `chaos-results/k8s-<run>-<fault>/`, with the same files as on compose. The kind-e2e workflow runs all five when it's dispatched with `job=chaos`, and uploads them as the artifact `kind-chaos-results`.

| `FAULT` | Injection | Recovery |
| :--- | :--- | :--- |
| `redis` | StatefulSet `redis` scaled to 0 | Scaled to 1 after `HOLD` (60 s) |
| `kafka` | Strimzi reconciliation paused and StrimziPodSet `ledger-dual-role` deleted: the broker pod is gone | Reconciliation resumed after `HOLD` (300 s); Strimzi recreates the pod |
| `postgres` | The CNPG primary's `postgres` container gets SIGKILL (`crictl stop -t 0` on its node) | The kubelet restarts it at once: no `HOLD`. One instance, so a restart, not a failover |
| `worker` | `ledger-worker` scaled to 2; the replica leading `outbox_relay` gets SIGKILL the same way | The other replica's `app.leader acquired` lines; scaled back to 1 |
| `drain` | `kubectl drain` of the app node (`zone=app`), deleting its pods (`--disable-eviction`, as when a node is lost) | Uncordoned after `HOLD` (30 s); records when ledger-api, ledger-worker and fraud-engine are rolled out again |

During a drill the runner suspends Flux on the Kustomizations it changes (`apps-core`, and `data` for redis and kafka), raises fraud-engine's thresholds with `kubectl set env`, and puts both back on exit. k6 runs in Docker on the host, through a `kubectl port-forward` to ledger-api that restarts itself when it drops. The drain's expectation in `check.py`: while the node is out, a failed attempt is only a refused connection, a 5xx or `409 request_in_progress`.

On kind the client backs off instead of retrying every second. It waits 1, 2, 4 and 8 s, then 16 s between tries, and each wait is jittered down to half (`RETRY_BACKOFF_MAX=16`; compose keeps 1). k6 lets every request finish, for up to `RETRY_FOR` past the end of the writes, so the database never holds a transaction for a request that was cut off. Why both are needed is in §6.5. `retry_backoff_max=1` on a kind-e2e dispatch (or `RETRY_BACKOFF_MAX=1`) runs the old client, which ledger-api now takes since #280.

### Running a drill by hand

The steps for a shared or production-like environment are the same as in the table: inject, hold, recover. Watch the signals in §4 while the fault is active.

- **Afterwards:** check that the ledger dashboard is clean, and that the next `ledger.reconcile` summary has `mismatches=0`.
- **Forcing a full sweep:** restart `ledger-worker`. The replica that gains `reconciler` leadership sweeps everything.

## 4. What to watch during each fault

| Fault | Expected signals (Loki: `{service="…"} \| json \| event="…"`) | Not expected |
| :--- | :--- | :--- |
| Redis | ledger-api `dependency.call` warn, `dependency=redis`, `reason` `timeout` or `unknown`: once when Redis goes, and one `outcome=success` line when it's back (§6.2). fraud-engine `dependency.call` warn while it retries. Writes stay 201 | Any 5xx; `ledger.idempotency` replays (there are none without retries) |
| Kafka | `outbox.publish` warn `kafka_unavailable` every 10–15 s (the 10 s publish timeout plus backoff), error from 1 minute on. `outbox.lag` warn every 30 s with the growing `pending` and `lag_ms`. The alert `Ledger outbox lag above 5 s` goes Pending within about 30 s and fires about 2.5 min in. After recovery: `outbox.lag` back to info, lag 0. (Before the fix in §6.1, `outbox.lag` went silent and the alert fired at about 4.5 min, on NoData.) | Any write failure; outbox rows still unpublished a minute after Kafka is back |
| Postgres | Every write is 503 `ledger_unavailable`, answered quickly (access log: p50 3 ms, p99 95 ms, max 110 ms). ledger-api `ledger.credit`/`ledger.debit` failure `pg_error`. ledger-worker `app.leader` failure `connection_lost` and `pg_error`, then `acquired` again after recovery. `outbox.publish` failure `pg_error`. After recovery: `ledger.recover stuck_pending` for any write that committed only Tx1 | Requests hanging until the client timeout; `processing_timeout`; reconciler mismatches |
| Worker | The surviving replica logs `app.leader state=acquired` for all 7 jobs within the 5 s `AcquireEvery`. Outbox lag peaks at about 1 s | Lag beyond a few seconds; any job without a leader |

## 5. Recorded runs

All on commit `764da16`, compose project `chaos`: Postgres 17, Kafka 4.1.0 (single broker), Redis 7.4, one ledger-api, one ledger-worker (two in the worker drill) and fraud-engine. Docker Desktop on an Apple M-series Mac, on power.

| Fault | Run | Writes | Retried | Write time p50 / p99 before → during → after | Outbox peak | Full sweep |
| :--- | :--- | ---: | ---: | :--- | :--- | :--- |
| redis | `1794175965` | 9,101 | 0 | 5 / 55 → 191 / 235 → 5 / 29 ms | 5 rows, 14 ms | clean, 62,985 tx |
| kafka | `1794176181` | 21,101 | 0 | 5 / 20 → 4 / 18 → 5 / 56 ms | 46,320 rows, 309 s | clean, 84,086 tx |
| postgres | `1794176637` | 6,775 | 866 (max 35 tries, 34.6 s) | 5 / 32 → 6 / 22 → 5 / 33,459 ms ¹ | 2,749 rows, 35 s | clean, 90,861 tx |
| worker | `1794176824` | 6,101 | 0 | 5 / 12 → 5 / 19 → 5 / 21 ms | 196 rows, 1.3 s | clean, 96,962 tx |

¹ The time until a final answer, retries included, grouped by when the answer came. Requests failing during the outage are answered after it, so they land in "after".

The full sweep's counts grow from run to run because the drills share one database.

**Timelines from the reports (UTC):**

- **Kafka:**

  | Time | Event |
  | :--- | :--- |
  | 22:16:54 | Kafka stopped |
  | 22:19:26 | Alert Pending (NoData) |
  | 22:21:27 | Alert firing (NoData), backlog 40,918 rows |
  | 22:21:57 | Kafka started |
  | 22:22:06 | Outbox drained |

- **Postgres:**

  | Time | Event |
  | :--- | :--- |
  | 22:24:30 | Killed |
  | 22:25:00 | Started |
  | 22:25:04 | Accepting queries; the last failed attempt |
  | 22:25:08 | Nothing PENDING |

- **Worker:**

  | Time | Event |
  | :--- | :--- |
  | 22:27:51 | Leader killed, holding all 7 jobs, outbox pending 2 |
  | 22:27:53 | All 7 jobs acquired by the other replica (2.2 s after the kill) |

### Recorded runs on the kind cluster (plan K5.5)

All on commit `f8b89f0`, kind-e2e run [51046021632](https://github.com/dydanz/fintech-ledger-playground/actions/runs/51046021632) (job `chaos`, dispatched):
- **Runner:** a GitHub-hosted `ubuntu-24.04` runner, kind with the `ci` overlay (images built from the commit).
- **Cluster:** Postgres 17 on CloudNativePG (one instance), Kafka 4.4.0 on Strimzi (one broker), Redis 7.4, one ledger-api, one ledger-worker (two in the worker drill) and fraud-engine, all in the Istio ambient mesh.
- **Client:** k6 on the runner, through a port-forward to ledger-api, backing off as in §3.

Every drill: **PASS** (every check, and a full sweep with 0 mismatches). The five drills took 1,337 s together.

| Fault | Run | Writes | Retried | Time to answer p50 / p99 before → during → after | Outbox peak | Full sweep | Compose (above) |
| :--- | :--- | ---: | ---: | :--- | :--- | :--- | :--- |
| redis | `1797939399` | 9,100 | 0 | 9 / 46 → 7 / 55 → 9 / 37 ms | 103 rows, 375 ms | clean, 9,100 tx | 191 / 235 ms during (before §6.2's fix) |
| kafka | `1797939628` | 21,101 | 0 | 9 / 44 → 8 / 35 → 13 / 251 ms | 49,667 rows, 331 s | clean, 30,201 tx | 46,320 rows, 309 s |
| postgres | `1797940103` | 6,004 | 143 (max 5 tries, 12.1 s) | 9 / 48 → 10 / 93 → 8 / 5,506 ms ¹ | 23 rows, 4.7 s | clean, 36,205 tx | 866 retried, max 34.6 s |
| worker | `1797940252` | 6,101 | 0 | 8 / 25 → 9 / 40 → 8 / 34 ms | 7 rows, 40 ms | clean, 42,306 tx | 196 rows, 1.3 s |
| drain | `1797940413` | 13,190 ² | 1,959 (max 12 tries, 94.2 s) | 8 / 69 → 15 / 486 → 9 / 84,898 ms ¹ | 120 rows, 68 s | clean, 55,496 tx | not on compose |

¹ As above: answers to requests that failed during the outage land in "after".
² k6 dropped 1,911 of the 15,001 scheduled writes: while about 2,000 requests waited between retries, it couldn't start new VUs fast enough (§7).

**Timelines (UTC):**

- **Kafka:** the broker pod was gone at 11:41:13, 4 s after the fault. The timeline confirms that Flux stayed suspended and Strimzi stayed paused for the whole hold. Reconciliation resumed at 11:46:20, the broker was Ready at 11:46:46 (25 s), and the outbox drained at 11:47:12 (23 s later). 32 events reached the topic twice (at-least-once delivery; consumers deduplicate on `event_id`).
- **Postgres:** killed at 11:49:03, accepting queries again at 11:49:08. The last failed attempt was at 11:49:08. One write was caught between Tx1 and Tx2 (`tx2_error`, `unexpected EOF`), and the sweeper completed it.
- **Worker:** the leader held all 7 jobs and was killed at 11:51:48. The other replica acquired all 7 in 0.9 s.
- **Drain:** drained at 11:54:31 (33 pods deleted) and uncordoned at 11:55:01. ledger-api, ledger-worker and fraud-engine were Ready again 21 s later. The client's failed attempts ran from 11:54:13 to 11:55:29.

**Earlier runs:**

| Run | Commit | Client | Result |
| :--- | :--- | :--- | :--- |
| [51028207249](https://github.com/dydanz/fintech-ledger-playground/actions/runs/51028207249) | `a9a937b` | fixed 1 s retries | All five passed. The drain was 1,404 retried, max 65.7 s. |
| [51035263724](https://github.com/dydanz/fintech-ledger-playground/actions/runs/51035263724) | `03e6044` | fixed 1 s retries | The drain failed: 3,159 transactions the client was never told about, 469 PENDING, every balance off. The other four passed. |
| [51042381834](https://github.com/dydanz/fintech-ledger-playground/actions/runs/51042381834) | `157a1fd` | fixed 1 s retries | The drain alone failed the same way. Its report gave the cause in §6.5. |

**Differences from compose, explained:**

- **Postgres is a restart, not a promotion.** CloudNativePG has one instance here, so the kubelet restarted the killed container at once (4 to 5 s until queries) instead of compose's 30 s hold. The writes that failed are the same kind: `503 ledger_unavailable`, then retries to a final answer.
- **Worker:** Kubernetes starts the killed container again within seconds, so the replica that takes over could be either. In these runs it was the other replica, as on compose.
- **Redis:** about 7 ms during the outage, against 191 ms on compose. The compose numbers predate §6.2's fix, which skips the cache while it is down.
- **Kafka:** the drill doesn't query Grafana on kind, so it doesn't check the alert `Ledger outbox lag above 5 s`. The `outbox.lag` events that alert fires on are in the report.
- **Drain** has no compose equivalent. With one app node, every app pod is down until the node is back, so all clients get refused connections. Every write still got exactly one transaction: 0 missing, 0 extra, every balance right.
- **Client:** it backs off on kind (§3). Compose's numbers are with 1 s retries.

**Found while building the runner on kind (not ledger bugs):**

- Reading Kafka with its CLI inside the broker's container got the broker OOM-killed: both JVMs shared its 1 GiB limit. The runner now reads Kafka from outside the cluster (`scripts/chaos/kafkaread`).
- A Kustomization that is suspended while its previous reconcile is still running still applies that reconcile. The runner waits for each resumed Kustomization to be Ready before the next drill.
- A `kubectl port-forward` whose pod went away can stay up and refuse every connection, so a watchdog restarts it.
- k6 stops a running iteration 30 s after the end of the writes by default. A request still retrying then had committed its transaction but never got an answer, and `check.py` counted it as one the client wasn't told about. The runner now gives k6 `RETRY_FOR` + 30 s.

## 6. Findings

### 6.1 A Kafka outage blocked the outbox relay, hiding the lag (fixed)

**What happened:**
- The first publish after the stop failed at once (22:17:07, `unable to dial`). The relay's next batch of 500 rows then blocked: `Publish` returned only at 22:22:03, after Kafka was back, with `failing_ms=296244`. `OUTBOX_PUBLISH_TIMEOUT` is 10 s.
- While it was blocked, the relay's loop didn't run, so:
  - no `outbox.lag` events: the heartbeat went silent;
  - no escalation of `outbox.publish` to error after 1 minute. The error line was logged at recovery.
- The alert `Ledger outbox lag above 5 s` fired only through its NoData path ("no outbox.lag heartbeat for 2 minutes"). It went Pending at about 2.5 min and fired at about 4.5 min. Its summary blamed a relay that wasn't running, when Kafka was down.

**Cause:**
- `Relay.Drain` bounds each batch with `context.WithTimeout(ctx, PublishTimeout)` and calls franz-go's `ProduceSync`.
- franz-go fails buffered records on context cancellation only when that's "safe": with idempotent production (the default), it isn't once a produce request has been sent. The client then retries until the broker answers.
- `TestStalledPublishIsLoggedAndRetried` passes because its fake publisher honours the context. The real client doesn't.

**Why nothing was lost:** events stay in the outbox until they're published, and they all drained within 9 s of recovery. Detection is what suffers:
- the lag alert is late and misleading;
- the publish error never escalates while the outage lasts.

**Fix** (`fix/outbox-publish-stall`):
- **Publish:** `kafka.Producer.Publish` returns when its context ends, leaving the records in flight. Until they settle it produces nothing new and waits for them instead. So however often the relay retries, an outage costs at most one extra copy of one batch.
- **Heartbeat:** the relay logs `outbox.lag` from its own goroutine, so a slow or stuck publish can't silence it.
- **Tests:**
  - **Kafka tests:** a broker that holds produce requests unanswered (franz-go's `kfake`) reproduces the stall with the real client. `TestPublishReturnsAtTheDeadlineWhenTheBrokerStopsAnswering` and `TestPublishDoesNotRebufferWhileAnAbandonedBatchIsInFlight` both fail on the old `Publish`.
  - **Relay test:** `TestLagIsReportedWhilePublishIsStuck` uses a publisher that ignores its context, and fails with the old inline heartbeat.

**The drill after the fix** (run `1794220886`, commit `468ec06`):

| | Before (run `1794176181`) | After |
| :--- | :--- | :--- |
| `outbox.publish` failures logged during the 5-minute outage | 2 (the error only at recovery) | 22, warn then error from 71 s on |
| `outbox.lag` during the outage | none | every 30 s, `lag_ms` up to 287,606 |
| Alert `Ledger outbox lag above 5 s` | Pending at 2.5 min on NoData, firing at 4.5 min | Pending at 33 s on the lag value, firing at 2 min 33 s |
| Backlog cleared after Kafka started | 8 s | 11 s: the relay may be up to 5 s into its retry backoff when the broker returns |
| Events delivered twice | 458 | 1 |
| Lost events, data checks, full sweep | 0 lost, all pass, clean | 0 lost, all pass, clean |

The table's backlog times are read from the 1 s samples: the first sample with at most 3 unpublished rows and lag under 100 ms. The runner's own "outbox drained" mark (9 s and 23 s) waits for a sample with exactly 0 unpublished rows. While writes continue, that depends on when the sample happens to land.

The alert also showed `Pending (NoData)` in the first minute of the after run. That came from the stack itself: it had started 51 s before the fault, and Grafana's first evaluation, 24 s after the start, had no heartbeat in Loki yet. The NoData state cleared at 10:43:00, while the lag-value path stayed Pending and then fired.

### 6.2 A Redis outage added about 190 ms to every write (fixed)

**What happens:**
- With Redis down, each write tries the idempotency cache twice (`idempotency_get` before Tx1, `idempotency_set` after). Each try waits out the 100 ms `cacheTimeout`.
- Writes keep succeeding, but they take 191 ms at p50 and 235 ms at p99. That exceeds the NFR-2 p99 target of 150 ms for as long as Redis is down.
- It's also two `dependency.call` warn lines per write: 6,148 in 60 s at 50/s. At 300 TPS that would be about 600 lines a second.

**Fix** (`perf/idempotency-cache-breaker`, #60): a circuit breaker in front of the cache.
- The first failed call logs `dependency.call` once (with `retry_in`) and opens the breaker. Writes then skip Redis and go straight to Postgres, which decides replays anyway.
- Every `LedgerConfig.CacheRetry` (5 s), one call probes Redis; the others keep skipping. A failed probe isn't logged again. The probe that finds Redis back logs `dependency.call` `outcome=success` with `down_ms` and `skipped`.
- So the outage costs one 100 ms wait per 5 s instead of two per write, and two log lines instead of two per write. The catalog records the once-per-outage exception, as it already did for `outbox.Notifier` and the console's Loki calls.

**The drill again,** on an isolated stack, alternating builds (`make chaos FAULT=redis`, 50 writes/s, Redis stopped for 60 s):

| Run | ledger-api | Write time p50 / p99 before → during → after | `dependency.call` lines (Loki, `dependency=redis`) |
| :--- | :--- | :--- | :--- |
| `1794465809` | breaker | 3 / 16 → 2 / 16 → 3 / 231 ms | 4: the opening failure, the recovery (`skipped` 6,122, `down_ms` 61,284), then a 12 ms blip that opened and closed it |
| `1794466068` | `main` | 3 / 11 → 191 / 330 → 3 / 19 ms | 6,069: two per write (get and set) |
| `1794466298` | breaker | 3 / 11 → 2 / 23 → 3 / 142 ms | 2: the opening failure, the recovery (`skipped` 6,120) |
| `1794466597` | `main` | 3 / 88 → 193 / 357 → 6 / 1,875 ms | 6,126 |

During the outage, the probe adds about 100 ms to one write every 5 s, which shows as `max` 108–119 ms. The "after" p99 varies between runs on both builds (19 to 1,875 ms). The slow writes come in bursts that start 15–60 s after Redis is back, unrelated to the recovery moment. In one burst, every in-flight request finished within 30 ms of the others, and no cache timeout was logged. That's the laptop under load (Docker Desktop), not the cache: `main` shows it too.

### 6.3 A hung leader kept its jobs (outside §13.5; fixed)

**The probe:**
- The kill drill covers a leader that dies: its connections close, Postgres releases the advisory locks, and the other replica takes over within `AcquireEvery`.
- As an extra probe, I froze the leader with `docker pause` for 60 s. The follower took over **no** jobs, and the frozen replica kept all 7 advisory locks.
- The frozen process's TCP connections stay open, so Postgres has no reason to end its sessions. Its pings stop, but nothing on the Postgres side notices.

**Why it matters:** a leader stuck in a GC pause, a deadlock or a frozen VM would stop every ledger-worker job until it recovers or is killed:
- the outbox relay;
- the sweeper;
- the reconciler.

**Fix** (`fix/worker-hung-leader`, #59):
- On becoming leader, a replica sets `idle_session_timeout` to `Runner.LeaseTimeout` (10 s) on its lock connection. It pings that connection every `LeaseCheck` (1 s), so a healthy leader is never idle for that long. A frozen one is: Postgres ends its session, which frees the locks.
- The setting is reset before the connection returns to the pool. Otherwise a pooled connection would be killed while it sat idle.
- When the frozen replica resumes, its next ping fails. It cancels its jobs and logs `app.leader failure connection_lost` for each one. In the at most `LeaseCheck` before that ping, a job that was frozen mid-run can carry on alongside the new leader, as after a network partition. For three jobs that's harmless:
  - the relay's publishes are at-least-once;
  - the sweeper locks each transaction `FOR UPDATE`, and processing a finished one is a no-op;
  - the reconciler only reads.

  For the partition, purge and archiver jobs, this overlap hasn't been checked.
- **Tests:**
  - `TestHungLeaderLosesTheLock`: a leader that never pings loses the lock;
  - `TestLeaseTimeoutIsResetBeforeTheConnectionReturnsToThePool`: catches a missing reset.

**The probe again**, with `docker pause` on the leader for 60 s and two replicas on an isolated stack:

| | `main` | With the fix |
| :--- | :--- | :--- |
| Advisory locks held by the frozen leader | all 7, for the whole 60 s | all 7 until about 9 s, then none |
| Jobs taken over by the follower | 0 | 7 (`app.leader acquired`), about 10 s into the freeze |
| The frozen leader after `docker unpause` | carries on leading | 7 × `app.leader failure connection_lost`, then `released`; the follower stays leader |

### 6.4 Smaller observations

- **Sweeper path:** the Postgres crash caught one write between Tx1 and Tx2. The client got a 202; after recovery the sweeper completed it (`ledger.recover stuck_pending`), and a retry with the same key would replay it. Whether a run catches such a write is down to timing: the earlier, unrecorded run (`1794175306`) caught none. `TestSweeperCompletesStuckTransactions` covers this path deterministically.
- **Duplicates after a Kafka outage:** 458 of 63,503 events (0.7%) were delivered twice. That is at-least-once delivery working as designed (TRD §7.3): fraud-engine skips events it has seen (`fraud:seen:<event_id>`).
- **Fast failure:** with Postgres down, ledger-api answers 503 quickly rather than hanging (p99 95 ms in the access log). Connections fail at once for two reasons:
  - **While the container is gone:** the `postgres` hostname stops resolving (`no such host`).
  - **While it restarts:** `57P03 the database system is starting up`, or `connection refused`.

  A network partition that drops packets instead would make requests wait on the connection timeouts. This drill didn't test that.
- **Restart policy:** `docker kill` counts as a manual stop, so Docker didn't restart the killed worker (`restarts=0`). A real crash (panic, OOM kill) is restarted by `restart: unless-stopped`.
- **Fraud engine:** it retried through the Redis outage (`dependency.call` warn) and was caught up, with consumer lag 0, after every drill.

### 6.5 A burst of retries kept ledger-api overloaded after a node drain (fixed, #280)

**Seen on kind** in runs 51035263724 and 51042381834, with clients retrying every second. The drain kept ledger-api away for about 80 s. Every write of that time kept retrying, and when ledger-api came back they all retried at once: the runner saw up to 1,647 requests in flight (3,128 in the first run).

**What happened:**
- **Requests timed out waiting for Postgres.** They waited for a connection longer than the client's 10 s timeout and were cancelled: 4,791 `begin: context canceled` (`pg_error`), and 303 after Tx1 had committed (`tx2_error`).
- **ledger-api ran out of memory.** It was OOMKilled once at its 256Mi limit, which started a second outage.
- **Retries kept getting 409.** PENDING/PROCESSING stayed at 900 to 1,500 rows for four minutes, and each retry of those got `409 request_in_progress` until the sweeper reached it.
- **The sweeper set the pace.** It completed 100 transactions every 5 s, and it needed 71 s to clear the rest after the client stopped.
- **Answers came minutes late.** After the fault they took p50 112 s and max 295 s. Nothing was lost, duplicated or left PENDING, and the full sweep was clean.

**Why it mattered:** ledger-api took every request it was given. It had no limit on requests in flight and did no load shedding, so a client fleet that retries without backoff could keep it overloaded long after a short outage.

**First change (K5.5):** the kind client backs off with jitter (§3), as payments clients should, and k6 lets every request finish. The drain then recovered within 30 s of the node coming back.

**The fix (#280):**
- **A cap on requests in flight.** At most `LEDGER_MAX_IN_FLIGHT` (64, twice the pool) on `/internal/v1` and `/api/v1/ledger`. One more waits up to `LEDGER_ADMIT_WAIT` (250 ms) for a slot, then gets `503 overloaded` with `Retry-After: 1`, before its body, auth or Postgres. Event `ledger.admission`, once per shedding period; panel in `ledger.json`.
- **Memory.** `GOMEMLIMIT=200MiB` under the 256Mi limit.
- **The sweeper follows a backlog.** While a batch comes back full it takes the next one at once, for up to a minute per run.
- **The drill checks it.** The drain fails when PENDING/PROCESSING passes 2 × `LEDGER_MAX_IN_FLIGHT` (the writes the drain cut, plus those in flight after it). Before, a drain with 1 s retries passed every data check with the cap off, because k6 now waits for every request.

**Verified on kind** with the old 1 s client (`retry_backoff_max=1`):

| Run | Commit | Cap | PENDING/PROCESSING peak | Failed attempts after the fault | Answers after the fault | ledger-api memory | Result |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| [51972210527](https://github.com/dydanz/fintech-ledger-playground/actions/runs/51972210527) | `c281e3b` | 64 | 42 | 1,026 `503 overloaded`, no 409 | p50 22 ms, max 96 s | peak 109 MiB, no OOM kill | PASS |
| [51976018612](https://github.com/dydanz/fintech-ledger-playground/actions/runs/51976018612) | `89398bd` | 64 | 42 | 136 `503 overloaded`, no 409 | p50 6 ms, max 74 s | peak 107 MiB, no OOM kill | PASS |
| [51979535964](https://github.com/dydanz/fintech-ledger-playground/actions/runs/51979535964) | `dc05f7b` | 64 | 29 | 111 `503 overloaded`, no 409 | p50 7 ms, max 68 s | peak 96 MiB, no OOM kill | PASS |
| [51972212836](https://github.com/dydanz/fintech-ledger-playground/actions/runs/51972212836) | `9cced5c` | off | 1,265 | 7,488 `409 request_in_progress`; 610 sweeper recoveries | p50 78 ms, max 123 s | peak 143 MiB, no OOM kill | INVALID (a 9 s host stall); every data check passed |
| [51976021237](https://github.com/dydanz/fintech-ledger-playground/actions/runs/51976021237) | `a1b347b` | off | 989 | none but refused connections | p50 13 ms, max 72 s | peak 123 MiB, no OOM kill | FAIL: "ledger-api took the burst" |

In run 51979535964, ledger-api's own log shows the shedding: six periods in the 11 s after it was Ready (17:12:15 to 17:12:26), refusing 2,364, then 638, 527, 402, 249 and 96 requests, 4,276 in all. The client saw only 111 of them as `503 overloaded`; its other failed attempts in that window were status 0. Why is not yet understood: one guess is the `kubectl port-forward` the client goes through, which carries every connection over one stream to the pod.

The longest answers are writes sent at the start of the outage, which kept retrying until ledger-api was back about a minute later. With the cap off, the memory limit and the sweeper's loop alone kept ledger-api alive, but the backlog of writes cut between Tx1 and Tx2 came back.

## 7. Limits

- **Single nodes.** One Kafka broker and one Postgres without a standby. Broker failover and Postgres promotion (NFR-6, RPO 0) need the production topology, so they aren't covered here.
- **Clean faults.** Containers were stopped or killed. Network partitions, packet loss, slow disks and clock skew weren't injected.
- **One host.** Every service, k6 and the observability stack share one Docker Desktop VM.
- **Log counts.** Docker keeps 3 × 10 MB of logs per container, so ledger-api's access log rotates within a few drills. The log event counts in each `report.txt` are taken right after its run. Counts read later can be smaller: of the Postgres run's 503s, only 4,751 were still in the log by the end. The client-side counts come from `k6-log.json`, which isn't rotated.
- **kind (K5.5).** The Kubernetes drills share the same limits: one broker, one Postgres instance, one runner (Docker on a 4-CPU GitHub runner), and only clean faults. The drain covers a node going away, but not a node that stays up with a broken network. k6 can't start VUs fast enough while a long outage holds thousands of them, so the drain sends fewer writes than scheduled (1,911 of 15,001 dropped in the recorded run).
- **Host sleep.** An earlier attempt was invalidated when the Mac slept on battery mid-run (a 928 s gap). The runner now detects this and reports such a run `INVALID`.
