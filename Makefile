.PHONY: images images-multiarch up down reset migrate migrate-version superadmin rebuild-projections logs logs-ledger logs-worker kafka-topics load load-up load-credits load-iam load-money-out chaos check-alerts test test-web test-integration vet smoke smoke-ledger smoke-fraud smoke-console smoke-iam demo-story logs-fraud psql up-money-out logs-money-out logs-payout test-money-out-e2e rename-volumes lint-openapi k8s-lint k8s-smoke k8s-leader-once k8s-test-integration k8s-e2e-money-out k8s-secrets-check k8s-observability-check k8s-zones-check k8s-negative k8s-tenant-confined k8s-admission k8s-ambient k8s-authz k8s-egress k8s-restore-drill k8s-upgrade-drill k8s-chaos k8s-up k8s-down k8s-argo-up k8s-argo-check k8s-argo-down tf-check

up: ## build and start everything, then load any new alert rules into Grafana
	docker compose up -d --build
	./scripts/grafana-reload.sh

down:
	docker compose down

rename-volumes: ## one-time copy of the old auth-api_* volumes into fintech-ledger_* (stop both stacks first; see the Operations Guide)
	./scripts/rename-volumes.sh auth-api fintech-ledger

reset: ## drop all volumes (the next `up` migrates an empty database)
	docker compose down -v

migrate: ## apply pending migrations (`up` does this too); rebuilds the migrations image first, since migrations/ is baked into it
	docker compose build migrate && docker compose run --rm migrate-baseline && docker compose run --rm migrate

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

k8s-chaos: ## K5.5: the chaos drills on the kind cluster, one after another (FAULTS, default redis kafka postgres worker drain; RUNTIME=k8s make chaos FAULT=... for one). It kills pods and drains a node: a throwaway cluster only
	@rc=0; for f in $${FAULTS:-redis kafka postgres worker drain}; do RUNTIME=k8s FAULT=$$f ./scripts/chaos/run.sh || rc=1; done; exit $$rc

load-credits: ## k6 credits at RATE/s for DURATION; prints the max outbox lag (needs make up)
	./scripts/load/outbox-lag.sh 60 & docker compose --profile load run --rm k6 run /scripts/ledger-credits.js; wait

check-alerts: ## ledger and money-out alert rules loaded, dashboard queries run, alerts trip on synthetic lines (needs make up)
	./scripts/check-alerts.sh

# Images (platform plan K1.1). One build at a time: building every service at
# once ran the Mac's Docker VM out of memory. `make images` builds what compose
# runs, for this machine; `make images-multiarch` builds every image for
# PLATFORMS without loading it (PUSH=1 pushes to IMAGE_PREFIX, e.g. a local
# registry: IMAGE_PREFIX=localhost:5001/ PUSH=1). CI publishes with images.yml.
BUILD_SERVICES := iam-api ledger-api ledger-worker ledger-console fraud-engine migrate payout-adapter money-out-middleware bank-middleware-a bank-middleware-b bank-middleware-c bank-middleware-d bank-sim-a
IMAGE_CMDS := iam-api ledger-api ledger-worker fraud-engine payout-adapter money-out-middleware bank-middleware-a bank-middleware-b bank-middleware-c bank-middleware-d bank-simulator
PLATFORMS ?= linux/amd64,linux/arm64
IMAGE_PREFIX ?=
IMAGE_TAG ?= dev
images: ## build every compose image for this machine, one at a time
	@set -e; for s in $(BUILD_SERVICES); do echo "== $$s"; docker compose --profile money-out build $$s; done

images-multiarch: ## build all 13 images for PLATFORMS (default amd64 + arm64), one at a time; PUSH=1 pushes them to IMAGE_PREFIX
	@set -e; out="$(if $(PUSH),--push,--output type=image,push=false)"; \
	for c in $(IMAGE_CMDS); do echo "== $$c"; \
		docker buildx build --platform $(PLATFORMS) --build-arg CMD=$$c -t $(IMAGE_PREFIX)$$c:$(IMAGE_TAG) $$out . ; done; \
	echo "== ledger-console"; docker buildx build --platform $(PLATFORMS) -f Dockerfile.console -t $(IMAGE_PREFIX)ledger-console:$(IMAGE_TAG) $$out . ; \
	echo "== ledger-migrations"; docker buildx build --platform $(PLATFORMS) -f Dockerfile.migrate -t $(IMAGE_PREFIX)ledger-migrations:$(IMAGE_TAG) $$out .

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

k8s-lint: ## Kubernetes manifests: kustomize build + kubeconform -strict of every overlay, kyverno test, compose parity (CI: .github/workflows/k8s-manifests.yml)
	scripts/k8s/lint.sh

tf-check: ## Terraform under platform/terraform: fmt, validate, tflint, trivy config, terraform test with mocks (tools: platform/mise.toml; CI: .github/workflows/terraform.yml)
	scripts/tf/check.sh

k8s-test-integration: ## make test-integration against the kind cluster's Postgres, Kafka and Redis, on 127.0.0.1:15432, 16379, 19094 (scripts/k8s/test-integration.sh)
	scripts/k8s/test-integration.sh

