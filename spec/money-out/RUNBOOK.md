# Money-out runbook

**For the on-call engineer.** The commands below use the local compose stack (`make up-money-out`). Anywhere else, run the same binary with the same environment.

**Ops API reads need a client from `MOM_CLIENTS`:**
```bash
TOK=dev-ops-token     # local only
curl -s -H "Authorization: Bearer $TOK" http://127.0.0.1:8085/transfers/<transfer_id> | jq
```

**Ground rules:**
- **Nothing here edits a database by hand.** Every action below is a command that journals what it did, and who did it (`--by`).
- **Never resolve a transfer before you know the bank's answer.** Resolving `FAILED` voids the user's debit and gives the money back. If the bank did pay, the money has now gone out twice.

## 1. Reading a reconciliation report

The daily run reconciles yesterday (WIB) at 01:00 WIB. To run, or re-run, any date:

```bash
docker compose run --rm money-out-middleware recon --date 2026-11-29     # prints the report as JSON
curl -s -H "Authorization: Bearer $TOK" http://127.0.0.1:8085/reconciliation/2026-11-29 | jq
```

**Re-running a date is safe.** It never raises an exception twice, and never changes a transfer except to journal a new exception. `GET` returns the date's **latest** run and **every** exception raised for the date.

**The report (`run.report`):**

| Field | Meaning |
| :--- | :--- |
| `transfers`, `amount`, `currency` | Transfers received on the date, and their sum in minor units |
| `matched` / `mismatched` | Of those, how many have no exception / at least one |
| `exceptions`, `new_exceptions` | Found by this run (including stale transfers from other days), and how many for the first time |
| `by_route` | The same totals by the transfer's current bank middleware and rail (`-`: no attempt, e.g. a `CUTOFF`) |
| `checks.<name>` | Each check's `checked`, `matched`, `mismatched`, `unverified` and `skipped` |

**The checks:**
- **The five:** `bank`, `core`, `commands`, `journal` and `stale`.
- **`statements` reads `not_implemented`:** no bank contract has a statement API.
- **`unverified` is not a mismatch:** there was nothing to compare yet. Examples: a middleware or ledger-api didn't answer, an ack was still due, or the row was too fresh for the journal.
- **`skipped`:** the item was outside the bank's look-back, the check isn't configured, or the command was invalid.

**Each exception, and what to do:**

| `type` (check) | `mom_value` vs `external_value` | What it means | Do |
| :--- | :--- | :--- | :--- |
| `bank_status_mismatch` (1) | MOM's attempt status vs the bank's | The bank disagrees with what MOM recorded for an attempt. **MOM `FAILED`, bank `SUCCEEDED`**: the bank paid, and the core has probably voided the debit, so money went out without a debit. **MOM `SUCCEEDED`, bank `FAILED`**: the user was debited for a payment the bank didn't make. A transfer that isn't final is parked (`review_reason` `recon`). | Confirm with the bank (its reference is on the attempt). For a parked transfer, resolve it (§2). For a terminal one, MOM can't move it: raise a core correction (`payout-correction:<transfer_id>:<n>`, T§2.3) with finance. |
| `core_ack_missing` (2) | e.g. `SUCCEEDED core_ack=pending` | The core never acknowledged the result | Check payout-adapter (`make logs-payout`). Is it consuming `money-out.results.v1`? Is its payout `RELEASING`? See §4. |
| `core_entry_missing` (2) | the entry expected vs `not found` | The acknowledged core transaction doesn't exist | Escalate: the ack and the core disagree. |
| `core_entry_mismatch` (2) | the entry expected vs the core's (`DEBIT VOIDED …`) | The core's entry isn't the one the outcome maps to. For example, a paid transfer's debit was voided, so the user got the money back. | Escalate to finance: a correction is needed. |
| `command_missing` (2) | `no transfer` vs `do_transfer <amount>` | A valid command on the topic never became a transfer | Check MOM's `transfer.receive` events for it. The payout is `REQUESTED` and its money sits in `payout_clearing`. |
| `journal_mismatch` (3) | `STATE vN` vs `missing vK` / `OTHER vN` | MOM's row and its journal disagree | Check the outbox relay (`outbox.publish` errors, `outbox.lag`). Don't resolve until the journal is whole. |
| `stale` (4) | the state | `ACCEPTED`/`PROCESSING`/`UNKNOWN`/`NEEDS_MANUAL_REVIEW` for over `MOM_RECON_STALE_AFTER` | Listed, never parked. A stale `NEEDS_MANUAL_REVIEW` is waiting for you (§2). |

