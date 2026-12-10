.PHONY: up down reset migrate migrate-version superadmin rebuild-projections logs logs-ledger logs-worker kafka-topics load load-up load-credits load-iam load-money-out chaos check-alerts test test-web test-integration vet smoke smoke-ledger smoke-fraud smoke-console smoke-iam demo-story logs-fraud psql up-money-out logs-money-out logs-payout test-money-out-e2e rename-volumes lint-openapi

up: ## build and start everything, then load any new alert rules into Grafana
	docker compose up -d --build
	./scripts/grafana-reload.sh

down:
	docker compose down

rename-volumes: ## one-time copy of the old auth-api_* volumes into fintech-ledger_* (stop both stacks first; see the Operations Guide)
	./scripts/rename-volumes.sh auth-api fintech-ledger

reset: ## drop all volumes (the next `up` migrates an empty database)
	docker compose down -v

migrate: ## apply pending migrations (`up` does this too)
	docker compose run --rm migrate-baseline && docker compose run --rm migrate

# Dry run by default; review the ledger.rebuild lines, then ARGS=--apply.
# Scope to one account with ARGS="--account <id>". Exit 3: a dry run found differences.
rebuild-projections: ## recompute projections from events + journal (TRD §7.6)
	docker compose run --rm --no-deps ledger-worker rebuild-projections $(ARGS)

superadmin: ## the first super admin (every route): make superadmin EMAIL=you@example.com [BY=name] [REASON=why]. Registers the email if new, with a password typed at the prompt; BY defaults to $$USER
	@test -n '$(EMAIL)' || { echo 'usage: make superadmin EMAIL=you@example.com [BY=name] [REASON=why]'; exit 2; }
	docker compose run --rm -it iam-api bootstrap-superadmin --email '$(EMAIL)' --by '$(or $(BY),$(USER))' --reason '$(or $(REASON),first super admin for testing by hand)'

up-money-out: ## the stack plus money-out (profile money-out: MOM's database, topics and service, the bank middlewares and simulators, and payout-adapter)
	docker compose --profile money-out up -d --build

logs-money-out:
	docker compose logs -f money-out-middleware

logs-payout:
	docker compose logs -f payout-adapter

test-money-out-e2e: ## money-out's e2e suite (P§5's 16 scenarios) in its own compose project, torn down after (E2E_KEEP=1 keeps it)
	./scripts/money-out-e2e.sh

migrate-version: ## the schema version recorded by golang-migrate
	docker compose run --rm migrate version

logs:
	docker compose logs -f iam-api

logs-ledger:
	docker compose logs -f ledger-api

logs-worker:
	docker compose logs -f ledger-worker

logs-fraud:
	docker compose logs -f fraud-engine

PROFILE ?= full
load: ## TRD §13.4 ledger load (PROFILE=full: 30 min at 300 TPS + 10 hot accounts, then 600 TPS for 5 min; PROFILE=quick: ~2 min). Start with make load-up
	PROFILE=$(PROFILE) ./scripts/load/run.sh

load-up: ## make up for a load run: fraud thresholds out of the way (it measures writes, not freezes) and production-like Postgres memory and WAL settings
	FRAUD_TOPUP_MAX=1000000000 FRAUD_DEBIT_MAX_COUNT=1000000000 FRAUD_DEBIT_LIMITS=IDR:1000000000000000 \
	PG_SHARED_BUFFERS=1GB PG_MAX_WAL_SIZE=8GB PG_CHECKPOINT_TIMEOUT=15min PG_WAL_COMPRESSION=lz4 $(MAKE) up

load-iam: ## IAM M3.4 load check: logins at 50/s and the guarded ledger read at 300/s, pre-IAM code (BASE_REF=b9966d0) against HEAD on throwaway stacks; needs the default ports free. Results in load-results/iam-<run>/
	./scripts/load/iam-check.sh

load-money-out: ## orchestrator O1.5 baseline: payouts at RATE/s (5) for DURATION (10m) per scenario (SCENARIOS: healthy delay-a delay-c 5xx-a) on the running money-out stack (make up-money-out); GET /sla per scenario. Results in load-results/money-out-<run>/report.md
	./scripts/load/money-out-baseline.sh

chaos: ## TRD §13.5 fault drill, FAULT=redis|kafka|postgres|worker. It stops and kills containers: use a throwaway COMPOSE_PROJECT_NAME started with make load-up
	FAULT=$(FAULT) ./scripts/chaos/run.sh

load-credits: ## k6 credits at RATE/s for DURATION; prints the max outbox lag (needs make up)
	./scripts/load/outbox-lag.sh 60 & docker compose --profile load run --rm k6 run /scripts/ledger-credits.js; wait

check-alerts: ## ledger and money-out alert rules loaded, dashboard queries run, alerts trip on synthetic lines (needs make up)
	./scripts/check-alerts.sh