k8s-e2e-money-out: ## money-out's e2e suite on the kind cluster (E2E_STACK=kube; needs make k8s-up APPS_OVERLAY=ci LOAD_IMAGES=1 IMAGE_TAG=ci; scripts/k8s/e2e-money-out.sh)
	scripts/k8s/e2e-money-out.sh

k8s-secrets-check: ## Secrets through External Secrets: store Ready, every ExternalSecret synced, generated keys not in Git's history (scripts/k8s/secrets-check.sh; needs a full clone)
	scripts/k8s/secrets-check.sh

k8s-observability-check: ## Loki, Alloy, Grafana and Prometheus on the kind cluster, the alert rules checked against it (scripts/k8s/observability-check.sh; before the smokes: check-alerts needs a quiet stack)
	scripts/k8s/observability-check.sh

k8s-zones-check: ## Zones on the kind cluster: zone namespaces enforce Pod Security restricted, every pod on its zone's node, a privileged pod refused (scripts/k8s/zones-check.sh, K4.1)
	scripts/k8s/zones-check.sh

k8s-negative: ## Zones' negative tests on the kind cluster: one Job per row of TRD §11.6 must be refused, a control Job must connect, and the Gateway rows (scripts/k8s/negative.sh, K4.3)
	scripts/k8s/negative.sh

k8s-tenant-confined: ## Zone tenants on the kind cluster: each zone's Flux Kustomization runs as its namespace's deployer, which can write nowhere else (scripts/k8s/tenant-confined.sh, K4.4)
	scripts/k8s/tenant-confined.sh

k8s-admission: ## Kyverno on the kind cluster: unsigned, :latest and limit-less pods refused in the app namespaces, a new namespace gets default-deny (scripts/k8s/admission-check.sh, K4.5)
	scripts/k8s/admission-check.sh

k8s-ambient: ## Istio ambient on the kind cluster: every core and money-out pod on HBONE, STRICT mutual TLS refuses plaintext the NetworkPolicies allow, the Gateways Istio's on the dmz node (scripts/k8s/ambient-check.sh, K5.1)
	scripts/k8s/ambient-check.sh

k8s-authz: ## Who may call what on the kind cluster: each call of scripts/k8s/authz.yaml from a pod with the caller's identity, a wrong identity refused by the waypoint (403 RBAC: access denied), no call around it (scripts/k8s/authz-check.sh, K5.2)
	scripts/k8s/authz-check.sh

k8s-egress: ## The way to the banks on the kind cluster: only the dmz node on the partner network, each bank middleware to its own bank through the egress gateway, a wrong identity refused (403), no way around it (scripts/k8s/egress-check.sh, K5.3)
	scripts/k8s/egress-check.sh

k8s-restore-drill: ## Postgres lost and restored from its backups, timed: a base backup and the WAL archive in versitygw, the Cluster deleted, a new one bootstrapped from them, the same data and a clean full reconcile (scripts/k8s/restore-drill.sh, K5.4)
	scripts/k8s/restore-drill.sh

k8s-upgrade-drill: ## upgrades on a cluster built from an older ref: Flux, then CloudNativePG, then (NODE_IMAGE_TO) the node image by a new cluster and a restore, timed (UPGRADE_TO=refs/heads/<branch>, NODE_IMAGE_FROM=, K8S_UP_ARGS=; scripts/k8s/upgrade-drill.sh, K5.6)
	UPGRADE_TO='$(UPGRADE_TO)' NODE_IMAGE_FROM='$(NODE_IMAGE_FROM)' NODE_IMAGE_TO='$(NODE_IMAGE_TO)' K8S_UP_ARGS='$(K8S_UP_ARGS)' scripts/k8s/upgrade-drill.sh

k8s-smoke: ## the five smokes against the kind cluster, then the leader test (make k8s-up, then scripts/k8s/flux-order.sh waits for the app; see spec/k8s/README.md)
	scripts/k8s/smoke.sh

k8s-leader-once: ## one leader per job across 2 replicas, one takeover when it's killed (also run by k8s-smoke)
	scripts/k8s/leader-once.sh