**When a check pages.** Alert `money-out-recon-mismatch` fires on any of these but `stale`.

## 2. Handling `NEEDS_MANUAL_REVIEW`

**Find them:**
```bash
docker compose exec postgres psql -U auth -d money_out -c \
  "SELECT transfer_id, review_reason, current_attempt, updated_at FROM transfers WHERE state = 'NEEDS_MANUAL_REVIEW' ORDER BY updated_at"
```
Then `GET /transfers/{id}` for its attempts (each with `bank_middleware`, `request_id`, `bank_reference`, `bank_raw_code`) and its routing.

**What a parked transfer owes the core.** Nothing terminal has gone to the core. The user's money is held in `payout_clearing` until you resolve it.

| `review_reason` | Why it's parked | Before you resolve |
| :--- | :--- | :--- |
| `inquiry_deadline` | The bank still hadn't given a final answer after `MOM_INQUIRY_FOR`. A later final answer from the bank still finishes it by itself (Q4). | Ask the bank about the current attempt (`request_id`, `bank_reference`). |
| `late_event` | A bank reported `SUCCEEDED`/`PROCESSING`/`ACCEPTED` for an attempt MOM had already failed or failed over from: **a possible double payment** (alert `money-out-late-event`). It never finishes by itself. | Ask the bank about **every** attempt, not just the current one. |
| `recon` | Reconciliation found a mismatch on it (§1). It never finishes by itself. | Read the exception, then ask the bank. |

**Resolve it as the bank answered:**
```bash
# The bank paid:
docker compose run --rm money-out-middleware resolve --transfer <transfer_id> --status SUCCEEDED \
  --bank-reference <the bank's reference, if MOM has none> --by <your name>

# The bank did not pay, and no other attempt did either:
docker compose run --rm money-out-middleware resolve --transfer <transfer_id> --status FAILED --reason BANK_REJECTED --by <your name>
```

**What resolving does.**
- **It journals `TransferResolved`** (who and what), then the terminal event.
- **It sends the transfer's one result to the core.** payout-adapter then finalizes the debit (`SUCCEEDED`) or voids it (`FAILED`), and acknowledges.
- **It updates the current attempt** if that attempt is still open.

**It's logged** as `transfer.resolve` (warn, with `actor`). A transfer that isn't parked is refused with `not_parked`, and nothing changes.

**When two attempts both paid.** This can happen with `late_event`.
1. Resolve `SUCCEEDED`: the user's debit pays for one of them.
2. Recover the second payment from that bank, outside MOM.
3. If it can't be recovered, finance books the loss as a core correction (Q2).

## 3. Forcing a circuit breaker

**Read the breakers:**
```bash
curl -s -H "Authorization: Bearer $TOK" http://127.0.0.1:8085/bank-middlewares/health | jq '.bank_middlewares[] | select(.state != "CLOSED")'
```

**Force one:**
```bash
docker compose run --rm money-out-middleware breaker --bank-middleware bank-middleware-a --rail BIFAST --state OPEN   --by <your name>
docker compose run --rm money-out-middleware breaker --bank-middleware bank-middleware-a --rail BIFAST --state CLOSED --by <your name>
```