kafka-topics: ## topics, partitions and configs on the local broker
	docker compose exec kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --describe

test:
	go test -race -count=1 ./...

# Needs the compose Postgres (`docker compose up -d postgres`). Each test gets
# its own throwaway database with all migrations applied (internal/testutil/pgtest).
TEST_KAFKA_BROKERS ?= 127.0.0.1:9094
# S3 for the archive tests: "fake" is an in-process stand-in (internal/testutil/s3test),
# so no gateway is needed; TEST_S3_ENDPOINT=127.0.0.1:7070 uses the compose archive-store.
TEST_S3_ENDPOINT ?= fake
TEST_S3_ACCESS_KEY ?= archive-dev
TEST_S3_SECRET_KEY ?= archive_dev_secret
TEST_DATABASE_URL ?= postgres://auth:auth_dev_password@localhost:5432/auth?sslmode=disable
TEST_REDIS_ADDR ?= 127.0.0.1:6379
# Redis ACL users (docker-compose.yml): the tests log in as iam, and the ACL
# test also as guard, ledger and fraud.
TEST_REDIS_USERNAME ?= iam
TEST_REDIS_PASSWORD ?= iam_dev_password
TEST_REDIS_GUARD_PASSWORD ?= guard_dev_password
TEST_REDIS_LEDGER_PASSWORD ?= ledger_dev_password
TEST_REDIS_FRAUD_PASSWORD ?= fraud_dev_password
# Web console: typecheck and unit tests in a Node container (no Node on the host needed).
WEB_NODE ?= node:22-alpine
test-web: ## web console: npm ci, tsc --noEmit and Vitest in $(WEB_NODE)
	docker run --rm --user "$$(id -u):$$(id -g)" -e HOME=/tmp -v "$(CURDIR)/web":/web -w /web $(WEB_NODE) \
		sh -c 'npm ci --ignore-scripts --no-audit --no-fund --loglevel=error && npm run typecheck && npm test'

# Money-out OpenAPI files: Redocly's recommended rules (spec/money-out/openapi/redocly.yaml), read-only mount.
REDOCLY ?= redocly/cli:1.34.5
lint-openapi: ## lint spec/money-out/openapi/ with $(REDOCLY) (CI: .github/workflows/lint-openapi.yml)
	docker run --rm -v "$(CURDIR)/spec/money-out/openapi":/spec:ro -w /spec $(REDOCLY) \
		lint bank-middleware.yaml money-out-middleware.yaml payout-adapter.yaml

test-integration:
	TEST_DATABASE_URL='$(TEST_DATABASE_URL)' TEST_KAFKA_BROKERS='$(TEST_KAFKA_BROKERS)' TEST_S3_ENDPOINT='$(TEST_S3_ENDPOINT)' TEST_S3_ACCESS_KEY='$(TEST_S3_ACCESS_KEY)' TEST_S3_SECRET_KEY='$(TEST_S3_SECRET_KEY)' TEST_REDIS_ADDR='$(TEST_REDIS_ADDR)' TEST_REDIS_USERNAME='$(TEST_REDIS_USERNAME)' TEST_REDIS_PASSWORD='$(TEST_REDIS_PASSWORD)' TEST_REDIS_GUARD_PASSWORD='$(TEST_REDIS_GUARD_PASSWORD)' TEST_REDIS_LEDGER_PASSWORD='$(TEST_REDIS_LEDGER_PASSWORD)' TEST_REDIS_FRAUD_PASSWORD='$(TEST_REDIS_FRAUD_PASSWORD)' go test -race -count=1 -tags integration ./...

vet:
	go vet ./...

smoke:
	./scripts/smoke.sh

smoke-ledger: ## needs api and ledger-api running (make up)
	./scripts/smoke-ledger.sh

smoke-console: ## the web console's API end to end, incl. the fraud freeze, the ops screens and IAM changes through the console (needs make up; bootstraps a super admin on a fresh stack, shared with smoke-iam via .smoke/, or set IAM_ADMIN_EMAIL and IAM_ADMIN_PASSWORD)
	./scripts/smoke-console.sh

demo-story: ## one user's money, step by step: top-up, purchases, a refund and a chargeback, then the books check. make demo-story EMAIL=you@example.com (registered first; writes real transactions)
	python3 scripts/demo/account_story.py --email '$(EMAIL)'

smoke-iam: ## iam-api's admin API end to end: a group with a role, a member who gains and loses access, the audit rows (needs make up; bootstraps a super admin on a fresh stack, shared with smoke-console via .smoke/, or set IAM_ADMIN_EMAIL and IAM_ADMIN_PASSWORD)
	./scripts/smoke-iam.sh

smoke-fraud: ## 4 top-ups freeze an account within 2 s (needs make up)
	./scripts/smoke-fraud.sh

psql:
	docker compose exec postgres psql -U auth -d auth