# The local kind cluster as code (plan K2.4): platform/terraform/envs/local =
# kind-cluster + Flux following main. Tools: platform/mise.toml. Then
# `export KUBECONFIG=$$PWD/.local/kubeconfig` (never ~/.kube/config).
#   K8S_FLUX=0     a bare cluster: no Flux, so no operators and no app
#   SYNC_REF=refs/heads/<branch>   Flux follows a pushed branch instead of main
#   APPS_OVERLAY=ci  Flux deploys overlays/ci/core (the images kind-e2e.yml
#                  loaded, tag ci) instead of overlays/local/core
#   LOAD_IMAGES=1  load the images `make images` built (IMAGE_TAG, default main)
#                  and keep their tags (no GHCR digest pins, K3.5)
#   MONEY_OUT=0    without the money-out component and the bank simulators
#                  (K3.6); its database and topics stay
#   STATUS_TOKEN_FILE=<path outside the repo>  a GitHub token: Flux posts each
#                  Kustomization's rollout as a commit status local/<name> (K3.5)
K8S_ENV := platform/terraform/envs/local
K8S_VARS = $(if $(NODE_IMAGE),-var node_image=$(NODE_IMAGE)) $(if $(FLUX_VERSION),-var flux_version=$(FLUX_VERSION)) $(if $(filter 0,$(K8S_FLUX)),-var flux=false) $(if $(SYNC_REF),-var sync_ref=$(SYNC_REF)) $(if $(APPS_OVERLAY),-var apps_overlay=$(APPS_OVERLAY)) $(if $(filter 1,$(LOAD_IMAGES)),-var image_automation=false) $(if $(filter 0,$(MONEY_OUT)),-var money_out=false) $(if $(STATUS_TOKEN_FILE),-var github_status_token_file=$(STATUS_TOKEN_FILE))
k8s-up: ## the local kind cluster and Flux: terraform apply of platform/terraform/envs/local (K8S_FLUX=0, SYNC_REF=, NODE_IMAGE=, FLUX_VERSION=, APPS_OVERLAY=ci, LOAD_IMAGES=1, MONEY_OUT=0, STATUS_TOKEN_FILE=)
	terraform -chdir=$(K8S_ENV) init -input=false -no-color >/dev/null
	scripts/tf/apply.sh $(K8S_ENV) $(K8S_VARS)
	KUBECONFIG=$(CURDIR)/.local/kubeconfig kubectl config use-context kind-ledger >/dev/null
	@if [ "$(LOAD_IMAGES)" = 1 ]; then MONEY_OUT=$(MONEY_OUT) APPS_OVERLAY=$(APPS_OVERLAY) scripts/k8s/kind-load.sh; fi
	@echo "k8s-up: OK. export KUBECONFIG=$(CURDIR)/.local/kubeconfig"

k8s-down: ## destroy the local kind cluster (terraform destroy), then platform/scripts/leftovers.sh must find nothing
	terraform -chdir=$(K8S_ENV) init -input=false -no-color >/dev/null
	scripts/tf/apply.sh $(K8S_ENV) -destroy $(K8S_VARS)
	platform/scripts/leftovers.sh
	@echo "k8s-down: OK (nothing left)"

# The second cluster, with Argo CD instead of Flux (plan K5.7):
# platform/terraform/envs/local-argo, kind cluster ledger-argo, kubeconfig
# .local/kubeconfig-argo. Takes SYNC_REF=, NODE_IMAGE=, APPS_OVERLAY=ci and
# LOAD_IMAGES=1 as k8s-up does; can run beside it. Then make k8s-argo-check,
# and the smokes with KUBECONFIG=$$PWD/.local/kubeconfig-argo
# K8S_CLUSTER=ledger-argo LEADER=0 scripts/k8s/smoke.sh.
K8S_ARGO_ENV := platform/terraform/envs/local-argo
K8S_ARGO_VARS = $(if $(NODE_IMAGE),-var node_image=$(NODE_IMAGE)) $(if $(SYNC_REF),-var sync_ref=$(SYNC_REF)) $(if $(APPS_OVERLAY),-var apps_overlay=$(APPS_OVERLAY)) $(if $(filter 1,$(LOAD_IMAGES)),-var image_automation=false)
k8s-argo-up: ## the second kind cluster, with Argo CD instead of Flux: terraform apply of platform/terraform/envs/local-argo (SYNC_REF=, NODE_IMAGE=, APPS_OVERLAY=ci, LOAD_IMAGES=1; K5.7)
	terraform -chdir=$(K8S_ARGO_ENV) init -input=false -no-color >/dev/null
	scripts/tf/apply.sh $(K8S_ARGO_ENV) $(K8S_ARGO_VARS)
	KUBECONFIG=$(CURDIR)/.local/kubeconfig-argo kubectl config use-context kind-ledger-argo >/dev/null
	@if [ "$(LOAD_IMAGES)" = 1 ]; then K8S_CLUSTER=ledger-argo MONEY_OUT=0 APPS_OVERLAY=$(APPS_OVERLAY) scripts/k8s/kind-load.sh; fi
	@echo "k8s-argo-up: OK. export KUBECONFIG=$(CURDIR)/.local/kubeconfig-argo"

k8s-argo-check: ## Argo CD's cluster: every Application Synced and Healthy, Flux's order kept, the zone tenants confined (scripts/k8s/argo-check.sh, K5.7)
	KUBECONFIG=$(CURDIR)/.local/kubeconfig-argo scripts/k8s/argo-check.sh

k8s-argo-down: ## destroy the Argo CD cluster, then platform/scripts/leftovers.sh must find nothing of it
	terraform -chdir=$(K8S_ARGO_ENV) init -input=false -no-color >/dev/null
	scripts/tf/apply.sh $(K8S_ARGO_ENV) -destroy $(K8S_ARGO_VARS)
	K8S_CLUSTER=ledger-argo platform/scripts/leftovers.sh
	@echo "k8s-argo-down: OK (nothing left)"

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
