# fintech-ledger-playground

![How money moves through fintech-ledger-playground: a top-up and a withdrawal traced from the wallet app through ledger-api, the Postgres journal, the outbox and Kafka, payout-adapter, money-out-middleware and the bank middlewares to the banks, and back](docs/images/system-overview.gif)

<sub>Regenerate with `python3 scripts/diagrams/system_overview.py docs/images/system-overview.gif`.</sub>

A Go/Gin playground for reliable money movement, with structured JSON logs shipped to Loki and Grafana. It has four services:

- **iam-api** (formerly auth-api): registration, login and 6-hour sessions; who can do what (users, groups, roles and an access entry per route), checked on every route of every service by one Redis call; an admin API that changes access with a reason; expiring memberships; and a hash-chained, append-only audit trail verified every 10 minutes.
- **ledger-api:** an immutable, event-sourced, double-entry balance ledger, with idempotent writes, voids and freezes.
- **ledger-worker:** an outbox relay to Kafka, plus the sweeper, the reconciler, partition maintenance and a write-once archiver.
- **fraud-engine:** consumes ledger events from Kafka and freezes accounts on velocity rules.

A web console, **ledger-console**, shows whether money is being handled correctly right now, what went wrong, and how the system recovered.

**Money-out** (bank transfers out of the core) is an optional extension, started with `make up-money-out` (compose profile `money-out`):

- **payout-adapter:** the core's outbound port. It debits the user into `payout_clearing`, sends a `do_transfer` command, and voids the debit if the transfer fails.
- **money-out-middleware (MOM):** an orchestrator that routes each transfer to a bank on measured route health, declared SLAs, cost and the client's policies, keeps one slow bank from holding the others, dispatches with signed requests, inquires about unknown outcomes, and reconciles daily. It has its own database, and reports a per-class SLA (`GET /sla`) with burn-rate alerts.
- **bank-middleware-a … d:** one per bank, each translating MOM's bank-agnostic interface to its bank's API; **bank-sim-a … d** simulate the four banks locally.

Its design, configuration and runbook are in [`spec/money-out/`](spec/money-out/), starting with [ARCHITECTURE.md](spec/money-out/ARCHITECTURE.md).

The design is in [`spec/`](spec/): the BRD, the TRD and the development plan.

I've documented the architecture and key takeaways behind fintech-ledger-playground in a companion blog series. Read it here:

Part 1 - https://dydanz.github.io/blog/ledger-money-doesnt-retry<br>
Part 2 - https://dydanz.github.io/blog/ledger-double-entry-journal<br>
Part 3 - https://dydanz.github.io/blog/ledger-event-sourcing<br>
Part 4 - https://dydanz.github.io/blog/ledger-idempotency-concurrency<br>
Part 5 - https://dydanz.github.io/blog/ledger-sync-async-outbox<br>
Part 6 - https://dydanz.github.io/blog/ledger-when-things-break<br>
Part 7 - https://dydanz.github.io/blog/ledger-payouts-hold<br>
Part 8 - https://dydanz.github.io/blog/ledger-four-banks-dialects<br>
Part 9 - https://dydanz.github.io/blog/ledger-unknown-is-an-answer<br>
Part 10 - https://dydanz.github.io/blog/ledger-routing-measure-shadow-act<br>
Part 11 - https://dydanz.github.io/blog/ledger-sla-report<br>

## Quick start

```bash
cp .env.example .env      # optional: override the dev passwords
make up                   # build and start everything (docker compose)
make smoke                # auth: register -> login -> profile -> logout -> 401
make smoke-ledger         # ledger: open -> credit -> debit -> NSF -> replay -> freeze
make smoke-console        # the console's API end to end, IAM changes through the console included
```

Then open the console:

1. Register at http://localhost:8090/register (any email; nothing is sent).
2. For the **Monitor**, **Transactions** and **Accounts** screens, make yourself the super admin: `make superadmin EMAIL=you@example.com` (the first one only; it registers the email if it's new, with a password typed at the prompt). Then sign in again. Other ops users: add them to `operations` under **Access → Users** ([Operations Guide §6.1](<spec/2026-11-10 Operations Guide.md#61-first-use>)).
3. **My account** opens a demo account and moves money. More than 3 top-ups in 5 minutes and the fraud engine freezes it.

| Service | URL |
| :--- | :--- |
| iam-api | http://localhost:8080 |
| ledger-api | http://localhost:8081 (127.0.0.1 only) |
| Web console | http://localhost:8090 (127.0.0.1 only): Monitor, Transactions, Accounts (`operations` group or super admin), My account, and the Access screens (users, groups, roles, audit log, catalog: `auditors` read, `iam-admins` change). See the [Operations Guide §6](<spec/2026-11-10 Operations Guide.md#6-web-console>) |
| Grafana | http://localhost:3000 (admin / admin): dashboards **iam-api overview**, **IAM overview** and **ledger overview** |

## Watch the system recover

On a throwaway stack (stop the default one first with `make down`: they use the same ports), with the Monitor open in your browser:

```bash
export COMPOSE_PROJECT_NAME=chaos
make load-up                           # fraud thresholds out of the way
make superadmin EMAIL=you@example.com  # the password is typed at the prompt
make chaos FAULT=postgres              # or kafka, redis, worker
```

The Monitor shows the incident and, once it's over, what was refused and what the recovery job completed. (In a Postgres drill, the ops screens can't load until the database is back; see [#67](https://github.com/dydanz/fintech-ledger-playground/issues/67).) The drill's `chaos-results/<run>-<fault>/report.txt` checks the same thing from the client's side. The screenshots in [`examples/console/`](examples/console/) come from these drills, and the [Operations Guide §6.6](<spec/2026-11-10 Operations Guide.md#66-watching-a-chaos-drill>) walks through them. `make down` (with the same `COMPOSE_PROJECT_NAME`) stops it.

## How it fits together

```
client ──► iam-api ───► Redis (sessions, access sets) + Postgres (groups, roles, audit chain)
service ─► ledger-api ─► Postgres: events + journal + outbox, in one transaction
                          │
           ledger-worker ─┴─► Kafka ledger.events.v1 ──► fraud-engine ──► freeze via ledger-api

browser ─► ledger-console ─► iam-api, ledger-api (reads), Loki (what happened)
```

- **Postgres is the authority.** Redis caches sessions and idempotent responses, and Kafka is a feed filled from the transactional outbox (at-least-once; consumers deduplicate on `event_id`).
- **Correctness is checked continuously.** The reconciler compares balances, sequences, double entries and projections with the journal and events.

## Common commands

| Command | What it does |
| :--- | :--- |
| `make up` / `make down` / `make reset` | Start; stop; drop all volumes |
| `make logs-ledger` / `logs-worker` / `logs-fraud` | Follow one service's logs |
| `make psql` · `make kafka-topics` | Postgres shell · describe the Kafka topic |
| `make vet test` | Unit tests |
| `make test-web` | Web console typecheck and tests (in a Node container) |
| `make superadmin EMAIL=you@example.com` | The first super admin, who passes every route (`BY=`, `REASON=` optional): registers the email if new, with a password typed at the prompt, never a flag. Refused once a super admin exists |
| `make demo-story EMAIL=you@example.com` | Walk one registered user through a top-up, purchases, a refund and a chargeback, explaining each step and checking the books (writes real transactions; local stack only) |
| `make test-integration` | Integration tests (start `postgres kafka kafka-init archive-store` first) |
| `make smoke-fraud` · `make smoke-iam` · `make check-alerts` | Fraud end to end · the IAM admin API end to end · Grafana alert rules |
| `make load PROFILE=quick` | Load test, about 2 min (after `make load-up`) |
| `make chaos FAULT=redis\|kafka\|postgres\|worker` | Fault drill; use a throwaway `COMPOSE_PROJECT_NAME` |
| `make up-money-out` · `make logs-money-out` / `logs-payout` | Start the stack with money-out · follow MOM's or payout-adapter's logs |
| `make test-money-out-e2e` | Money-out's end-to-end suite (P§5's 16 scenarios) in its own compose project, torn down after |
| `make images` · `make images-multiarch` | Build the compose images one at a time · all 13 images for amd64 and arm64 |
| `make k8s-lint` | Check the Kubernetes manifests: kustomize build + kubeconform, Kyverno policy tests, compose parity ([spec/k8s](spec/k8s/README.md)) |
| `make k8s-up` · `make k8s-smoke` · `make k8s-down` | The local kind cluster and Flux from Terraform (`platform/terraform/envs/local`), the smokes against the core stack on it, and teardown with a leftovers check ([spec/k8s](spec/k8s/README.md#the-local-cluster)) |
| `make tf-check` | Check the Terraform under `platform/terraform`: fmt, validate, tflint, trivy config, `terraform test` with mocks ([platform/](platform/README.md)) |

## Published images

On every merge to `main`, `images.yml` publishes the 13 images to `ghcr.io/dydanz/<image>` (for example `ghcr.io/dydanz/ledger-api`) for `linux/amd64` and `linux/arm64`. Each is tagged `main-<sha7>-<unix time>`, `sha-<sha7>` and `main`. Each one carries an SBOM and provenance, is scanned by trivy (a critical finding with a fix stops it), and is then signed with cosign keyless. To check one:

```bash
cosign verify ghcr.io/dydanz/ledger-api:main \
  --certificate-identity https://github.com/dydanz/fintech-ledger-playground/.github/workflows/images.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Documentation

| Topic | Document |
| :--- | :--- |
| IAM: routes, sessions, the guard, the admin API, the audit trail, config | [IAM API Reference](<spec/2026-12-05 IAM API Reference.md>) |
| Ledger routes, idempotency, ledger config | [Ledger API Reference](<spec/2026-11-10 Ledger API Reference.md>) |
| Services, worker jobs, logging, migrations, tests | [Operations Guide](<spec/2026-11-10 Operations Guide.md>) |
| Design and requirements | [TRD](<spec/2026-11-06 TRD - Immutable Ledger & Event-Sourced Balance System.md>), [BRD](<spec/2026-11-06 BRD - Immutable Ledger & Event-Sourced Balance System.md>), [Development Plan](<spec/2026-11-06 Development Plan - Immutable Ledger & Event-Sourced Balance System.md>) |
| Load test results (§13.4) | [Load Test Results](<spec/2026-11-08 Load Test Results - Immutable Ledger.md>) |
| Chaos drills and findings (§13.5) | [Chaos Runbook](<spec/2026-11-09 Chaos Runbook - Immutable Ledger.md>) |
| Money-out: architecture, configuration, runbook, TRD, APIs | [`spec/money-out/`](spec/money-out/): [Architecture](spec/money-out/ARCHITECTURE.md), [Configuration](spec/money-out/CONFIGURATION.md), [Runbook](spec/money-out/RUNBOOK.md), [TRD](<spec/money-out/2026-11-25 TRD - Money-Out Bank Transfer.md>), [OpenAPI](spec/money-out/openapi/) |
| Money-out orchestrator: routing, SLA, cost, resiliency | [Orchestrator TRD](<spec/money-out/2026-12-10 TRD - MOM Orchestrator.md>), [O1 baseline](<spec/money-out/2026-12-10 Orchestrator Baseline.md>), [O6 SLA report](<spec/money-out/2026-12-13 Orchestrator SLA Report.md>); `make load-money-out` reruns the load scenarios |
| Platform (proposed): Kubernetes, IaC, GitOps, network zones, CI/CD; local on kind, ready for GKE/EKS | [Platform TRD](<spec/2026-12-13 TRD - Platform, IaC & GitOps.md>), [Development Plan](<spec/2026-12-15 Development Plan - Platform, IaC & GitOps.md>), [Kubernetes manifests](spec/k8s/README.md), [platform/](platform/README.md) |
| Example passing runs | [`examples/`](examples/) |

## Layout

```
cmd/                 every service's entrypoint (money-out's included)
internal/ledger/     domain: money, events, state machines (no I/O)
internal/service/    auth, profile and ledger business logic
internal/repository/ PostgreSQL (pgx)
internal/api/        router, middleware, handlers
internal/outbox/     outbox envelope, relay, NOTIFY
internal/kafka/      franz-go producer and consumer
internal/fraud/      velocity rules
internal/worker/     leader election for ledger-worker jobs
internal/archive/    Parquet export to write-once S3
internal/payout/     payout-adapter (money-out)
internal/moneyout/   money-out-middleware: routing engine, route health, pricing, policies, dispatch, breakers, recon
internal/bankmw/     bank middleware runtime and the four bank adapters
internal/banksim/    the four bank simulators
migrations/          SQL schema (golang-migrate)
deploy/              Loki, Alloy, Grafana provisioning
scripts/             smoke, load (k6) and chaos scripts
examples/            example passing load and chaos runs
```

## Known gaps

- A Redis outage adds about 190 ms to every ledger write (Chaos Runbook §6.2).
- A hung (not dead) ledger-worker leader keeps its jobs (§6.3).
- NFR-1 and NFR-2 (throughput and latency) aren't confirmed on server-class storage yet (Load Test Results §4.2).
- Not built: metrics and trace export (trace ids are logged but not exported), and logout of all sessions.
