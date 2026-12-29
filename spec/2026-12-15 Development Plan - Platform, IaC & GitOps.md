# Platform (IaC, Kubernetes, GitOps) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

| | |
| :--- | :--- |
| **Status** | **Draft for review.** The TRD was merged 2026-12-14 (#191) with its §18 questions open. This plan takes every §18 recommendation (Q1–Q12) as accepted; say so in the review if any should differ (the ones that change the most are listed in [§0](#0-what-this-plan-assumes)). Execution: **native**, with a manual gate (full regression, a summary on the phase issue, your go-ahead) after every phase. |
| **Date** | 2026-12-15 |
| **Spec** | [TRD: Platform, IaC & GitOps](<2026-12-13 TRD - Platform, IaC & GitOps.md>), cited `§n`; [Ledger TRD](<2026-11-06 TRD - Immutable Ledger & Event-Sourced Balance System.md>), cited `L§n`; [Chaos Runbook](<2026-11-09 Chaos Runbook - Immutable Ledger.md>), cited `C§n` |
| **Repo** | `github.com/dydanz/fintech-ledger-playground`, from `main` at `fa20aa6`. **One repository** (your decision, 2026-12-15): the platform code lives under `platform/`, beside the app. |

**Goal:** one `terraform apply` on an Apple Silicon Mac gives a kind cluster that configures itself from Git, runs the whole stack in DMZ, app and data zones with default-deny networking, signed images only and per-service identity, and receives every merged change without a manual step; the same modules and overlays plan cleanly for GKE and EKS on every PR, at no cost (§2).

**Architecture:**
- Terraform owns what is outside the cluster and hands over to Flux once; Flux owns everything inside (§3 P1). No workload is a Terraform resource.
- One repository (§4.2 as amended). `deploy/k8s/` holds the app manifests (Kustomize base, the money-out component, overlays per environment and zone); `platform/` holds Terraform, `platform/clusters/<env>` and the platform add-ons. Workflows are path-filtered so a change to one side only runs the checks that cover it.
- Local image updates need no Git write: Flux Operator's ResourceSet image automation reads the newest GHCR tag in the cluster and sets it, so no bot commits land on `main` and the laptop holds no push credential (Q6 as amended). Cloud environments are promoted by PRs that change `platform/clusters/<env>`.
- CI builds, scans, signs and publishes images, and records desired state in Git. It never holds cluster credentials; the only cluster CI touches is the throwaway kind cluster on its own runner (§13.1).
- Compose stays: it is the inner loop and the existing CI e2e. Kubernetes is a second description of the same stack, kept in step by a parity check (§16 R13).
- No application behaviour, API or log event changes (§2 non-goals). The app-repo changes are build and test tooling only: Dockerfile platform args, a migrations image, a runtime switch in the smoke scripts and the money-out e2e harness.

**Tech stack:** Terraform ≥ 1.7 (`terraform test` with mock providers), providers `tehcyx/kind`, `kreuzwerker/docker`, `hashicorp/kubernetes`, `hashicorp/tls`, `hashicorp/google`, `hashicorp/aws`; kind v0.31 (Kubernetes 1.35); cloud-provider-kind; Flux Operator with a `FluxInstance` (Flux ≥ 2.7); Kustomize; kubeconform; Kyverno and its CLI; CloudNativePG; Strimzi 1.x; External Secrets Operator 2.x; cert-manager; Istio ambient; Grafana, Loki, Alloy (as compose), kube-prometheus-stack; docker buildx, trivy, cosign; tflint; Renovate. Versions as §Appendix B, pinned in `platform/mise.toml`.

Phases K1–K7 are the TRD's §17 phases 1–7 (K for Kubernetes). Phase 0 (decisions, this plan) ends when this plan is merged.
- **One phase = one GitHub issue.**
- **One issue = one or more PRs**, each leaving `main` green.
- **After each phase:** the regression gate of [§2](#2-working-conventions), a summary on the issue, and a stop for your go-ahead.

---

## 0. What this plan assumes

The §18 recommendations, taken as accepted. The ones that shape the work most:

| Q | Assumed | What it changes in this plan |
| :--- | :--- | :--- |
| **Q2** | **Decided 2026-12-15: one repository** (overrides the TRD's recommendation) | Everything under `platform/` in this repo. One PR can change a service, its manifests and the infrastructure together; no second repo to create; Actions minutes stay free (public repo). The two things two repos bought are kept another way: no bot commits on `main` (Q6 below) and path-filtered workflows (no CI loops), and CODEOWNERS on `platform/` for separate ownership if more people join. |
| **Q3** | Flux | Argo CD only as the learning exercise in K5.7. |
| **Q4** | Managed Postgres in the cloud, Kafka and Redis in the cluster | Only K6 (modules `data-gcp` / `data-aws`) and K7. Locally everything runs on operators either way. |
| **Q6** | **Changed with Q2:** Git-less image automation for `local` | K3.5: Flux Operator's `ResourceSetInputProvider` (type `OCIArtifactTag`) watches GHCR and a `ResourceSet` sets the image tags; nothing is written to Git, so no deploy key and no bot commits on `main`. A pin file in `platform/clusters/local/` overrides it for a rollback. Cloud environments: PRs from `images.yml`. |
| **Q7** | Istio ambient | K5.1–K5.3. Cilium stays optional (not planned unless you ask: Hubble's flow view only). |
| **Q8** | One bank-middleware replica | Unchanged until ADR-002's nonce cache is shared. |
| **Q1, Q5, Q9–Q12** | Terraform ≥ 1.7; versitygw on GCP dev; ESO; no Tilt yet; GKE Standard zonal; Jakarta regions | As in the TRD. |

**Things only you can do** (each is asked for when its task starts, never earlier):

| When | What |
| :--- | :--- |
| K1.2 merged | Make the 13 GHCR packages public (Package settings → Change visibility), once. Otherwise every cluster needs a pull secret. GitHub's API can't change package visibility. |
| K3.5 | A fine-grained token limited to commit statuses on this repo (for the "rolled out on local" status); it goes into the local cluster's seed secrets, never into Git. Optional: without it, rollout is still visible in `flux get`. |
| K1.4, K3, K4, K5 gates | Docker VM memory on the Mac (Docker Desktop: Settings → Resources), set once to what K1.4 measures. Keep the Mac awake and on power during gates. |
| K7 | A cloud account, budget alerts, and an explicit go-ahead for each cloud session (it costs money and is not reversible in the billing sense). |

### Changes to the TRD made while planning

These are applied to the TRD in the same docs PR as this plan.

0. **One repository** (Q2, your decision 2026-12-15). §4.2's tree moves under `platform/` in this repo, and Q6 becomes Git-less image automation for `local`, so nothing commits to `main` but people's merged PRs (§4.2, §7.2, §13.3, §13.7, R10).
1. **A migrations image.** Compose runs `migrate/migrate` with `./migrations` bind-mounted; a cluster has no bind mount. K1.1 adds `Dockerfile.migrate`, image `ghcr.io/dydanz/ledger-migrations` (golang-migrate, `migrations/` with `payout/` and `money_out/`, `deploy/migrate/baseline.sh`, `psql`), and compose's `migrate*` services use it too, so both runtimes apply the same artefact. `images.yml` builds 13 images, not 12 (§13.2).
2. **The local secret store is ESO's `kubernetes` provider, not `fake`.** A `fake` store keeps its values in its own manifest, in Git. The dev values from `.env.example` could live there (they are public), but MOM's Ed25519 key and bank A's RSA pair are generated per cluster and must not; patching the store in the cluster would be reverted by Flux. Instead `envs/local` writes one Secret per service into a `local-secrets` namespace (dev values, plus keys from `bank-simulator keygen` run once by a Terraform-owned Job), and the `ClusterSecretStore` reads from there. The `ExternalSecret`s are identical in every environment, as §10 intends (§10, §12.4).
3. **Bank simulators run in the cluster until K5.** From K3.6 they are pods in a `partners` namespace (no Gateway, reachable only from `money-out`). K5.3 moves them onto the Docker `partners` network outside the cluster (§11.5). Done in K5.3: Terraform runs them as containers, and the `partners` namespace is gone.
4. **PR e2e on kind doesn't need published images or a Git fetch of the PR.** `kind-e2e.yml` builds the changed images on the runner, loads them into kind, and pushes the PR's manifests as an OCI artifact (`flux push artifact`) to the cluster's local registry; Flux syncs from that `OCIRepository`. A new overlay `overlays/ci` sets the image-signature rule to `Audit` (PR images are unsigned); the K4.5 negative test proves `Enforce` in `overlays/local` (§13.2).
5. **One smoke script per check, two runtimes.** `scripts/lib/runtime.sh` (`SMOKE_RUNTIME=compose|k8s`) wraps the few compose calls the smokes make (`bootstrap-superadmin`, `psql`, reading the IAM config), and `e2e/moneyout` gets a stack driver (`E2E_STACK=compose|kube`) for its `docker compose run|exec|cp|up` calls. No Kubernetes copies of the scripts (R13).
6. **cloud-provider-kind runs as a container** with load-balancer port mapping, started by the `kind-cluster` module, so no `sudo` on the Mac. If that mode can't publish the Gateways on `localhost` on Docker Desktop, K1.4 falls back to the TRD's `sudo` host process and says so (§5.4, R6).
7. **Grafana provisioning from `deploy/grafana`** goes through a `deploy/grafana/kustomization.yaml` that generates the dashboard and rule ConfigMaps in place: a Kustomize root can't read files above itself, but it can include another kustomization (§14).
8. **Flagger canaries (§13.5) are optional in K5**, behind the Loki-derived error rate; they don't gate the phase.

---

## Global Constraints

- **No application change.** No Go code under `internal/` or `cmd/` changes behaviour, no API, event or config variable is added or renamed. The planned exceptions are build and test tooling: the Dockerfiles, the migrations image, `scripts/lib/runtime.sh`, the e2e stack driver. A task that finds it needs more (for example a probe the services don't answer, or §16 R1 failing) stops and asks.
- **Compose stays green.** Every app-repo PR passes the existing CI (`money-out-e2e.yml`, `lint-openapi.yml`) and, where it touches the Dockerfiles, compose or the scripts, the compose regression in its evidence.
- **CI never touches a real cluster** (§13.1). The only `kubectl` in a workflow targets the kind cluster on that runner. No kubeconfig, cloud key or Git push key is a GitHub secret before K6, and in K6 only OIDC identities exist (no long-lived keys).
- **Nothing in Git is secret** except values already public in `.env.example`. Generated keys and tokens live in the seed namespace (local) or a secret manager (cloud). PR evidence follows `.claude/rules/pr-test-evidence.md` §7.
- **Stateful resources never prune** (§7.6): CNPG `Cluster`s, `KafkaTopic`s, PVCs and the archive credentials carry `kustomize.toolkit.fluxcd.io/prune: disabled` from the PR that adds them.
- **Pinned and upstream only** (§3 P6, Appendix B): third-party images by version and digest, Helm charts by version, no Bitnami, no ingress-nginx, `.terraform.lock.hcl` committed. Renovate proposes upgrades as PRs with evidence.
- **Every boundary has a negative test** (§3 P5): a zone, tenant or admission rule is done when the thing it forbids fails in CI. Mutation checks listed in a task are run by hand before the PR, listed in the evidence with the failure each produced, then reverted.
- **No cloud resources before K7** and your go-ahead for that session. Until then cloud code is plan-only against mock providers.
- **Logging rules unchanged** (§14). Platform signals are metrics and Kubernetes events. Nothing from the never-log list reaches a platform log either (Flux events and Kyverno reports name objects, not values).
- **Workflow:**
  - a branch `<type>/<desc>` and a PR per task, e.g. `feat/k8s-k1-1-multiarch-images`, `feat/k8s-k2-2-kind-module`; never pushed to `main`, never merged by the agent;
  - every PR has `## Test evidence` with real output, the commit SHA and the environment (kind and node image, Flux, Terraform versions);
  - a task's PR opens against `main` once its predecessor merges (no stacked PRs);
  - flaky checks are fixed before merge, not retried into green; scripts live under `.local/`, never in temp dirs.

## Review Focus

1. **A bad commit deletes state.** A PR removes the CNPG `Cluster` or a `KafkaTopic` from Git. Expected: Flux prunes the workloads but keeps the database, its PVC and the topic with its data. Test in **K3.2**: `prune-keeps-state` (remove the objects in a test branch synced to kind; data still there after reconcile).
2. **Two leaders for one job** behind a pooler (§16 R1). Expected: one `app.leader` `acquired` per job across two replicas of ledger-worker, iam-api, payout-adapter and MOM. Test in **K3.9**: `leader-once`; mutation: route ledger-worker through a CNPG `Pooler` in transaction mode, the test fails.
3. **An unscanned or unsigned image runs.** Expected: a critical finding blocks the signature (K1.2), and admission refuses an unsigned or `:latest` image in `core` and `money-out` (K4.5). Tests: the scan gate's mutation (a known-vulnerable base) and `unsigned-image-refused`.
4. **A flow §11.3 doesn't list is open.** Expected: every row of §11.6 fails as it must, in CI. Test in **K4.3**, with the mutation "delete `default-deny` in `data`" failing it.
5. **A tenant writes outside its zone.** Expected: the `money-out` Kustomization can't create anything in `core` or `data`. Test in **K4.4**: `tenant-confined`; mutation: bind its ServiceAccount to `cluster-admin`.
6. **Compose and Kubernetes drift** (§16 R13). Expected: a compose service without a Kubernetes counterpart (or an explicit, justified entry in the allowlist) fails `k8s-manifests.yml`. Test in **K1.3**: `parity`, with a mutation adding a dummy compose service.
7. **App rollback with the schema ahead** (§13.6). Expected: the previous release's integration suite passes against the new migrations. Test in **K3.4**: `migrations-compat` in CI.

---

## 1. Phase overview

| Phase | Where | Issue scope | PRs |
| :--- | :--- | :--- | :--- |
| **K1** App on Kubernetes | `deploy/`, `.github/` | §8, §9 (plain manifests), §13.2 images, §5.1 memory | K1.1 multi-arch Dockerfiles and the migrations image; K1.2 `images.yml`; K1.3 Kustomize base for the core and the parity check; K1.4 kind by hand, Gateways and the smoke runtime switch; K1.5 `kind-e2e.yml` (core, PRs) |
| **K2** Cluster as code | `platform/` | §6.1–§6.3, §7.2, §13.7 (local) | K2.1 `platform/` layout and Terraform CI; K2.2 `kind-cluster` module; K2.3 `flux-bootstrap` module and `clusters/local`; K2.4 `envs/local`, `make k8s-up/down`, nightly apply and destroy |
| **K3** GitOps platform | `deploy/`, `platform/` | §7.3–§7.6, §9, §10, §13.3–§13.6, §14, R1 | K3.1 controllers and the reconciliation order; K3.2 data on operators; K3.3 secrets through ESO; K3.4 migrations as Jobs and the compat check; K3.5 image automation and notifications; K3.6 the money-out component; K3.7 the e2e stack driver and the nightly money-out run; K3.8 observability; K3.9 the leader test |
| **K4** Zones | `deploy/`, `platform/` | §11.1–§11.4, §11.6, §12.1, §12.2, §12.5, §13.8 | K4.1 namespaces, zone nodes, Pod Security; K4.2 default deny and the allowed flows; K4.3 negative tests; K4.4 Flux tenants and CODEOWNERS; K4.5 Kyverno |
| **K5** Identity and egress | `deploy/`, `platform/` | §11.4, §11.5, §12.3, §9 backups, C§ drills | K5.1 Istio ambient; K5.2 AuthorizationPolicies; K5.3 partner network and egress gateway; K5.4 backups and timed restore; K5.5 chaos drills on Kubernetes; K5.6 upgrade drills; K5.7 Argo CD on a second cluster (learning); K5.8 Flagger (optional) |
| **K6** Cloud code, plan-only | `deploy/`, `platform/` | §6.2 cloud modules, §6.4, §13.7 (cloud), §15 | K6.1 GCP modules; K6.2 AWS modules; K6.3 cloud environments and state bootstrap; K6.4 `gke` and `eks` overlays and clusters; K6.5 cloud workflows (off) |
| **K7** Cloud day | `platform/` | §6.5, §15 cost rules | K7.1 runbook; K7.2 one cloud session per provider, each on your go-ahead |

The TRD allows K4–K6 to overlap once K3 is done. This plan keeps them in order because each phase ends with a regression gate; say so if you want K6 (which touches no running cluster) to run beside K4 or K5.

## 2. Working conventions

- **Where things run:**
  - **GitHub Actions runners** (amd64, public repo so minutes are free): `k8s-manifests.yml`, `kind-e2e.yml`, Terraform CI, the nightly runs.
  - **The Mac** (arm64, Docker Desktop), through Remote Control: the phase gates, because "local first" means proven on the target machine; and anything an amd64 runner can't show (the arm64 images, the Docker VM's memory and networking, K5.3's partner network).
  - **Cloud sessions** (this one): writing code, Terraform `fmt/validate/test`, `kustomize build`, kubeconform and the compose suites. Their network allowlist has no `quay.io` (Strimzi, cert-manager images) and no `*.github.io` chart repos, so a kind cluster with the platform add-ons won't come up there: from K3 on, cluster runs happen on runners or the Mac. Adding those hosts to the environment's allowlist would let threads run K3+ clusters themselves.
- **Tests, by layer:**
  - manifests: `make k8s-lint` (`kustomize build` of every overlay with and without `components/money-out`, `kubeconform -strict -summary` with the CRD schemas, `kyverno test deploy/k8s/policies/tests`, `scripts/k8s/parity.py`);
  - Terraform: `make tf-check` (`terraform fmt -check -recursive`, `validate` per module and env, `tflint --recursive`, `trivy config platform/terraform/`, `terraform test` per module);
  - kind: `make k8s-up` then `make k8s-smoke` (`smoke`, `smoke-ledger`, `smoke-iam`, `smoke-console`, `smoke-fraud` with `SMOKE_RUNTIME=k8s`) and, from K4, `make k8s-negative`; from K3.7, `make k8s-e2e-money-out`;
  - the app's own suites, unchanged: `make vet test`, `make test-web`, `make test-integration`, `make test-money-out-e2e`, `make check-alerts`.
- **Regression gate after each phase**, on the Mac on `main`:
  1. the compose set from the earlier programmes: `make vet test`, `make test-web`, `make test-integration`, the five smokes, `make check-alerts`, `make test-money-out-e2e`;
  2. the platform set built so far: `make k8s-lint`, `make tf-check` (from K2), a clean `make k8s-up`, `make k8s-smoke`, `make k8s-negative` (from K4), `make k8s-e2e-money-out` (from K3), `make k8s-down` and the leftovers check (from K2);
  3. the last three nightly `kind-e2e.yml` runs green (from K3).
  A failure is fixed (or shown as `❌ FAIL` with its cause) before the summary; flaky ones are fixed, not rerun into green.
- **Evidence for cluster checks**: the command, its exit code, and the outcome lines (`kubectl get` with `-o wide` trimmed to the rows that matter, `flux get all -A` status columns, the smoke `ok` lines). Long output in `<details>`.

---

## 3. Phases

### K1: App on Kubernetes

App-side only, no `platform/` yet. The core services run on a kind cluster made by a script, applied with `kubectl apply -k`. No Terraform or Flux yet: K1 proves the services themselves are ready (probes, read-only filesystems, config split) before anything automates them.

#### Task K1.1: Multi-arch Dockerfiles and the migrations image

**Files:**
- Modify: `Dockerfile`, `Dockerfile.console`: build stages `FROM --platform=$BUILDPLATFORM`, `ARG TARGETOS TARGETARCH`, `GOOS=$TARGETOS GOARCH=$TARGETARCH go build` (Go cross-compiles, no emulation); the console's web stage also on `$BUILDPLATFORM` (static output).
- Create: `Dockerfile.migrate`: from `postgres:17-alpine` (for `psql` in `baseline.sh`) with the `migrate` binary copied from `migrate/migrate:v4.20.1`, `COPY migrations/ /migrations/`, `COPY deploy/migrate/baseline.sh /baseline.sh`; runs as a non-root uid.
- Modify: `docker-compose.yml`: `migrate`, `migrate-baseline`, `migrate-payout`, `migrate-money-out` and `money-out-db-init` use the built `ledger-migrations:local` image (same entrypoints, no bind mounts).
- Modify: `Makefile`: `make images` builds all images one at a time (the Mac ran out of memory building all 12 at once, 2026-12-09); `make images-multiarch` with `docker buildx build --platform linux/amd64,linux/arm64` (no push).
- Modify: `spec/2026-11-10 Operations Guide.md` (migrations section).

- [ ] **Step 1:** `make images-multiarch`. Expected: every image builds for both platforms; `docker buildx imagetools inspect` (after a push to a throwaway local registry) lists `linux/amd64` and `linux/arm64`.
- [ ] **Step 2:** `docker run --rm --platform linux/arm64 ledger-api:local healthcheck` and the same for amd64 under emulation: the binary runs on both (it fails to connect, which is fine; "exec format error" is not).
- [ ] **Step 3:** compose regression on a fresh project: `make up`, the five smokes, `make test-money-out-e2e`, `make migrate-version` shows the same versions as before. Expected: PASS, unchanged.
- [ ] **Step 4:** Mutation: drop `GOARCH=$TARGETARCH`; the arm64 image's binary is amd64 (`file` on the extracted `/app` says x86-64) and step 2 fails on the Mac.
- [ ] **Step 5:** Commit `build: multi-arch images and a migrations image`.

#### Task K1.2: `images.yml`: build, scan, sign, publish

**Files:**
- Create: `.github/workflows/images.yml`:
  - on `push` to `main` (publish) and on `pull_request` touching `Dockerfile*`, `go.mod`, `web/package*.json` or the workflow (build amd64 only, no push);
  - a matrix of 13 images: the 11 `cmd/*` binaries from `Dockerfile` with `CMD`, `ledger-console` from `Dockerfile.console`, `ledger-migrations` from `Dockerfile.migrate`;
  - `docker/build-push-action` with both platforms, `provenance: mode=max`, `sbom: true`, the GHA cache; tags `main-<sha7>-<unix time>` (§13.2) and `sha-<sha7>`, and the moving tag `main` (for K3.5's automation), all on one digest;
  - `trivy image --severity CRITICAL --exit-code 1 --ignore-unfixed` on the pushed digest, before signing;
  - `cosign sign --yes <image>@<digest>` (keyless, the workflow's OIDC identity); `permissions: id-token: write, packages: write, contents: read`;
  - a final job that writes the digests to the run summary.
- Create: `.github/trivyignore.yaml` (empty, with the rule that every entry names a CVE, a reason and an expiry).
- Modify: `README.md` (where the images are, how to verify one).

- [ ] **Step 1:** On the PR: the build-only matrix passes for all 13.
- [ ] **Step 2:** After merge (you merge; the run is on `main`): every image in GHCR with both platforms (`docker buildx imagetools inspect`), and `cosign verify --certificate-identity https://github.com/dydanz/fintech-ledger-playground/.github/workflows/images.yml@refs/heads/main --certificate-oidc-issuer https://token.actions.githubusercontent.com ghcr.io/dydanz/ledger-api@<digest>` passes. The evidence is posted as a comment on the PR.
- [ ] **Step 3:** Mutation (`workflow_dispatch` on a test branch with publishing to a `-test` package name): a base image with a known critical CVE fails at the scan and is never signed.
- [ ] **Step 4:** Ask you to make the packages public (§0).
- [ ] **Step 5:** Commit `ci: build, scan, sign and publish multi-arch images`.

#### Task K1.3: Kustomize base for the core services, plain data stores, the parity check

**Files:**
- Create: `deploy/k8s/base/{iam-api,ledger-api,ledger-worker,fraud-engine,ledger-console}/`: Deployment, Service, ConfigMap, ServiceAccount, PDB where replicas > 1 (§8.1 replicas and probes; §8.2 security context, resources, `terminationGracePeriodSeconds` above each service's shutdown timeout, labels `app.kubernetes.io/name` and `logging: alloy`). Secrets are referenced by name; their content comes from the overlay.
- Create: `deploy/k8s/base/migrations/`: Jobs `migrate-baseline` then `migrate-core` (an init container orders them), image `ledger-migrations`.
- Create: `deploy/k8s/dev-data/`: plain manifests standing in for the operators until K3.2: Postgres 17 StatefulSet, Redis 7.4 StatefulSet with the four ACL users (an `aclfile` from a Secret, the same rules as compose's command line), Kafka 4.1.0 single-node KRaft StatefulSet (`apache/kafka`, as compose), a `kafka-init` Job, versitygw StatefulSet.
- Create: `deploy/k8s/overlays/local/core/`: images from GHCR by tag, a `secretGenerator` from a checked-in `dev.env` that holds only `.env.example`'s public dev values (replaced by ESO in K3.3), replicas for a laptop.
- Create: `scripts/k8s/parity.py`: every compose service maps to a Kubernetes object or to an allowlist entry with a reason (`k6`: a tool; money-out services: "K3.6"; `alloy`, `loki`, `grafana`: "K3.8"; `money-out-keys-init`: "secret store, K3.3").
- Create: `.github/workflows/k8s-manifests.yml` and `make k8s-lint` (§2).
- Create: `spec/k8s/README.md`: layout and how to run it (this grows each phase).

- [ ] **Step 1:** `make k8s-lint`. Expected: every overlay builds; kubeconform `-strict` reports 0 invalid; parity OK.
- [ ] **Step 2:** Mutations: add a dummy service to `docker-compose.yml` (parity fails, naming it); remove `readOnlyRootFilesystem` from one Deployment (a `kyverno test`-style unit check in `deploy/k8s/policies/tests/common-rules` fails; the full Kyverno admission comes in K4.5).
- [ ] **Step 3:** Commit `feat(k8s): Kustomize base for the core services and dev data stores`.

#### Task K1.4: kind by hand, Gateways, and the smoke runtime switch

**Files:**
- Create: `deploy/kind/cluster.yaml` (§5.2), `scripts/k8s/kind-up.sh` and `kind-down.sh`: the cluster, `registry:3` on `127.0.0.1` with a `hosts.toml` per node (§5.3), cloud-provider-kind as a container (amendment 6), the exclude-from-load-balancer labels. Temporary: K2.4 replaces them with Terraform and deletes them.
- Create: `deploy/k8s/base/routes/`: namespace `edge`, Gateways `public` and `ops` (GatewayClass `cloud-provider-kind`), HTTPRoutes iam-api → `public`, ledger-console → `ops` (§5.4).
- Create: `scripts/lib/runtime.sh`: `rt_run <service> <args>` (compose: `docker compose run --rm -T`; k8s: a one-off `kubectl run --rm -i` with the service's image, ServiceAccount, ConfigMap and Secret), `rt_psql`, `rt_service_env`; `SMOKE_RUNTIME` defaults to `compose`.
- Modify: `scripts/lib/smoke-admin.sh`, `scripts/smoke-iam.sh`: use the runtime helpers instead of `docker compose` directly.
- Create: `make k8s-smoke`: port-forwards ledger-api to `127.0.0.1:8081` (it has no route by design), reads the Gateway addresses, runs the smokes with `SMOKE_RUNTIME=k8s` and the URLs set.
- Modify: TRD §5.1 with the measured memory.

- [ ] **Step 1:** On the Mac: `scripts/k8s/kind-up.sh && kubectl apply -k deploy/k8s/overlays/local/core` then `make k8s-smoke`. Expected: `smoke` and `smoke-ledger` PASS (the TRD's bar); `smoke-iam`, `smoke-console` and `smoke-fraud` too (the console's Loki-backed panels show `signals.available=false` until K3.8, which the smoke tolerates; if it doesn't, it's listed NOT RUN with that reason).
- [ ] **Step 2:** The same smokes on compose with the changed scripts (`SMOKE_RUNTIME` unset). Expected: PASS, unchanged.
- [ ] **Step 3:** Memory: `docker stats --no-stream` of the kind nodes after the smokes, idle and under `make load-credits RATE=50 DURATION=2m`. The TRD's §5.1 line is updated with the numbers and the Docker VM setting used.
- [ ] **Step 4:** `kind-down.sh`: no `ledger-*` containers, no registry, no kubeconfig context left.
- [ ] **Step 5:** Commit `feat(k8s): core stack on kind with Gateways; smokes run on both runtimes`.

#### Task K1.5: `kind-e2e.yml` on PRs (core)

**Files:**
- Create: `.github/workflows/kind-e2e.yml`: on PRs touching `deploy/k8s/**`, `Dockerfile*`, `cmd/**`, `internal/**`, `migrations/**`, `scripts/**`: build the 6 core images (iam-api, ledger-api, ledger-worker, fraud-engine, ledger-console, migrations) one at a time, `kind load`, `kind-up.sh`, `kubectl apply -k deploy/k8s/overlays/ci/core`, wait for rollout, `make k8s-smoke`; on failure, dump `kubectl get events -A` and each pod's logs as an artifact. 30 min timeout.
- Create: `deploy/k8s/overlays/ci/core/`: local images, small resources.

- [ ] **Step 1:** The workflow passes on its own PR, with the run time recorded (budget: under 20 min, so it can be required).
- [ ] **Step 2:** Mutation: break `/readyz` routing in the ledger-api Service port; the workflow fails at rollout with the pod events in the artifact.
- [ ] **Step 3:** Commit `ci: kind e2e on PRs for the core stack`.

**End of K1:** regression gate (compose set; on the Mac `kind-up.sh`, apply, `make k8s-smoke`, `kind-down.sh`), summary on the issue, go-ahead.

### K2: Cluster as code

`platform/` appears. `terraform apply` makes the K1 cluster and hands it to Flux, which syncs a first, nearly empty `clusters/local`. The app keeps being applied by hand until K3.1.

#### Task K2.1: `platform/` layout and Terraform CI

**Files:**
- Create: `platform/README.md`, `platform/mise.toml` (terraform, tflint, trivy, kind, kubectl, kustomize, flux, kubeconform, cosign: Appendix B versions), `.gitignore` entries (state, `.terraform/`, `*.tfvars` except examples), `CODEOWNERS` entry `/platform/ @dydanz`, `renovate.json` (Terraform, Helm and image managers for `platform/` and `deploy/k8s/`), `make tf-check`.
- Create: `.github/workflows/terraform.yml`: on PRs touching `platform/terraform/**`, `make tf-check` (§2).
- Modify: `.github/workflows/money-out-e2e.yml`, `lint-openapi.yml`: `paths-ignore: platform/**, deploy/k8s/**` so infrastructure-only PRs don't run the 45-minute compose e2e (they run their own checks). *(plan, K2.1: `lint-openapi.yml` already runs only on `spec/money-out/openapi/**`, the `Makefile` and itself, and GitHub doesn't allow `paths` and `paths-ignore` together, so only `money-out-e2e.yml` changes; its ignore list also has `deploy/kind/`, `scripts/k8s/`, `scripts/tf/`, `renovate.json`, `CODEOWNERS` and the platform workflows. The plan's `kreuzwerger/docker` is `kreuzwerker/docker`.)*

- [ ] **Step 1:** The workflow passes on a placeholder module with one `terraform test`; a PR touching only `platform/` runs `terraform.yml` and not the compose e2e, and an app-only PR the reverse (both run logs in the evidence).
- [ ] **Step 2:** Commit `chore(platform): layout, pinned tools and Terraform CI`.

#### Task K2.2: `kind-cluster` module

**Files:** `platform/terraform/modules/kind-cluster/` (`tehcyx/kind` for the cluster from §5.2, `kreuzwerker/docker` for the registry container and cloud-provider-kind, `hosts.toml` per node through the kind provider's node patches or a `docker exec` provisioner, node labels; outputs: kubeconfig path, registry address, Gateway ports); `platform/terraform/tests/kind_cluster.tftest.hcl`.

- [ ] **Step 1: Write the failing tests** (mock providers): `four_nodes_one_per_zone`, `dmz_and_data_tainted`, `registry_on_loopback_only` (the published port binds `127.0.0.1`), `lb_exclusion_on_app_and_data`.
- [ ] **Step 2–4:** FAIL, implement, PASS; plus a real `apply` and `destroy` in the module's CI job on the runner.
- [ ] **Step 5:** Mutation: bind the registry on `0.0.0.0`; `registry_on_loopback_only` fails.
- [ ] **Step 6:** Commit `feat(terraform): kind-cluster module`.

*(plan, K2.2: the registry's `hosts.toml` is a file mounted read-only into every node (`extra_mounts`), not a provisioner. No Gateway-port output: the Gateways come with the app's manifests, and `scripts/k8s/smoke.sh` reads their ports. The `local-registry-hosting` ConfigMap and the wait for the GatewayClass are a `kubectl` step in the apply. The real apply is `scripts/tf/kind-cluster-it.sh` on `tests/integration/kind-cluster`, also run on the Mac.)*

#### Task K2.3: `flux-bootstrap` module and `clusters/local`

**Files:**
- Create: `platform/terraform/modules/flux-bootstrap/`: namespace `flux-system`, a temporary ServiceAccount and ClusterRoleBinding, a Job that installs Flux Operator and applies the `FluxInstance` only if missing (§6.2, §7.2), the Git credentials Secret (none needed while the repo is public), and removal of the temporary RBAC once the Job succeeds. Same module for every environment.
- Create: `platform/clusters/local/flux-system/flux-instance.yaml` (distribution 2.7.x, sync path `platform/clusters/local`), `platform/clusters/local/sources/ledger.yaml` (one `GitRepository` of this repo, branch `main`, with `spec.ignore` keeping only `deploy/`, `config/money-out/` and `platform/clusters/`, `platform/infrastructure/`, so an app-code commit yields the same artifact and nothing reconciles), `platform/clusters/local/README.md`.
- Create: `platform/terraform/tests/flux_bootstrap.tftest.hcl`.

- [ ] **Step 1: Tests:** mock `job_is_idempotent` (the Job's script checks before applying), `temporary_rbac_removed`; real: apply on kind → `flux get all -A` all `Ready`; apply again → no change; change the `FluxInstance` version in Git → Flux upgrades itself, no Terraform run.
- [ ] **Step 2–4:** FAIL, implement, PASS.
- [ ] **Step 5:** Commit `feat(terraform): flux-bootstrap module and the local cluster's Flux`.

*(plan, K2.3: the module wraps Flux Operator's own bootstrap module, `controlplaneio-fluxcd/flux-operator-bootstrap/kubernetes` 0.11.0, which implements exactly this Job, temporary RBAC and clean-up, rather than a copy of it; providers `hashicorp/helm` 3.3 and `hashicorp/kubernetes` 3.6. Flux 2.10.x (the 2.7.x floor is a validation). Both Git sources ignore the same paths: the FluxInstance patches its generated `flux-system` source, and the second source is `ledger-app` (TRD §7.4's name). The sync ref is a Flux variable, `${sync_ref:=refs/heads/main}`, from the ConfigMap `flux-runtime-info` that the bootstrap writes, so CI can test a branch before it merges without the cluster flipping back to main. `job_is_idempotent` and `temporary_rbac_removed` are properties of the upstream Job, so they are checked on the real cluster (`scripts/tf/flux-bootstrap-it.sh`: a revision bump re-runs the Job and changes nothing Flux adopted; the ClusterRoleBinding, ServiceAccount and ConfigMap are gone); the mock tests cover the module's contract (10 runs). "Flux upgrades itself" is shown by bootstrapping 2.9.x while Git says 2.10.x. `kind-cluster` gained credential outputs for the providers. `make k8s-lint` also validates `platform/clusters/<env>`.)*

#### Task K2.4: `envs/local`, `make k8s-up/down`, nightly apply and destroy

**Files:**
- Create: `platform/terraform/envs/local/` (both modules, local state never shared), `.github/workflows/nightly-local.yml` (apply on the runner, wait for Flux `Ready`, destroy, then the leftovers check; artifact on failure).
- Create: `platform/scripts/leftovers.sh`: no container on the `kind` network, no `ledger-*` container, no registry container, no kubeconfig context, no state resources.
- Modify: `Makefile` `k8s-up` / `k8s-down` = `terraform -chdir=platform/terraform/envs/local apply|destroy -auto-approve`; delete `scripts/k8s/kind-up.sh` and `kind-down.sh`; `kind-e2e.yml` creates its cluster with the same module.

- [ ] **Step 1:** On the Mac, from a clean Docker: `make k8s-up` → Flux `Ready`; `make k8s-down` → `leftovers.sh` prints nothing and exits 0. Times recorded.
- [ ] **Step 2:** Nightly workflow green on two consecutive nights before the gate.
- [ ] **Step 3:** Mutation: comment out the registry's destroy (`lifecycle { prevent_destroy }` on a copy); `leftovers.sh` fails, naming it.
- [ ] **Step 4:** Commit `feat(platform): local environment, make k8s-up/down, nightly apply and destroy`.

*(plan, K2.4: `envs/local` takes `flux` (default true; `kind-e2e.yml` uses `make k8s-up K8S_FLUX=0`, since a PR's e2e applies that PR's manifests) and `sync_ref` (`make k8s-up SYNC_REF=refs/heads/<branch>`). `deploy/kind/cluster.yaml` goes with `kind-up.sh`: the module renders the cluster config. `nightly-local.yml` also runs on PRs that change the environment, with Flux following the PR's branch. Tools in CI come from `platform/mise.toml` through `mise bin-paths`, also in `kind-e2e.yml`. Step 3's mutation is a dry-run PR whose `k8s-down` destroys only `-target=module.flux`, so the whole cluster outlives it. Dropping the registry or cloud-provider-kind from the state leaks nothing: both carry kind's cluster label, so `kind delete cluster` removes them too.)*

**End of K2:** regression gate, summary, go-ahead.

### K3: GitOps platform

Everything inside the cluster comes from Git, in the §7.3 order. Data stores move to operators, secrets to ESO, the money-out component and observability arrive, and a merged app PR reaches the Mac's cluster with no manual step.

#### Task K3.1: Controllers and the reconciliation order

**Files:** `platform/infrastructure/controllers/` (HelmRepository or OCIRepository plus HelmRelease for CNPG, Strimzi, ESO, cert-manager; pinned versions); `platform/infrastructure/configs/base/` and `configs/local/` (Gateways, the `ClusterSecretStore`); `platform/clusters/local/` Kustomizations `infra-controllers` → `infra-configs` → `data` → `migrations` → `apps-core` with `dependsOn` and `wait: true` (§7.3). `deploy/k8s/base/routes/` loses the Gateways (now platform config); HTTPRoutes stay with the app.

- [ ] **Step 1:** `make k8s-up` on a clean Mac: `flux get kustomizations -A` shows the chain `Ready` in order, with `kubectl get events` timestamps proving each started after its dependency was healthy.
- [ ] **Step 2:** Mutation: break one CNPG HelmRelease value; `infra-configs` and everything after stay not ready, and nothing in `apps-core` is touched.
- [ ] **Step 3:** Commit `feat: platform controllers and the reconciliation order`.

*(plan, K3.1: the chain is `infra-controllers` → `infra-configs` → `data` → `apps-core`; the `migrations` step comes with K3.4, which moves the Jobs out of the core overlay, and the `ClusterSecretStore` with K3.3, whose Terraform creates the namespace it reads. Charts come from OCI registries (`OCIRepository` + `chartRef`): cert-manager v1.21.3, CloudNativePG chart 0.30.0, Strimzi 1.4.0, ESO 2.15.0. The `migrate-core` and `kafka-init` Jobs lose their TTL and get `kustomize.toolkit.fluxcd.io/force: enabled`, so Flux neither reruns them at every reconcile nor sticks on an immutable change. Step 1 runs in `nightly-local.yml`, which now also runs `make k8s-smoke` on what Flux deployed: `scripts/k8s/flux-order.sh` compares each step's first object's creation with the step before's first `ReconciliationSucceeded` event (the Ready condition's time moves at every reconcile). `flux-bootstrap-it.sh` checks only Flux's own objects.)*

#### Task K3.2: Data on operators

**Files:**
- `deploy/k8s/data/`: CNPG `Cluster` `ledger-pg` (1 instance, Postgres 17) and a `Database` `money_out`; Strimzi `Kafka` with one dual-role `KafkaNodePool` (KRaft, v1 APIs) and `KafkaTopic`s for `ledger.events.v1` and the five `money-out.*` topics with compose's settings; Redis and versitygw StatefulSets (moved from K1.3's `dev-data/`); all stateful objects `prune: disabled` (§7.6); placement on the data node.
- Delete `deploy/k8s/dev-data/` and the `kafka-init` Job.
- `docker-compose.yml`: Kafka to the version Strimzi runs (§16 R4), so both runtimes test one broker version.

- [ ] **Step 1:** `make test-integration` against compose with the new Kafka version, and against the kind cluster's Postgres, Kafka and Redis through port-forwards. Expected: PASS on both.
- [ ] **Step 2:** `prune-keeps-state` (Review Focus 1): sync a test branch without the CNPG `Cluster` and the topics; after reconcile the database still answers `SELECT count(*) FROM ledger.transactions` with the pre-test count, and the topics keep their offsets.
- [ ] **Step 3:** Mutation: drop the `prune: disabled` annotation; step 2 fails (the cluster is deleted). Run on a throwaway cluster.
- [ ] **Step 4:** Commit `feat(k8s): Postgres, Kafka and topics on operators; Kafka version matches compose`.

*(plan, K3.2: Strimzi 1.4.0 runs Kafka 4.4.0 by default (4.3.x also supported), so compose moves from 4.1.0 to 4.4.0. CNPG runs `ghcr.io/cloudnative-pg/postgresql:17.12-minimal-trixie` (digest-pinned); `auth` owns `auth` and gets CREATEDB as a managed role, since the integration tests create a database per test; apps connect to `ledger-pg-rw` and `ledger-kafka-bootstrap`. Step 1 reaches the cluster's stores through NodePorts the kind-cluster module maps to `127.0.0.1` on the data node (new input `data_ports`: Postgres 15432, Redis 16379, Kafka 19094, a nodeport listener `host` that the local overlay adds), not through port-forwards: `kubectl port-forward` exits on the first connection Postgres resets, which the tests do on purpose (first runner run: 20 packages failed after "lost connection to pod"). `prune: disabled` also on the `Kafka`, its node pool, the `Database`, the namespace `data` (deleting it would take everything in it) and versitygw's Secret. Since the data stores need the operators, `kind-e2e.yml` no longer has a Flux-less path: it runs `make k8s-up` with Flux following the PR's branch and a new runtime variable `apps_overlay=ci` (module input `runtime_vars`, env input `apps_overlay`, `make k8s-up APPS_OVERLAY=ci`), and `scripts/k8s/deploy.sh` is gone; amendment 4's OCI artifact stays the plan for when fork PRs need it. Steps 1 and 2 run in `nightly-local.yml` (`make k8s-test-integration`, `scripts/k8s/prune-keeps-state.sh`, which suspends `flux-system` and points `data` at the fixture `deploy/k8s/tests/prune-keeps-state`); step 3's mutation runs on a throwaway PR.)*

#### Task K3.3: Secrets through ESO

**Files:**
- `platform/terraform/envs/local/seed-secrets.tf`: namespace `local-secrets`; one Secret per service from `.env.example`'s dev values; a Job running `bank-simulator keygen` once into Secrets (MOM's Ed25519 pair, bank A's RSA pair) (amendment 2); `ClusterSecretStore` `local` of provider `kubernetes` reading that namespace through a ServiceAccount with `get` on Secrets there only.
- `deploy/k8s/base/*/externalsecret.yaml` per service (the key classification of §8.3); the Redis `aclfile` rendered by an `ExternalSecret` template from the four passwords (§10); remove K1.3's `dev.env` `secretGenerator`.
- `scripts/k8s/secret-classes.py` in `make k8s-lint`: every `.env.example` key is either in a ConfigMap or an `ExternalSecret`, never both, never neither.

- [ ] **Step 1:** `make k8s-smoke` green with secrets only from ESO; `kubectl get externalsecrets -A` all `SecretSynced`.
- [ ] **Step 2:** `git grep` (all history) for each generated key's fingerprint: not found. The `dev.env` file is gone.
- [ ] **Step 3:** Mutation: move `REDIS_GUARD_PASSWORD` into a ConfigMap; `secret-classes.py` fails.
- [ ] **Step 4:** Commit `feat(k8s): secrets through External Secrets, generated keys never in Git`.

*(plan, K3.3: the store's Terraform is a module, `platform/terraform/modules/local-secrets` (with `terraform test`s), called by `envs/local/seed-secrets.tf`. `local-secrets` holds one Secret `app-env` with every key the store serves (values from `.env.example`, else compose's `${KEY:-default}`: the console's and fraud-engine's dev tokens), not one per service: each service's `ExternalSecret` names the keys it reads and assembles its variables with a template (`DATABASE_URL`, `REDIS_PASSWORD`, `users.acl`), so a password is stored once, and the same `ExternalSecret`s fit a cloud manager's secrets. The money-out and Grafana keys are seeded now and read from K3.6 and K3.8. The keygen Job writes to a memory-backed volume and stores the files with kubectl from Flux Operator's bootstrap image (pinned by digest), unless `money-out-keys` exists; Terraform never holds a key. The `ClusterSecretStore` is named `app-secrets` (the same in every environment, not `local`) and lives in `platform/infrastructure/configs/local`, applied by Flux in `infra-configs` (the ESO CRDs come from Flux, so Terraform can't plan it); `eso-reader` may only `get` `app-env` and `money-out-keys`. Step 1's checks and step 2 are `scripts/k8s/secrets-check.sh` (`make k8s-secrets-check`) in `nightly-local.yml`, with a full clone (fetch-depth 0): it searches every Git object and the working tree for each key's base64 lines, and must find a committed token hash by the same search (a control). `secret-classes.py` also fails on any Secret in the manifests, on a key the store doesn't seed, and on configuration read from the store (except `POSTGRES_USER` and `POSTGRES_DB`, parts of `DATABASE_URL`).)*

#### Task K3.4: Migrations as Jobs and the compatibility check

**Files:**
- `deploy/k8s/base/migrations/`: Jobs for baseline, core, payout, money-out, named with the image tag so a new image recreates them (§7.5), in the `migrations` Kustomization with health checks.
- `.github/workflows/migrations-compat.yml`: on PRs touching `migrations/**`: migrate a fresh Postgres with the PR's migrations, then run the integration suite of the latest `main` before the PR (`git worktree` of the merge base) against it (§13.6, Review Focus 7).
- `spec/2026-11-10 Operations Guide.md`: expand then contract, with an example.

- [ ] **Step 1:** A change of image tag recreates the Jobs, and `apps-core` waits for them (event timestamps).
- [ ] **Step 2:** `migrations-compat` passes on its own PR.
- [ ] **Step 3:** Mutation: a test migration that renames a column the previous release reads; `migrations-compat` fails, naming the test.
- [ ] **Step 4:** Commit `feat(k8s): migrations as Flux-ordered Jobs; CI checks the previous release against new migrations`.

*(plan, K3.4: the Jobs live in `deploy/k8s/migrations` (outside `base`, which is `apps-core`), with `overlays/{local,ci}/migrations`; the step owns namespace `core`, the first thing in it. Two Jobs, not four: `migrate-core` runs `baseline`, `migrate` and `migrate-payout` in order (init containers; payout's schema needs the core's), and `migrate-money-out` migrates MOM's own database. They keep fixed names rather than the image tag: Flux's force annotation replaces a Job whenever its template changes, the image included; with `wait: true` Flux waits for them to complete (kstatus); `flux-order.sh` names them; and no old Job is left behind. Step 1 is `scripts/k8s/migrations-rerun.sh` in `nightly-local.yml`: it pins the image by the digest the pods ran (a new reference, the same bytes, as K3.5's automation will do), and checks that Flux replaced both Jobs, that they ran (`no change`), that `migrations` became Ready and `apps-core` stayed Ready, and that removing the pin brings the tag back; `flux-order.sh` checks that both Jobs completed before iam-api was created. `internal/testutil/pgtest` migrates a fresh database per test from `migrations/`, so `migrations-compat` (`scripts/ci/migrations-compat.sh`) checks in two parts: the PR's migrations applied with golang-migrate on top of the previous release's (the upgrade path), and the previous release's `make test-integration` with the PR's SQL in its `migrations/` (its own `migrations/*_test.go`, which test the old files, left out).)*

#### Task K3.5: Image automation, rollback, notifications

**Files:**
- `platform/clusters/local/image-automation/`: a `ResourceSetInputProvider` of type `OCIArtifactTag` per image (filter `includeTag: "^main$"`, `limit: 1`: it follows the moving `main` tag's digest, §13.3) and a `ResourceSet` that renders the app Kustomizations' `images:` as `image@digest` from them (fields checked against the pinned Flux Operator version) (Q6 as amended; nothing written to Git); `pins.yaml`, empty by default, whose entries win over the newest tag; `Provider` `github` and `Alert`s reporting each Kustomization's rollout as a commit status (§13.4).
- `platform/terraform/envs/local/seed-secrets.tf`: the commit-status token, read from a file outside the repo (path in `terraform.tfvars`, gitignored).
- `spec/k8s/README.md`: the delivery path, how to roll back, and how cloud promotion differs (PRs, K6).

- [ ] **Step 1:** End to end on the Mac: merge a no-op app PR (a comment in a Go file) → `images.yml` publishes → the input provider sees the tag within its interval → the pods roll to the new digest → the commit shows a "rolled out on local" status. Each hop's timestamp in the evidence, and `git log` showing no automation commit on `main`.
- [ ] **Step 2:** Rollback two ways: a `pins.yaml` entry with the previous tag (merged by PR) → the pods roll back; and `git revert` of the app change → a new image with the old code rolls forward.
- [ ] **Step 3:** Mutation: push a test image tagged `latest` to a `-test` package watched by a test provider; it isn't picked up (only `main` is).
- [ ] **Step 4:** Commit `feat: image automation, rollback by revert, rollout status on GitHub`.

*(plan, K3.5: the `ResourceSet` `apps` lives in `platform/clusters/local/apps.yaml` and renders the `migrations` and `apps-core` Kustomizations themselves (no longer static), with `spec.images` = `main@<digest>` per image; `image-automation/` holds the six providers (`includeTag: "^main"`, `excludeTag: "^main."`, `limit: 1`: no dollar sign, which Flux would substitute), `pins.yaml` (a `Static` provider; a pin is a tag or a digest) and `notifications.yaml` (`Provider` `github` with `commitStatusExpr` `local/<name>`, `Alert` on every Kustomization). The runtime variable `image_automation` (`enabled`/`disabled`, from Terraform) turns it off when images are loaded into kind (`APPS_OVERLAY=ci`, `LOAD_IMAGES=1`): the `ResourceSet` then selects no provider and sets no images. The token's Secret is a write-only Terraform value (`kubernetes_secret_v1.data_wo`), never in state; `nightly-local.yml` passes the run's `GITHUB_TOKEN`. `scripts/k8s/render-apps.py` (in `make k8s-lint`, with the pinned `flux-operator` CLI) renders the `ResourceSet` offline: a provider per deployed image, only `main`, pins win, disabled sets nothing. `scripts/k8s/image-automation-check.sh` (nightly-local) checks each provider's digest against GHCR's `main`, the workloads on it, a pin to the previous `main-<sha7>-<time>` tag rolling iam-api back and its removal rolling forward (in-cluster, with `flux-system` suspended, standing in for the pins PR), and the commit status. Step 1 (a merged app PR end to end) and step 2's two PRs need merges to `main`: they run at the end-of-K3 gate. Step 3 is a mutation of the filter (a test branch widening `includeTag`), caught by `render-apps.py` and by the check, not a `-test` package: publishing a test image would add a package to the account.)*

#### Task K3.6: The money-out component

**Files:** `deploy/k8s/components/money-out/` (payout-adapter ×2, MOM ×2, bank-middleware-a…d ×1 each with their `routing.yaml` ConfigMap from `config/money-out/`, migrations for payout and money-out, ExternalSecrets for their tokens and keys); `deploy/k8s/partners-sim/` (bank-sim-a…d in namespace `partners`, amendment 3); bank-middleware-c's callback route on a `partner` Gateway (§5.4); `overlays/local/money-out/` switching it on; parity allowlist entries removed.

- [ ] **Step 1:** Switching the component on in `platform/clusters/local` brings up MOM, payout-adapter and the bank middlewares `Ready`; a single payout from `scripts/load/money-out.js` with `RATE=1 DURATION=30s` reaches `SUCCEEDED` (`GET /transfers/{id}` through a port-forward).
- [ ] **Step 2:** Switching it off removes the workloads and keeps the `money_out` database and topics (prune protection).
- [ ] **Step 3:** Commit `feat(k8s): money-out as a Kustomize component`.

*(plan, K3.6: the migrations for payout and money-out stay in `deploy/k8s/migrations` (K3.4 moved every schema step before the services); the component holds the six workloads, their `ExternalSecret`s (tokens from `app-env`; the generated keys from `money-out-keys`, mounted as files) and bank-middleware-c's `HTTPRoute`; `routing.yaml` is one ConfigMap for MOM (the bank middlewares read none), generated by `config/money-out/kustomization.yaml` without a name hash so MOM's own reload applies a change. The simulators are a second Flux Kustomization, `partners`, not part of the component, so K4.4 can confine the money-out tenant to its namespace. "Switching it on" is the runtime variable `money_out` (`enabled`/`disabled`, from Terraform's `money_out`, `make k8s-up MONEY_OUT=0`): the `ResourceSet` `apps` renders `partners` and `apps-money-out` only when enabled, so disabling it deletes both Kustomizations and Flux prunes their workloads. Local overlay only: `overlays/ci` gets the component in K3.7, so `APPS_OVERLAY=ci` disables it until then. The bank's callback URL is the `partner` Gateway's Envoy container name, which cloud-provider-kind derives from the cluster, namespace and Gateway (`make k8s-lint` checks it; kind forwards Docker's DNS to pods). The bank credentials (compose's `SIM_*` defaults) are seeded in `seed-secrets.tf`, which K3.3 had not listed. Step 1 runs ~30 payouts (`RATE=1 DURATION=30s`), each read back with `GET /transfers/{id}` until final and acknowledged, in `scripts/k8s/money-out-check.sh` (nightly-local), with steps 2 (off, then on again) after it.)*

#### Task K3.7: The e2e stack driver and the nightly money-out run

**Files:**
- Create: `e2e/moneyout/stack.go`: an interface for the operations the suite does today (`run` a one-off command in a service's image, `exec psql`, `cp` a file out of a service, stop and start a service, restart Kafka); `composeStack` (today's calls, moved, unchanged) and `kubeStack` (`kubectl run`, `kubectl exec` into the CNPG primary, `kubectl cp`, scale to 0 and back, delete the broker pod); chosen by `E2E_STACK`, default `compose`.
- Modify: `helpers_test.go`, `scenarios_test.go`, `orchestrator_test.go`, `health_gate_test.go`: call the driver.
- Create: `make k8s-e2e-money-out`; nightly job in `kind-e2e.yml` with the component on.

- [ ] **Step 1:** `make test-money-out-e2e` (compose) unchanged: same test count, all PASS.
- [ ] **Step 2:** `E2E_STACK=kube` on the Mac and in the nightly run: every scenario PASS, or listed `⚠️ NOT RUN` with the reason when it needs something a cluster can't do the same way (none expected; each one found becomes a follow-up task, not a deletion).
- [ ] **Step 3:** Commit `test(money-out): e2e suite runs on compose or Kubernetes`.

*(plan, K3.7: the driver is `e2e/moneyout/stack_test.go`, not `stack.go`: the directory is one test-only package. `cutoff_test.go` and `quota_test.go` call it too (they edit `routing.yaml`, as `health_gate_test.go` does), so the interface also reads and replaces MOM's routing file; on Kubernetes that is the ConfigMap `money-out-routing-e2e`, generated from `deploy/e2e/money-out/routing.yaml` (the file compose's e2e project mounts), and the driver waits until both MOM instances log the reload. MOM's CLI runs with `kubectl exec` in the running container rather than `kubectl run`: the same image, environment, keys and routing file, without a pod to clean up. HTTP goes through self-healing port-forwards on compose's ports; Kafka through the listener `host` K3.2 added (`127.0.0.1:19094`). Stopping Kafka pauses Strimzi's reconciliation and deletes the `StrimziPodSet` (the volume stays). `overlays/ci` gets the component and the simulators with compose's e2e settings and a second MOM in its own consumer group, so `money_out` is no longer local-only in Terraform and `kind-e2e.yml`'s `core` job passes `MONEY_OUT=0`. `scripts/k8s/e2e-money-out.sh` suspends `partners` and `apps-money-out` for the run (Flux would otherwise undo a scaled-down service or an edited routing file) and resumes them after. The `money-out` job runs nightly at 20:00 UTC and on dispatch, not on PRs: about 45 minutes with 13 image builds.)*

#### Task K3.8: Observability

**Files:**
- `platform/infrastructure/`: HelmReleases for Loki, Grafana and kube-prometheus-stack in `observability`; Alloy as a DaemonSet with Kubernetes pod discovery, keeping `logging=alloy` pods only, through the unchanged `loki.process "json"` stage (§14).
- `deploy/alloy/config.alloy` split into the discovery part (compose or Kubernetes) and the shared processing part, so the stage is one file for both; `deploy/grafana/kustomization.yaml` generating the dashboard and alert-rule ConfigMaps (amendment 7); `scripts/check-alerts.sh` takes `GRAFANA_URL` and `LOKI_URL`.

- [ ] **Step 1:** `make check-alerts` against kind (port-forwards): `all alert checks passed`, the same rule count as compose.
- [ ] **Step 2:** Same data: after the same smoke run on compose and on kind, `sum by (event) (count_over_time({service=~".+"} | json [10m]))` returns the same events with the same `level` and `service` labels (counts may differ by retries; the event set may not).
- [ ] **Step 3:** The console's ops screens show signals (`signals.available=true`).
- [ ] **Step 4:** Commit `feat: logs, dashboards and alert rules on Kubernetes from the same sources`.

*(plan, K3.8: Loki, Alloy and Grafana are plain manifests with compose's images, not Helm charts: the same image and configuration file on both runtimes is what makes step 2 hold, and the charts would bring their own configuration. Only kube-prometheus-stack is a HelmRelease (chart 96.5.0 from its OCI registry), without Alertmanager, Grafana, default rules or node-exporter (kind's nodes are containers), with PodMonitors for Flux and CloudNativePG; Strimzi's metrics need a metrics configuration on the Kafka cluster and are left out. `deploy/alloy/config.alloy` became `process.alloy` (shared) plus `compose/docker.alloy` and `kubernetes/pods.alloy`; Alloy combines a folder's files, so compose mounts them into `/etc/alloy.d` (the image's `/etc/alloy` holds an example config). The DaemonSet reads logs through the API server (`loki.source.kubernetes`, no host path), each pod for its own node. `deploy/loki` and `deploy/alloy` get a `kustomization.yaml` like `deploy/grafana`'s. The Flux Kustomization `observability` follows `infra-configs` (Grafana's admin login is an `ExternalSecret`); the apps don't wait for it. Step 1 and the rule count are `scripts/k8s/observability-check.sh` (`make k8s-observability-check`, nightly, before the smokes); step 2 is nightly-local's jobs `compose-events` (a compose stack of GHCR's main images, the cluster's) and `event-parity`, comparing the `(service, event, level)` sets of the five core services; step 3 is `smoke-console`, which requires the signals when the cluster has `observability`.)*

#### Task K3.9: The leader test (§16 R1)

**Files:** `scripts/k8s/leader-once.sh` (in `make k8s-smoke` from now on): two replicas of ledger-worker, iam-api, payout-adapter and MOM; after two job intervals, Loki shows exactly one `app.leader` `state=acquired` per `job` without a `released` between; then kill the leader pod and expect exactly one new `acquired` per job within `AcquireEvery` + 5 s.

- [ ] **Step 1:** PASS on kind with direct Postgres connections.
- [ ] **Step 2:** Mutation (Review Focus 2): a CNPG `Pooler` in transaction mode in front of ledger-worker; the test fails with two `acquired` for one job.
- [ ] **Step 3:** Commit `test(k8s): one leader per job across replicas`.

*(plan, K3.9: `scripts/k8s/leader-once.sh` reads each pod's log with kubectl, not Loki: the pod isn't a Loki label (K3.8 keeps the stream labels to level, service, namespace and container), and kind-e2e's core job has no observability stack. "After two job intervals" becomes a fixed `STABLE` wait of 20 s: the intervals run from 200 ms (MOM's router) to 24 h (the archiver), while a follower retries the lock every `AcquireEvery` (5 s), so 20 s gives it four tries to take a job twice. The leader is killed with SIGKILL (`--grace-period=0 --force`), so nothing is released by the process: Postgres frees the lock when the connection closes. The local overlays keep one replica each; the script scales to 2 for its run, with Flux suspended on `apps-core` and `apps-money-out`, and puts both back after.)*

**End of K3:** regression gate, summary (including the delivery timeline from K3.5), go-ahead.

### K4: Zones

#### Task K4.1: Namespaces, zone nodes, Pod Security

**Files:** namespaces `edge`, `core`, `money-out`, `data`, `observability` with `pod-security.kubernetes.io/enforce: restricted` (§12.5); tolerations and node affinity per zone (§5.2, §11.2); the data node takes data workloads only.

- [ ] **Step 1:** `kubectl get pods -A -o wide`: every pod on its zone's node; nothing else on the data or DMZ nodes.
- [ ] **Step 2:** A privileged pod in `core` is refused by Pod Security (dry-run server side).
- [ ] **Step 3:** Commit `feat(k8s): zone namespaces, nodes and Pod Security restricted`.

#### Task K4.2: Default deny and the allowed flows

**Files:** `deploy/k8s/base/policies/`: `default-deny` in each zone namespace; one NetworkPolicy per row of §11.3, first by namespace, then narrowed to pod selectors (the TRD's second step); DNS allowed everywhere; the `money-out` egress limited to the `partners` namespace (until K5.3).

- [ ] **Step 1:** `make k8s-smoke`, `make k8s-e2e-money-out`, `make check-alerts`, the leader test: all green with policies on (a missing flow shows up here).
- [ ] **Step 2:** Commit `feat(k8s): default-deny and the allowed flows`.

#### Task K4.3: Negative tests

**Files:** `deploy/k8s/tests/negative/`: one Job per row of §11.6 (a `curl` or `nc` with a 5 s timeout that succeeds only when the connection fails; the Gateway rows check `404` or no route); `make k8s-negative`; run by `kind-e2e.yml` on PRs.

- [ ] **Step 1:** All rows PASS.
- [ ] **Step 2:** Mutation (Review Focus 4): delete `default-deny` in `data`; the `edge → Postgres` and `data → outside` rows fail.
- [ ] **Step 3:** Commit `test(k8s): network zone negative tests in CI`.

#### Task K4.4: Flux tenants and CODEOWNERS

**Files:** `platform/clusters/local/`: per zone a ServiceAccount `deployer` with a Role in its namespace only and the zone's Kustomization running as it (§7.4); platform Kustomizations keep Flux's account. `CODEOWNERS` entries per zone directory under `deploy/k8s/` and `platform/`. `scripts/k8s/tenant-confined.sh`: a test commit to the money-out overlay that adds a ConfigMap in `core`; the Kustomization fails with a forbidden error and nothing is created.

- [ ] **Step 1:** `tenant-confined` PASS; `kubectl auth can-i --as system:serviceaccount:money-out:deployer create deployments -n core` says `no`.
- [ ] **Step 2:** Mutation (Review Focus 5): bind the deployer to `cluster-admin`; the test fails.
- [ ] **Step 3:** Commit `feat: Flux tenants per zone and CODEOWNERS`.

#### Task K4.5: Kyverno admission

**Files:** Kyverno HelmRelease in `platform/infrastructure/controllers/`; `deploy/k8s/policies/kyverno/`: `verify-ledger-images` (§12.5, the field checked against the pinned Kyverno version), `require-requests-limits`, `disallow-latest`, `generate-default-deny` for new namespaces; `overlays/ci` patches the image rule to `Audit` (amendment 4); `deploy/k8s/policies/tests/` for `kyverno test` in `make k8s-lint`.

- [ ] **Step 1:** `kyverno test` PASS (each rule has a passing and a failing resource).
- [ ] **Step 2:** On the Mac's `local` overlay: an unsigned image pushed to `ghcr.io/dydanz/…-test` is refused in `core` (`unsigned-image-refused`); a `:latest` image refused; a pod without limits refused; a new namespace gets `default-deny`.
- [ ] **Step 3:** Mutation: set the image rule to `Audit` in `local`; `unsigned-image-refused` fails.
- [ ] **Step 4:** Commit `feat: admission accepts only signed images with limits`.

**End of K4:** regression gate, summary, go-ahead.

### K5: Identity and egress

#### Task K5.1: Istio ambient

**Files:** `platform/infrastructure/`: HelmReleases `base`, `istiod`, `cni`, `ztunnel` (ambient profile) in `istio-system`; zone namespaces labelled `istio.io/dataplane-mode: ambient`; `PeerAuthentication` STRICT mesh-wide. A check that kindnet's network policies and istio-cni work together on the pinned versions (documented incompatibilities are read first).

- [ ] **Step 1:** Everything from the K4 gate still green; `istioctl ztunnel-config workloads` lists every app pod with `HBONE`.
- [ ] **Step 2:** A plaintext call from a pod outside the mesh to ledger-api is refused.
- [ ] **Step 3:** Commit `feat: Istio ambient mTLS for the app zones`.

*(plan, K5.1, from the probe on PR #264: the charts come from Istio's HTTP repository `https://blob.istio.io/istio-release/charts`, as its OCI charts on gcr.io refuse anonymous pulls. The zones in the mesh are `core` and `money-out` (their tenant Namespaces carry the label in Git: Flux removes one set by hand); `data`, `observability` and `partners` stay out. Under ambient a call between meshed pods is HBONE on the callee's port 15008, so the K4 NetworkPolicies list 15008 next to each app port, for the same peers; per-port control moves to K5.2's AuthorizationPolicies. The Gateways become Istio's (GatewayClass `istio`: Envoy pods in `edge` on the dmz node, in the mesh, behind a LoadBalancer Service that cloud-provider-kind serves), so TRD §12.3's Gateway identities exist and STRICT covers the last hop; the component `kind-node-network` goes, and `edge` admits the kind network on port 80. `istio-system` has its own NetworkPolicies, since Kyverno's generated default-deny may land there. Step 2 runs as `make k8s-ambient`: the plaintext probe is one the NetworkPolicies admit, so the refusal is mutual TLS's (a reset, not a timeout). The negative tests' probes opt out of the mesh: inside it, a connection is first accepted by the pod's own ztunnel.)*

#### Task K5.2: AuthorizationPolicies

**Files:** waypoints for `core` and `money-out`; `AuthorizationPolicy` per row of §12.3 (ledger-api's callers by ServiceAccount and path, the bank middlewares for MOM only and the `partner` Gateway on `/callbacks/bank-c`, iam-api for the `public` Gateway and ledger-console); negative Jobs: fraud-engine's identity calling a debit path, a pod with the console's identity calling a bank middleware.

- [ ] **Step 1:** Positive paths: all suites green. Negative: `403 RBAC: access denied` for each wrong identity.
- [ ] **Step 2:** Mutation: allow `*` on ledger-api; the fraud-engine negative test fails.
- [ ] **Step 3:** Commit `feat(k8s): per-identity authorization between services`.

*(plan, K5.2: the waypoints are the platform's, in `infra-configs` (`platform/infrastructure/configs/local/waypoints.yaml`), since a tenant allowed to create Gateways could create an Istio Gateway, a load balancer; the tenants may write AuthorizationPolicies in their namespace. With them comes `waypoint-only`, a namespace-wide policy that ztunnel alone applies: only the waypoint's identity reaches a pod, so no call goes around the waypoint. The NetworkPolicies follow the waypoint: callers reach the waypoint, the waypoint the pods, the pods admit only it. The negative tests are not Jobs but `make k8s-authz`: every call of `scripts/k8s/authz.yaml` (42, allowed and denied, the plan's two among them) from a k6 pod running as the caller's ServiceAccount, with NetworkPolicies added for the run so the waypoint is what refuses; `scripts/k8s/authz.py` checks the same calls against the rendered policies in `make k8s-lint`. Deviations from §12.3: ledger-console may also open, credit and debit accounts (its demo actions, on while `CONSOLE_DEMO_ACTIONS` is true); payout-adapter gets no reads (its code makes none); ledger-console's own callers (the `ops` Gateway) and the local load client are listed too.)*

#### Task K5.3: Partner network and the egress gateway

**Files:** the `kind-cluster` module creates the Docker network `partners` and connects only the DMZ node (§11.5); bank-sim-a…d as plain containers on it (Terraform `docker_container`, image `ghcr.io/dydanz/bank-simulator`, keys from the seed secrets); the egress gateway in `edge` allowing the four bank endpoints only; the `money-out` egress policy now to the egress gateway only; `deploy/k8s/partners-sim/` removed; the bank-sim-c callback goes to the `partner` Gateway's published port.

- [ ] **Step 1:** The verification the TRD calls out: from a pod on the app node, `curl` to bank-sim-a fails; from the egress gateway it works. On Docker Desktop on the Mac, not only on the runner.
- [ ] **Step 2:** `make k8s-e2e-money-out` green (bank C's async callback included).
- [ ] **Step 3:** If Docker Desktop's VM routing lets the app node reach `partners` anyway, the finding is written into §11.5 and the zone falls back to policy-only isolation for the laptop; this is reported, not hidden.
- [ ] **Step 4:** Commit `feat: bank traffic only through the egress gateway, partners outside the cluster`.

*(plan, K5.3, from the probe on PR #271: GitHub's runner Docker isolates bridge networks as §11.5 expects (the app and control-plane nodes time out to the partner subnet, the dmz node reaches it). The Terraform module `kind-cluster` creates the network `partners` (172.29.0.0/24, labelled as the cluster's so `kind delete` and `leftovers.sh` see it) and connects the dmz node at a fixed address; a new module `partner-banks` runs bank-sim-a…d as `docker_container`s at fixed addresses, with host ports on 127.0.0.1 for the e2e suite, only when `money_out` is on. The sims are not image-automated (they are no longer the cluster's), and bank A's public key is the one file copied out of the seed secrets. The egress gateway is an Istio waypoint `egress` in `edge`, placed on the dmz node like the Gateways; each bank is a `ServiceEntry` `bank-sim-x.partners.internal` (`MESH_EXTERNAL`, `STATIC` at the sim's address, labelled to use the waypoint), and an `AuthorizationPolicy` per ServiceEntry admits only that bank's middleware. The bank middlewares call the banks by these names, and their NetworkPolicy now allows only the egress waypoint; the waypoint's own allows only the partner range on the sims' port. The sims' addresses reach the manifests as Flux runtime variables (`partner_cidr`, `partner_dmz_ip`, `bank_sim_x_ip`), with TEST-NET defaults. bank-sim-c's callback doesn't use cloud-provider-kind's published port (bound on the host's 0.0.0.0 at a port that changes every run): the `partner` Gateway's Service gets a fixed NodePort, 31880, through its `parametersRef` ConfigMap, and the callback is `http://<dmz node's partner address>:31880/callbacks/bank-c`, the way a real bank reaches a public endpoint. Step 1 runs as `make k8s-egress` (in `kind-e2e` core, the money-out job and the nightly): the network and its one node, the waypoint on the dmz node, every ServiceEntry bound and pointing at its sim, then calls from k6 pods running as each caller's ServiceAccount (the right middleware gets its bank, any other identity is refused, the bank's direct address times out, a pod outside the mesh can't resolve the name) and from the partner network (the NodePort answers on the dmz node only). The negative rows of K4.3 aim at bank-sim-a's address outside the cluster. Docker Desktop on the Mac is checked at the end-of-K5 gate.)*

*(plan, K5.3, after the end-of-K5 gate on the Mac: Docker Desktop (Engine 29.10.2) lets every network reach a container's published port directly, so `make k8s-egress` failed while the simulators published their host ports. They are published now only with the ci overlay, for the e2e suite. The local overlay keeps the partner network closed on the Mac too. With the ci overlay on the Mac, isolation rests on the NetworkPolicies (TRD §11.5).)*

#### Task K5.4: Backups and a timed restore

**Files:** CNPG `ScheduledBackup` and `ObjectStore` (barman-cloud plugin) to a versitygw bucket; `scripts/k8s/restore-drill.sh`: write known transactions, back up, delete the cluster (prune off, so by hand), restore into a new cluster, restart ledger-worker (the reconciler runs a full sweep when it gains leadership) and compare balances and its `ledger.reconcile` summary.

- [ ] **Step 1:** Restore time recorded; the reconciler reports 0 mismatches; balances equal before and after.
- [ ] **Step 2:** Commit `feat(k8s): Postgres backups and a timed restore drill`.

*(plan, K5.4: the backups go through CloudNativePG's Barman Cloud plugin (CNPG-I; chart 0.9.0, plugin v0.16.0, in `cnpg-system`), which replaces the in-tree `barmanObjectStore`. versitygw makes the bucket `pg-backups` at start. The drill restores into a new Cluster under the old name rather than another name: the apps' Services and Secrets keep working, and Git's Cluster is applied back over it once checked, so Flux takes it over again. Same name and same archive place means a new timeline over the old WAL, so CNPG's empty-archive check is skipped for the restore (`cnpg.io/skipEmptyWalArchiveCheck`). "Prune off" is Flux's `data` Kustomization suspended, as it would recreate an empty ledger-pg. Besides balances and the reconciler, the drill compares the row count, sum and md5 of six tables read twice around an archived WAL switch, and writes one account after the base backup so the WAL archive is tested too. It runs in nightly-local, after `k8s-egress`. Two mutations broke nothing, and the drill rightly passed them. `isWALArchiver: false`: CloudNativePG archives WAL through every enabled plugin, to keep the old API working, so the flag only decides whether a missing plugin stops the instance. A bucket that doesn't exist: barman-cloud creates it, and the restore reads the same `ObjectStore`. The mutation that counts is the wrong secret key, as after a key rotation that missed the backups: every WAL upload is refused, and the drill fails at its first step (#277).)*

#### Task K5.5: Chaos drills on Kubernetes

**Files:** `scripts/chaos/` gains `RUNTIME=k8s`: the four C§3 faults as pod deletes and scale-to-zero (`redis`, `kafka` broker pod, `postgres` primary, `worker` leader), plus a node drain of the app node; results in `chaos-results/k8s-<run>-<fault>/`.

- [ ] **Step 1:** Each drill's verdict per C§2 (PASS/FAIL/INVALID), next to the compose numbers from C§5; differences explained (for example CNPG's failover with one instance is a restart, not a promotion).
- [ ] **Step 2:** Commit `test: chaos drills on Kubernetes`.

*(plan, K5.5: `RUNTIME=k8s` hands `scripts/chaos/run.sh` over to `scripts/chaos/run-k8s.sh`, and `make k8s-chaos` runs all five drills. They use the same client, samples and checks as compose. The faults are Kubernetes ones: Redis scaled to 0; the Kafka broker pod removed, with Strimzi paused and its StrimziPodSet deleted (a pod delete alone would be recreated at once); the CNPG primary's and the outbox_relay leader's containers killed with SIGKILL through `crictl` on their node (a `kubectl delete pod` would be a graceful stop, not compose's `kill`); the app node drained with `--disable-eviction`, its pods deleted as when a node is lost. Flux is suspended on the Kustomizations the drill changes (the ResourceSet's and kustomize-controller's skip annotations, then `suspend`), and each one is Ready at its new generation before the next drill starts. Kafka is read from outside the cluster by `scripts/chaos/kafkaread` through the `host` NodePort listener, since a CLI inside the broker's container shares its memory limit. CI runs the drills in kind-e2e's `chaos` job, only when it is dispatched with `job=chaos`: they take about 22 minutes and need a cluster of their own. On kind the client backs off with jitter (1 to 16 s) and k6 lets every request finish: with 1 s retries, the drain's burst kept ledger-api overloaded for minutes (C§6.5, fixed in #280 by a cap on ledger-api's requests in flight, which the drain now checks). All five pass (run 51046021632); the verdicts and the differences from compose are in C§5.)*

#### Task K5.6: Upgrade drills

- [ ] **Step 1:** Flux: bump the `FluxInstance` distribution in Git; controllers upgrade, every Kustomization stays `Ready`, no app pod restarts.
- [ ] **Step 2:** kind node image: kind can't upgrade nodes in place, so the drill is backup → `make k8s-down` → bump the image digest → `make k8s-up` → restore (K5.4) → suites green; time recorded.
- [ ] **Step 3:** An operator upgrade (CNPG minor) through Renovate's PR, with the instance's rolling restart observed.
- [ ] **Step 4:** Commit `docs(k8s): upgrade drills and results`.

*(plan, K5.6: one drill, `make k8s-upgrade-drill` (`scripts/k8s/upgrade-drill.sh`), in kind-e2e's dispatch-only `upgrade` job.

**How it works.** The cluster is built from an older Git ref: `upgrade_from`, with that ref's Flux version as the bootstrap's (`make k8s-up FLUX_VERSION=`), and `node_image_from`. The drill then moves Flux's ref (`flux-runtime-info`'s `sync_ref`) to the dispatched one, as a merge moves `main`. The recorded run starts on the branch `test/k5-6-upgrade-from`, whose only change is the two older pins.

**The steps run 1, 3, 2:**
- **Flux.** The CloudNativePG chart's `OCIRepository` is held with kustomize-controller's skip annotation: a suspended Kustomization holds every Kustomization that depends on it.
- **CloudNativePG.** The chart is released.
- **The node image.** kind can't upgrade nodes in place, so this is a new cluster. `restore-drill.sh` gets `PHASE=export|import`, and `scripts/k8s/s3mirror` carries the bucket's backups across, because archive-store's volume goes with the old cluster.

**No Renovate PR.** The Renovate app isn't installed on the repository (no Renovate PR exists), so step 3's upgrade is the same change Renovate makes, the chart's `OCIRepository` tag. The drill takes any ref, so a Renovate PR can be drilled once the app is installed (`upgrade_from=refs/heads/main`).

**Run [51077223718](https://github.com/dydanz/fintech-ledger-playground/actions/runs/51077223718):**
- **Flux** v2.9.6 → v2.10.2 in 27 s, every Kustomization Ready in 92 s, no app pod restarted.
- **CloudNativePG** 1.30.2 → 1.31.0: ledger-pg's instance restarted by the operator, Ready in 207 s, archiving, `smoke-ledger` fine, no app pod restarted. Of those 207 s, 183 s are the old instance's smart shutdown: 180 s by default before CNPG 1.31, 0 from 1.31 on (`smartShutdownTimeout`).
- **kind node** v1.36.4 → v1.37.0 in 544 s: export 52 s, down 38 s, up 150 s, Flux's chain 222 s, then restore and checks 82 s (restore 38 s). The state was the same, both accounts were there, the full reconcile found 0 mismatches, and the smokes passed.)*

#### Task K5.7: Argo CD on a second cluster (learning)

**Files:** `platform/terraform/envs/local-argo/` (a second kind cluster, no Flux); Argo CD from its Helm chart; one `Application` per app overlay (§7.1); a short comparison in `platform/docs/argo-vs-flux.md` (sync model, tenancy, image automation, what we'd lose).

- [ ] **Step 1:** The core overlay syncs and `make k8s-smoke` passes against the second cluster.
- [ ] **Step 2:** Commit `docs: Argo CD on a second cluster, compared`.

*(plan, K5.7, as built:*

*Pieces.*
- *`envs/local-argo`: the kind cluster `ledger-argo`, the local secret store and the module `argocd-bootstrap` (`make k8s-argo-up`, `make k8s-argo-down`). It can run beside `envs/local`'s cluster.*
- *`argocd-bootstrap`: the argo-cd chart 10.20.13 (Argo CD v3.6.7), then the platform's account, the AppProject `platform` and the root Application, which follows `platform/clusters/local-argo`.*

*Scope. More than "one Application per app overlay": Flux's whole chain up to apps-core, because the core overlay needs the operators, the policies and the platform config.*
- *The operators are generated from Flux's HelmReleases (`scripts/k8s/argo-apps.py`), with sync waves from `dependsOn`.*
- *The rest are Applications on Flux's paths: tenants, istio-system's NetworkPolicies, policies, infra-configs, data, migrations and apps-core.*

*Three additions that Flux doesn't need:*
- *a Config Management Plugin for Flux's `${name:=default}` substitution;*
- *the `Application` health check, so the waves wait;*
- *sync impersonation as each zone's `deployer`, with an AppProject per zone.*

*Not deployed there: money-out, observability, image automation.*

*Checks.*
- *`make k8s-argo-check` (`scripts/k8s/argo-check.sh`):*
  - *every Application is Synced and Healthy;*
  - *no wave started before the waves before it were Healthy;*
  - *the migration Jobs finished before apps-core's first Deployment;*
  - *a ResourceQuota in core is refused for core's deployer, and another namespace is refused by the project.*
- *Then the smokes with `LEADER=0`: Argo CD's self-heal would undo the leader test's scaling.*
- *`make k8s-lint` renders the cluster offline (`scripts/k8s/argo-render.py`) and tests the plugin.*
- *CI: kind-e2e's dispatch-only job `argo`.*

*The comparison: `platform/docs/argo-vs-flux.md`.)*

*(plan, K5.7, after the end-of-K5 gate: the `Application` health check also waits for Synced and for no sync running. Argo CD leaves resources that aren't live yet out of an Application's health, so `migrations` was Healthy for a second after its sync, and on the Mac apps-core started before the migration Jobs completed (`make k8s-argo-check`, twice). A Go test, `platform/terraform/modules/argocd-bootstrap/health_test.go`, runs the check the way Argo CD does.)*

#### Task K5.8: Flagger canary (optional)

Only if you want it; it doesn't gate K5. Flagger over Gateway API for ledger-api, with analysis on a Loki recording rule of the 5xx rate from `http_request` (§13.5), because the services export no request metrics yet.

**End of K5:** regression gate, summary, go-ahead.

### K6: Cloud code, plan-only

No cloud account is used: every check runs against mock providers or renders manifests.

#### Task K6.1: GCP modules

**Files:** `platform/terraform/modules/`: `network-gcp`, `gke-cluster` (wraps `terraform-google-modules/kubernetes-engine`: Standard, zonal, private nodes, Workload Identity, Dataplane V2, one node pool per zone with taint and network tag), `data-gcp` (Cloud SQL Postgres 17 private IP with deletion protection, the archive bucket, Secret Manager secrets), `ci-oidc-gcp` (Workload Identity Federation for GitHub, one service account per workflow); `platform/terraform/tests/*_gcp.tftest.hcl` with the §6.4 assertions.

- [ ] **Step 1: Tests first:** `no_public_ips`, `api_not_open_to_world`, `workload_identity_on`, `deletion_protection_on`, `zone_pools_tainted_and_tagged`, `ci_identity_main_only` (the attribute condition names this repository, `refs/heads/main` and the `cloud` environment).
- [ ] **Step 2–4:** FAIL, implement, PASS; `tflint` with the Google ruleset and `trivy config` clean (or each finding justified in a `.trivyignore` entry with a reason).
- [ ] **Step 5:** Mutation: drop the branch condition in `ci-oidc-gcp`; `ci_identity_main_only` fails.
- [ ] **Step 6:** Commit `feat(terraform): GCP modules, plan-only`.

*(plan, K6.1, as built: `gke-cluster` is written with the provider's own resources instead of wrapping `terraform-google-modules/kubernetes-engine`, whose outputs don't show what the tests must assert; TRD §6.2 has the reasons for it, for the pod range per zone and for the missing NAT of the data zone. The test files are `network_gcp`, `gke_cluster_gcp`, `data_gcp` and `ci_oidc_gcp`; the six named assertions are runs in them. Secret values are ephemeral inputs written with write-only arguments, so Postgres' password is in neither the state nor a plan file; `money-out-keys` is made empty, its keys are added by hand (TRD §10). The archive bucket's retention policy is locked by default and can't be unlocked, so an environment meant to be destroyed the same day must turn the lock off (K6.3). The cloud modules don't trigger the kind workflows.)*

#### Task K6.2: AWS modules

Same shape: `network-aws`, `eks-cluster` (wraps `terraform-aws-modules/eks`; node groups per zone in their own subnets and security groups, Pod Identity agent, VPC CNI network policy), `data-aws` (RDS Postgres 17, the archive bucket with Object Lock in compliance mode: the TRD's §6.4 example test, Secrets Manager), `ci-oidc-aws` (trust limited to `repo:dydanz/…:ref:refs/heads/main` and the `cloud` environment). Tests and mutations as K6.1. Commit `feat(terraform): AWS modules, plan-only`.

*(plan, K6.2, as built: `eks-cluster` is written with the provider's own resources, as `gke-cluster`; TRD §6.2 has the reasons and what differs from GCP. The CI roles' `sub` names the environment, not the ref, because that is what GitHub puts there for a job with an environment; the ref is its own condition. RDS can't make `money_out` (K6.4 does). `ledger-worker`'s Pod Identity role exists, and the archiver, which only took a static access key, uses it since #293 (an application change of its own, approved apart from this plan; K6.4 wires it). Compliance mode can't be turned off, so an environment for a day sets a retention of 1 day (K6.3).)*

#### Task K6.3: Cloud environments and the state bootstrap

**Files:** `platform/terraform/envs/bootstrap-gcp`, `envs/bootstrap-aws` (state bucket, versioned, and the CI identity; local state, applied once by hand in K7); `envs/gcp-dev`, `envs/aws-dev` (GCS / S3 backends with partial configuration, so CI runs `init -backend=false` and `validate`; regions Jakarta, Q12). Commit `feat(terraform): cloud environments and state bootstrap`.

*(plan, K6.3, as built: TRD §6.3 has the choices. `modules/app-env` is new: the services' secrets, random and ephemeral, with the keys `scripts/k8s/secret-classes.py` compares with the local store's. Flux isn't in `gcp-dev` or `aws-dev`, since CI applies them; its own root comes with the cluster definitions in K6.4. `tests/envs_gcp` and `tests/envs_aws` plan the four new roots whole.)*

#### Task K6.4: `gke` and `eks` overlays and clusters

**Files:** `deploy/k8s/overlays/{gke,eks}/` (GatewayClass and Gateway annotations: external `public`, internal `ops`, source-allowlisted `partner`; workload-identity annotations on the ServiceAccounts of ledger-worker, ESO and CNPG backups; Postgres endpoints for Cloud SQL / RDS per Q4; `ARCHIVE_CREATE_BUCKET=false`); `platform/infrastructure/configs/{gke,eks}/` (`ClusterSecretStore` for Secret Manager / Secrets Manager), `platform/clusters/gke-dev/`, `platform/clusters/eks-dev/` (image digests pinned in each, changed only by PR).

- [ ] **Step 1:** `make k8s-lint` renders and validates all three overlays, with and without money-out; `make k8s-lint` also renders every `platform/clusters/*`. The diff between `local` and `gke` overlays is limited to the §3 P3 list (a script prints the kinds that differ; anything else fails).
- [ ] **Step 2:** Commit `feat(k8s): GKE and EKS overlays and cluster definitions`.

*(plan, K6.4, as built: the Gateways are Istio's in the cloud too (TRD §5.4), so what changes is the load balancer behind each. No workload-identity annotations (both clouds bind by name). On EKS the archive is the S3 bucket, with ledger-worker's Pod Identity, `ARCHIVE_CREATE_BUCKET=false` and an S3 endpoint in the VPC (TRD §6.2), and there is no versitygw; on GKE it stays in the cluster (Q5). The two clusters share `platform/clusters/cloud`. money-out has its overlays and Kustomizations, rendered by the lint, but no cloud cluster lists it: there are no banks to call. `scripts/k8s/cloud.py` holds the differences by object and path, each with its reason; beside P3's list it needs two more groups, what only the laptop has and what the cluster itself is (TRD §15). `envs/cloud-flux` is the Flux root K6.3 left for here.)*

#### Task K6.5: Cloud workflows, off

**Files:** `.github/workflows/cloud-plan-apply.yml` (paths `platform/terraform/**`) (OIDC to WIF or an IAM role; `plan` on PR posted as a comment; `apply` on merge behind the `cloud` environment with a required reviewer), `cloud-destroy.yml` (scheduled, the safety net, §15), `drift.yml` (nightly `plan -detailed-exitcode`); `images.yml` gains a job that opens a PR with the new digests for `platform/clusters/{gke,eks}-dev` (with a GitHub App token, because a PR opened with `GITHUB_TOKEN` runs no workflows); all guarded by `vars.CLOUD_ENABLED == 'true'`, unset.

- [ ] **Step 1:** With the variable unset, every cloud job is skipped (run log shows `skipped`), and `actionlint` passes.
- [ ] **Step 2:** Commit `ci: cloud plan, apply and destroy workflows, disabled`.

*(plan, K6.5, as built: TRD §13.7 has the choices. The plan isn't posted on the pull request but shown before the approval, since a pull request gets no cloud identity. `modules/ci-oidc-*` bind an identity to a workflow and a GitHub environment, and the bootstraps have a fourth, `plan`. `tests/envs_gcp` and `tests/envs_aws` check that the workflows and the trust name the same environments and that every cloud job has the guard. platform/README.md lists what K7 sets up before turning them on.)*

**End of K6:** regression gate, summary, and the "every PR proves all three environments render and plan" check shown on a real PR.

### K7: Cloud day

Nothing here runs without your explicit go-ahead for that session, a budget alert in place, and a plan to destroy the same day (§15).

#### Task K7.1: Runbook

**Files:** `platform/docs/cloud-day.md`: prerequisites (account, billing, budget alerts at 50 / 90 / 100 % of a set amount, the free credits checked on the day), bootstrap stack apply, `CLOUD_ENABLED`, first `apply` of `gcp-dev` or `aws-dev`, Flux takes over, the smokes through the external Gateway, destroy, and a "what's left" check (billing console and `gcloud`/`aws` listing commands). A section for §6.5's expected first-day failures (APIs not enabled, quotas, org policies, IAM propagation) with what to record.

#### Task K7.2: One cloud session per provider

- [ ] **Step 1:** On your go-ahead: follow the runbook for one provider; `make k8s-smoke` against the cloud Gateway.
- [ ] **Step 2:** Destroy; the "what's left" check is empty; the bill for the day recorded.
- [ ] **Step 3:** What the mocks didn't catch becomes new mock assertions (§6.5) in a follow-up PR.

**End of K7:** the programme summary on the issues, and a stop.

---

## 4. Risks

| Risk | Mitigation |
| :--- | :--- |
| The Mac can't hold the full stack (R8) | K1.4 measures before anything is added; money-out, Istio and the monitoring stack are optional per overlay; images built one at a time (`make images`) |
| cloud-provider-kind (alpha, R6) misbehaves on Docker Desktop | Container mode first, the `sudo` host process as fallback (amendment 6); Gateways are also reachable by port-forward, so the smokes don't depend on it |
| Platform add-ons need hosts the cloud sessions can't reach | Cluster runs on runners and the Mac from K3; or `quay.io` and the chart hosts added to the environment allowlist (§2) |
| The kind e2e is too slow for PRs (the compose e2e has hit 45 min) | Core only on PRs with 6 images (K1.5's 20 min budget); money-out nightly; images cached between runs |
| Docker Desktop's networking defeats the partner network (§11.5) | Tested on the Mac in K5.3 step 1; a failure is written into the TRD, and the laptop falls back to policy-only isolation. *(Happened for published ports only, at the end-of-K5 gate: the simulators publish none outside the e2e suite.)* |
| Two descriptions of the stack drift (R13) | The parity check (K1.3) and the same scripts on both runtimes (amendment 5) |
| A component upgrade breaks the cluster | Renovate PRs with evidence; the nightly apply and destroy; K5.6's drills |
| Cloud cost by accident | No cloud code applies before K7; the workflows are off behind `CLOUD_ENABLED`; scheduled destroy; budget alerts before the first apply |
| The programme is long and part-time | Each phase stands alone: K1 gives signed multi-arch images and the stack on kind; K2 a reproducible cluster; K3 hands-free delivery; K4 and K5 the security story; K6 cloud readiness without spending |