**What forcing does:**
- **It's journaled** as `BreakerChanged` (reason `forced`, with `actor`) and logged as `transfer.breaker`.
- **Every MOM instance applies it** within a second (each instance's breaker view refreshes every second).
- **Inquiries ignore the breaker.** Open or not, in-flight transfers on that bank keep being inquired there.

**A forced OPEN is not a stop.** It half-opens after `MOM_BREAKER_COOLDOWN` like any other open breaker, and the next transfer probes it. **To keep a bank middleware out of routing**, use the kill switch instead:
1. Set `enabled: false` on it in `config/money-out/routing.yaml`.
2. MOM reloads the file within `MOM_ROUTING_RELOAD` and logs `transfer.routing_config` `reloaded`.
3. Remove the line to bring it back.

**When to force CLOSED.** After the bank's incident is over, if you don't want to wait for a probe. If the bank still fails, the breaker opens again on its own.

## 3a. Draining a route

**Drain a route before planned work** the maintenance calendar (`maintenance:` in `routing.yaml`) doesn't cover. Unlike a forced breaker, a drain doesn't half-open on its own; unlike the kill switch, it takes one rail, not the whole bank middleware, and needs no file change.

```bash
docker compose run --rm money-out-middleware route drain   bank-middleware-a/BIFAST --by <your name> --reason "<why, 10-500 characters>"
docker compose run --rm money-out-middleware route undrain bank-middleware-a/BIFAST --by <your name> --reason "<why, 10-500 characters>"
```

**What a drain does:**
- **The route goes `down`** with reason `drained`, journaled as `RouteHealthChanged` (with `actor` and the reason text) and logged as `transfer.route_health` (with `actor`, never the reason text).
- **Every MOM instance skips it** in new routing from its next health refresh (`MOM_HEALTH_INTERVAL`, 10 s): the `route_drained` filter drops it, with reason `drained` in the transfer's decision. It needs `route_drained` in `routing.yaml`'s `filters` (the shipped files have it; routing v1 runs it too).
- **Transfers already on it continue.** Open attempts are inquired there as usual. With `MOM_ROUTING_MODE` `v1` or `shadow`, a transfer routed before the drain may still fail over to it: the drain only changes new routing decisions. With `active`, a failover ranks the routes again and skips it too (`transfer.reroute`, orchestrator O2.4).
- **Undrain** brings it back `healthy` (reason `undrained`), unless its breaker is open; the next refresh judges its numbers again.

**Read the routes:**
```bash
curl -s -H "Authorization: Bearer $TOK" http://127.0.0.1:8085/routes/health | jq '.routes[] | select(.state != "healthy" or .drained)'
```

## 3b. Trying a routing.yaml change before applying it

**Before you change `routing.yaml`** (a new bank middleware, other limits, weights or SLAs), see what it would do (orchestrator O2.5). Both checks only read: nothing is routed or written.

**One transfer, now or at a given time,** with the live config or the candidate, against this instance's live route health and breakers. The answer is the engine v2's full decision: every candidate kept or dropped, why, and each score.
```bash
jq -n --rawfile y new-routing.yaml '{transfer: {amount: {value: "1000000.00", currency: "IDR"}, bank_code: "022"},
  at: "2026-12-10T10:00:00+07:00", routing_yaml: $y}' |
  curl -s -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' -d @- http://127.0.0.1:8085/routing/simulate | jq '.decision.candidates'
```
Leave out `routing_yaml` to ask the live config, and `at` for now. A candidate that doesn't validate gets `400 invalid_config` with every problem in `problems`.

**A whole day, replayed:** that day's routed transfers (WIB business date) through the live `MOM_ROUTING_FILE` and the candidate, each at its own routing time, with the route health of that minute rebuilt from `route_stats` (kept 30 days) and the drains its stored decision recorded. It prints how many first routes change, from which route to which, each route's count under both configs, and with the engine v2 the expected cost of the first routes under both (orchestrator O3.1: a price change shows what it would have cost; volume tiers use each route's month count up to that day).
```bash
docker compose run --rm -v "$PWD/new-routing.yaml:/tmp/new.yaml:ro" money-out-middleware routing simulate --file /tmp/new.yaml --replay 2026-12-10
```
- `--engine v1|v2`: the engine to replay with. The default is the one `MOM_ROUTING_MODE` acts with (`v2` in `active`, else `v1`).
- `--json`: the same report as JSON.
- Breakers aren't stored per minute: the replay treats them as closed. A route drained and undrained during the day counts as drained only for the transfers whose decision recorded it.

## 3c. Going back to routing v1

**The engine v2 acts by default** (`MOM_ROUTING_MODE=active` in `docker-compose.yml`, since the end of orchestrator O2). If its routing misbehaves, switch MOM back to routing v1 and recreate it:
```bash
MOM_ROUTING_MODE=v1 docker compose --profile money-out up -d money-out-middleware
```
- Transfers routed from then on follow routing v1; a transfer keeps the decision it was routed with, but its failovers follow the new mode (the stored list in `v1` and `shadow`, a new ranking in `active`). Each transfer's `routing_mode` shows the mode it was routed in.
- `shadow` is the way to watch the engine v2 again without letting it act: routing v1 decides, and `transfer.route` lines with `shadow_diff: true` show where the engine v2 would differ (panel "Orchestrator: shadow differences by first route" in `money-out.json`).
- Drains apply in every mode. Breakers are the same in every mode.

## 3d. A client's routing policy (an ad-hoc pin)

**When a client asks for its payouts to go a certain way** ("payments uses only bank A for BIFAST until the end of the year"), add a policy (orchestrator O4.1, T§7). Every policy has an expiry, an actor and a reason, and is never deleted: it's retired.

```bash
docker compose run --rm money-out-middleware policy add --client payments --kind pin --mode hard \
  --bank-middlewares bank-middleware-a --rails BIFAST --valid-until 2026-12-31 \
  --by <your name> --reason "<why, 10-500 characters>"
docker compose run --rm money-out-middleware policy list [--client payments] [--all] [--json]
docker compose run --rm money-out-middleware policy retire <policy_id> --by <your name> --reason "<why, 10-500 characters>"
```

**What a policy says:**
- `--kind`: `pin` (only these routes), `prefer` (these first) or `exclude` (never these). `exclude` beats `pin`, which beats `prefer`.
- `--mode`, a pin's: `hard` never uses another route; `soft` uses others only when every pinned route is down.
- `--on-unavailable`, a hard pin's, for when every pinned route is down: `defer` (the default: wait up to the class deadline, then fail and void) or `fail` (fail now).
- `--bank-middlewares`, `--rails`: comma separated; leave one out for any. Both must name routes `routing.yaml` has.
- `--valid-until` is required: a date (`2026-12-31` means through that WIB day) or an RFC 3339 time, at most `MOM_POLICY_MAX_DAYS` (90) days away. `--valid-from` (RFC 3339) schedules it; the default is now.
- `--beneficiary-bank`, `--service-class`, `--amount-min`, `--amount-max` (minor units, inclusive) narrow which transfers it applies to.

**Refused, with exit code 2** (and `transfer.policy_change` denied): a missing or short reason (`reason_required`); a bad value, an unknown route or an expiry in the past or too far ahead (`invalid_input`); a pin that **conflicts** with a live pin of the same client, whose dates and scope overlap but whose routes, mode or `--on-unavailable` differ (`conflict`; the message names the policy to retire first). Prefers and excludes add up and never conflict.

**What happens next:**
- The change is journaled as `PolicyChanged` (stream `policy`, with who and the reason text) and logged as `transfer.policy_change` (with `actor`, never the reason text).
- Every MOM instance picks it up within about a second (`NOTIFY policy_changed`; at worst `MOM_POLICY_RELOAD`).
- Routing applies it from the next transfer routed (`MOM_ROUTING_MODE=active` only; `v1` and `shadow` route as before, and `shadow` shows the policy in `routing_shadow`). A policy never overrides the safety filters: a pinned rail out of its window, a drained route or a route whose breaker is open is still not used.
- The transfer's `routing` names the policies: a route a policy dropped has rule `client_policy`, reason `excluded`, `not_pinned` or `soft_pinned_elsewhere` and the `policies` ids; a route a pin or prefer favoured has them on its score. `transfer.route` and `transfer.reroute` carry `policies`.
- **A hard pin with none of its routes usable** (orchestrator O4.3):
  - `--on-unavailable defer` (the default): when a pinned route is only unusable for now (drained, in maintenance, out of its window, behind an open breaker), the transfer **waits** in `ROUTED` (`transfer.defer` `pin_unavailable`, journaled `TransferDeferred`). MOM looks again every `MOM_DEFER_RECHECK` (30 s); when a pinned route is back it's dispatched there (`transfer.reroute` `cause` `deferral_ended`). At the transfer's `sla_deadline` (the class's `deadline` after it was received: 15 min for `instant`) it fails `RAIL_UNAVAILABLE` (`CUTOFF` if a window was the cause) and the core voids the debit, so the money is back with the user. It never goes through another bank.
  - `--on-unavailable fail`, or pinned routes that can never take the transfer (their rails don't take its amount or class): it fails at once (`transfer.route` `policy_unsatisfiable`).
  - Alert `money-out-pin-unavailable` (ticket, per client) fires on both. Either wait for the bank, or, with the client's agreement, retire the pin: waiting transfers then take the best route at their next look.
- To see what a policy does before a transfer meets it, add `"client_id"` to the transfer in `POST /routing/simulate` (§3b; `--replay` has no client, so it applies none).

**A one-off hint instead of a policy** (orchestrator O4.4): a client that only wants to nudge one payout can send `routing_hint: {prefer_bank_middleware: ...}` on it, once it's listed in payout-adapter's `PAYOUT_ROUTE_HINT_CLIENTS` (restart payout-adapter to change it). A hint is soft: it never overrides a drain, a breaker or the client's own policies. `GET /transfers/{id}` shows it as `routing_hint`, and the decision's scores show reason `hint`. Simulate it with `"routing_hint": {"prefer_bank_middleware": ...}` on the transfer. Anything that must hold is a policy (above).

## 3e. A degraded or quarantined route

`GET /routes/health` shows each route's `state` and `state_reason`. In `MOM_ROUTING_MODE=active`, routing's `health_gate` sends new transfers to a healthy route while one remains, so a `degraded` route gets traffic only when every candidate is degraded or worse (orchestrator O5.1).

- **`high_latency`, `low_success`, `high_unknown`**: the route's own numbers over `health.window`. It comes back by itself once they recover (with `recover_margin`); nothing to do but find out why the bank is slow or failing. Since it gets no traffic while degraded, its window empties: after a full `health.window` degraded with fewer than `health.min_calls` calls it goes back to `healthy` (`no_recent_calls`, orchestrator O6.2) on the recovery ramp, and its new calls judge it again. A bank still slow then goes back to `degraded` within a window or two.
- **`bank_degraded`, `bank_down`**: the route has too few calls of its own, and another route of the same bank middleware is degraded or has its breaker open. It follows that route back (`bank_recovered`).
- **`late_event`** (error level, after a `money-out-late-event` alert): a bank reported money moved on an attempt MOM had given up on. The route stays degraded for `health.late_event_quarantine` (30 min) and then is judged on its numbers again (`quarantine_ended`). Handle the transfer first (§2). To keep the route out for longer, drain it (§3a); to put it back sooner there's no command: the quarantine is meant to outlast the investigation.

## 3f. A transfer past its deadline

`transfer.sla` (panel "time budget" in `money-out.json`, orchestrator O5.2) says what MOM did when a transfer ran out of time:

- **`deadline_passed_open`**: an attempt was open at the deadline. MOM doesn't fail it, because the bank may be paying; it keeps inquiring, and the bank's answer finishes it (or, after `MOM_INQUIRY_FOR`, it's parked for review, §2). Nothing to do unless many pile up on one bank middleware: then look at that bank (§3e, §3a).
- **`deadline_failed`** and **`no_time`**: the transfer failed (or didn't retry) rather than finish late; the core voided the debit, so the user has the money back. A burst on one route means its time to final has grown past the class's `deadline`.

## 3g. A bank middleware without room for calls

`transfer.bulkhead` (panel "bulkheads" in `money-out.json`, orchestrator O5.3) says a bank middleware had as many calls in flight as its `routing.yaml` `limits.concurrency` allows (`pool_full`, else 16), or spent its `limits.rate_per_s` (`rate_limited`). Its transfers wait for a free place, or go to their next route when waiting would make them late; transfers to the other banks aren't held. The event that ends it (`pool_available`) says how many calls were held back (`waited`) and for how long.

- **Now and then, short**: a burst. Nothing to do.
- **Often, or long**: the bank answers slowly (check `GET /routes/health`, §3e) or the limit is too low for the traffic. Raise `limits.concurrency` or `limits.rate_per_s` only if the bank allows it (a bank's rate limit is usually contractual); the file is reloaded within `MOM_ROUTING_RELOAD`. To move traffic off a slow bank now, drain its routes (§3a).
- **Calls `timeout` after `limits.timeout`**: they're `UNKNOWN` and inquired, never re-sent. If the bank's normal answers take longer than the limit, raise it (it must stay below `MOM_STALE_DISPATCH`).

## 3h. A transfer waiting for a window

A transfer of a deferrable class (`standard`, `high_value` in the shipped `routing.yaml`) that arrives after its rails' cut-off, or while its banks are in declared maintenance, waits in `ROUTED` instead of failing (orchestrator O5.5). `transfer.defer` `window_closed` says when its first route opens (`opens_at`); panel "deferrals" in `money-out.json` shows them by `waiting_for`. They don't page: `money-out-pin-unavailable` leaves them out.

- **It goes out by itself** when the window opens (`transfer.reroute` `deferral_ended`), or fails `CUTOFF` at its `sla_deadline` (`transfer.defer` `deadline`) and the core voids the debit.
- **To send it sooner** over another route, there's nothing to force: a route is closed on purpose. If a window in `routing.yaml` is wrong, fix the file (reloaded within `MOM_ROUTING_RELOAD`); the next recheck (`MOM_DEFER_RECHECK`) uses it.
- **To stop waiting** for a class, set `deferrable: false` for it: new transfers fail at once; transfers already waiting fail at their next recheck.

## 3i. A route quota used up

`transfer.quota` (panel "route quotas used up" in `money-out.json`, orchestrator O5.6) says a route's daily `quota` in `routing.yaml` (`bank_middlewares[].quota`: `daily_amount` and/or `daily_count`, per WIB business date) can't take another transfer. It's logged once per route and date by each instance's router (`step` `route`) and dispatcher (`step` `claim`). Its transfers go to their other routes; nothing fails unless no other route can take them (then `RAIL_UNAVAILABLE`, or a hard pin to it waits: §3d). `GET /routes/health` shows each route's `usage.today` against its `quota`.

- **Expected near the end of a busy day**: the quota is the prefunded money at that bank. Nothing to do; the route comes back at midnight WIB, or as attempts that never reached the bank give their usage back.
- **The bank account was topped up**: raise the route's `quota` in `routing.yaml` (reloaded within `MOM_ROUTING_RELOAD`); the next transfers use it.
- **Too early in the day**: check that the quota matches the account's balance, and whether one client's volume moved there (`transfer.route` by `bank_middleware`).

## 3j. Traffic spread over routes

The engine v2 spreads transfers on purpose (orchestrator O5.6, `routing.yaml` `distribution`): no route keeps more than about `max_share` (70 % shipped) of a class's transfers while another healthy route exists; `exploration` (2 %) sends a few to healthy routes that aren't first, so their numbers stay fresh; a route back from degraded or down gets 5 %, 25 %, then 50 % of its transfers, a step per health window (`recovery_ramp`), before all of them. `transfer.route` carries `distribution` (`max_share`, `exploration`, `recovery_ramp`) on the transfers it moved; panel "share of each class's transfers by first route" in `money-out.json` shows the shares against `max_share`.

- **A more expensive or slower route gets some traffic**: that's the point (the second-best route stays warm and measured). To change it, edit `distribution`; removing the section turns it off.
- **A route far over `max_share` for long**: no other healthy route can take that class (check `GET /routes/health`).
- **A client must always get one route**: give it a pin or prefer (§3d); the distribution never moves a transfer a client policy or a routing hint applies to.

## 3k. An SLA burn, or a class down to one route

**`money-out-sla-burn` (page)**: a service class's transfers are reaching `SUCCEEDED` or `FAILED` later than its `target_p95` in `routing.yaml` (`sla_met` false on `transfer.state_change`) for over 70 % of them, both over the last hour and the last 5 minutes, with at least 10 in the hour (orchestrator O6.1). That spends a 28-day error budget (5 % late) in two days. One alert per class.

1. **Which routes is the class on?** `GET /routes/health` lists, per class, the routes open now and those not down (`classes`), and every route's `state`:
   ```bash
   curl -s -H "Authorization: Bearer $TOK" http://127.0.0.1:8085/routes/health | jq '.classes[], (.routes[] | select(.state != "healthy"))'
   curl -s -H "Authorization: Bearer $TOK" "http://127.0.0.1:8085/sla?class=instant" | jq
   ```
2. **A degraded or down route** (§3e): routing already avoids it while another route remains. If transfers still went there before it degraded, they're slow on that bank: their inquiries finish them, nothing to force. Drain it if the bank confirms an incident (§3a).
3. **Every route of the class slow**: look for a common cause on the dashboard's "Orchestrator" row: bulkheads full (§3g), MOM's own jobs behind (dispatcher, inquiries), or a closed window (§3h).
4. **Transfers parked or failing at the deadline**: §3f.

**`money-out-single-route` (ticket)**: a class in its hours has only one route not `down` of two or more open (`single_route`), or none (`no_route`), on `transfer.class_routes`; the others' breakers are open, they're drained, or in maintenance. Transfers still go out on the one left, but the class's SLA now rests on that bank (T§3.3). `GET /routes/health` `classes` shows which. Undrain a route drained by mistake (§3a), or follow the bank's incident; INTRABANK doesn't count (it carries only its own bank's customers). It clears when two routes are up again, or the class's hours end.

**`money-out-route-degraded` (ticket)**: a route has been `degraded` for over 15 minutes: §3e.

## 4. Other alerts and stuck work

| Alert / sign | Look at | Usually |
| :--- | :--- | :--- |
| `money-out-late-event` | `transfer.late_event`; the transfer (`late_event`) | A possible double payment: §2 |
| `money-out-core-mismatch` | `payout.result_applied` and `transfer.core_ack` errors | **`void_refused`:** the core refused to void a failed payout's debit, e.g. someone voided it by hand. The payout stays `RELEASING` and its money in `payout_clearing`; reconcile it with finance. **`conflicting_result`:** MOM sent two different results (it never should); nothing was applied. **`mismatch`:** an ack for the wrong entry; `core_ack` stays `pending`. |
| `money-out-recon-mismatch` | `GET /reconciliation/{date}` | §1 |
| `money-out-in-flight` (ticket) | `payout.in_flight` errors: `transfer_id` is the oldest, `count` and `amount` the total per currency; then `GET /transfers/{id}` at MOM | Users' money held longer than `PAYOUT_IN_FLIGHT_MAX_AGE` (2h). **`NEEDS_MANUAL_REVIEW` at MOM:** resolve it (§2). **Still being inquired:** the bank hasn't answered; ask it. **Payout `DEBITING` or `RELEASING`:** the rows below. **MOM `SUCCEEDED`/`FAILED` with `core_ack = pending`:** the adapter isn't applying results (row below). Clears within 5 minutes once none are too old. |
| A payout stuck `DEBITING` | `GET /internal/v1/payouts/{id}` (payout-adapter, `:8087`), `payout.request` failures | ledger-api down or answering `202`/`409`. The resume job retries with the same key; `core_rejected` (error) means the adapter's token or grant is wrong. |
| A payout stuck `RELEASING` | `payout.result_applied` failures | The void isn't settled yet (ledger-api down: retried by `payout_release_resume`), or `void_refused` (above). |
| `core_ack = pending` for long | payout-adapter's results consumer (`payout_results_poll`) | The adapter is down or behind. When it catches up, each result's ack follows, and redelivered results are deduplicated. |
| New commands aren't received after every MOM instance was killed (not stopped) | Kafka's group `money-out-middleware`: `PreparingRebalance` | Wait. The killed consumers stay in the group until their 45 s session timeout (longer if Kafka restarted too), and nothing is consumed until then. The commands wait in Kafka and are delayed, not lost. |
| `outbox.lag` warn | MOM's or payout-adapter's relay (`outbox.publish`) | Kafka is down. Committed changes wait in the outbox and are published once it's back. |

## 5. Reading `/routes/health` and `/sla`

The two ops reads behind most of the orchestrator's alerts (ARCHITECTURE §5). Both need a client from `MOM_CLIENTS`, and both only read.

**`GET /routes/health`**: each MOM instance's view of every route, refreshed every `MOM_HEALTH_INTERVAL` (`refreshed_at`; `window` is `health.window`).

```bash
curl -s -H "Authorization: Bearer $TOK" http://127.0.0.1:8085/routes/health | jq '.refreshed_at, .classes'
curl -s -H "Authorization: Bearer $TOK" http://127.0.0.1:8085/routes/health \
  | jq -r '.routes[] | [.bank_middleware, .rail, .state, .state_reason, .breaker, .window.calls, .window.success_rate, .window.final_p95_ms] | @tsv'
```

| Field | Means |
| :--- | :--- |
| `routes[].state`, `state_reason`, `state_since` | `healthy`, `degraded` or `down`, and why (the `transfer.route_health` reasons: §3e). Routing in `active` mode keeps transfers on the best state while one remains |
| `routes[].breaker`, `drained` | The stored breaker (§3) and an operator's drain (§3a). A breaker `OPEN` past its cooldown shows the route `healthy` (`breaker_closed`): the next call is its probe |
| `routes[].window`, `day` | Calls, `success_rate`, `unknown_rate`, p50 and p95 to the first answer and to final, over `health.window` and over today. Under `health.min_calls` calls a route isn't judged on its own numbers |
| `routes[].usage`, `pricing`, `quota` | Today's and this month's attempts and amount, the route's fee schedule, its daily cap (§3i) |
| `classes[]` | Per service class: the routes `open` now (rails, windows, enabled) and those `up` (not `down`), and `status` (`ok`, `single_route`, `no_route`: §3k). INTRABANK doesn't count |

`window` is the last `health.window` (5 min shipped), so just after a fault a route's numbers still count its minutes.

**`GET /sla?from=&to=&class=`**: SLI-1 to SLI-5 for the transfers received in `[from, to)` (RFC 3339 or a date; default the last 24 h, at most 31 days), per class, computed from the transfers table: `transfers` counts every one, the final-time and success SLIs only those already final (`terminal`).

```bash
curl -s -H "Authorization: Bearer $TOK" "http://127.0.0.1:8085/sla?from=$(date -u -d '-1 hour' +%FT%TZ)&to=$(date -u +%FT%TZ)" \
  | jq '.classes[] | {service_class, transfers, terminal, attainment, final_p95_ms, success_ratio, ambiguity_ratio, cost_efficiency, single_bank_middleware}'
```

| Field | SLI | Target (ARCHITECTURE §5.5) |
| :--- | :--- | :--- |
| `decision_p50_ms`, `decision_p99_ms` | SLI-1: received to the first dispatch | p99 < 2 s |
| `attainment` (`met` / `with_target`), `final_p50/p95/p99_ms` | SLI-2: final within the target the transfer was received with | `instant` 95 %, `high_value` 95 % |
| `success_ratio` | SLI-3: `SUCCEEDED` over terminal, beneficiary refusals left out | ≥ 99.5 % |
| `ambiguity_ratio` (`reviewed` / `transfers`) | SLI-4: parked in `NEEDS_MANUAL_REVIEW` | < 0.1 % |
| `cost_efficiency`, `avg_cost` | SLI-5: cost paid over the cheapest kept route's expected cost | reported |
| `routes`, `single_bank_middleware` | Which routes the class used; its one bank when it used only one (TRD §3.3) | – |

A class whose rails are all closed (for example `high_value` outside SKNBI and RTGS hours) fails `CUTOFF`: its `success_ratio` is then 0 while `attainment` stays 1, because failing at once is final within the target. Read the two together. The O6.2 SLA report (`2026-12-13 Orchestrator SLA Report.md`) shows both for every fault it ran.
