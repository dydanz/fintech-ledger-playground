# TRD: Platform: IaC, Kubernetes and GitOps (local first, GKE/EKS ready)

| | |
| :--- | :--- |
| **Status** | **Proposed 2026-12-13.** Nothing is built. The [development plan](<2026-12-15 Development Plan - Platform, IaC & GitOps.md>) (2026-12-15) takes every §18 recommendation as accepted and amends this TRD where marked *(plan)*. |
| **Date** | 2026-12-13 |
| **Scope** | How the existing services are built, deployed, secured and run on Kubernetes: first on an Apple Silicon Mac at no cost, later on GKE or EKS from the same code. No change to application behaviour, APIs or log events. |
| **Builds on** | [Ledger TRD](<2026-11-06 TRD - Immutable Ledger & Event-Sourced Balance System.md>) (`L§`; §12 is today's compose deployment), [IAM TRD](<2026-12-05 TRD - IAM (AuthN, AuthZ & Accountability).md>) §6.4 (Redis ACL users), [Money-Out TRD](<money-out/2026-11-25 TRD - Money-Out Bank Transfer.md>) and [ADR-002](money-out/adr/002-signing.md) (request signing), [Operations Guide](<2026-11-10 Operations Guide.md>), [Chaos Runbook](<2026-11-09 Chaos Runbook - Immutable Ledger.md>) |
| **Logging rules** | `.claude/rules/observability-logging.md`. Unchanged: the platform adds no application events (§14). |

## Contents

1. [What exists today](#1-what-exists-today)
2. [Goals and non-goals](#2-goals-and-non-goals)
3. [Principles](#3-principles)
4. [Architecture overview](#4-architecture-overview)
5. [Local environment](#5-local-environment)
6. [Infrastructure as code](#6-infrastructure-as-code)
7. [GitOps](#7-gitops)
8. [Packaging the services](#8-packaging-the-services)
9. [Data services](#9-data-services)
10. [Secrets](#10-secrets)
11. [Network zones](#11-network-zones)
12. [Identity and access](#12-identity-and-access)
13. [CI/CD](#13-cicd)
14. [Observability](#14-observability)
15. [Cloud mapping and cost](#15-cloud-mapping-and-cost)
16. [Risks and known gaps](#16-risks-and-known-gaps)
17. [Delivery plan](#17-delivery-plan)
18. [Open questions](#18-open-questions)
19. [Testing](#19-testing)
- [Appendix A: Review of the first local-setup suggestion](#appendix-a-review-of-the-first-local-setup-suggestion)
- [Appendix B: Versions to pin](#appendix-b-versions-to-pin)
- [Appendix C: References](#appendix-c-references)

---

## 1. What exists today

| Area | Today | Gap |
| :--- | :--- | :--- |
| **Runtime** | `docker-compose.yml`: iam-api, ledger-api, ledger-worker, fraud-engine, ledger-console; the `money-out` profile adds payout-adapter, money-out-middleware (MOM), bank-middleware-a…d and bank-sim-a…d. Postgres 17, Redis 7.4, Kafka 4.1.0 (KRaft), versitygw (S3 with Object Lock, `L§7.8`), Loki, Alloy, Grafana. | No Kubernetes manifests. Compose is the only description of the environment. |
| **Images** | One `Dockerfile` for every binary in `cmd/`, chosen with the `CMD` build arg; `Dockerfile.console` adds the web app. Distroless static, uid 65532, a `healthcheck` subcommand in every binary. | Built locally only: not published, not signed, one architecture. |
| **Lifecycle** | `/healthz` and `/readyz` on the HTTP services. Every binary stops on SIGTERM (the bank middlewares through `internal/bankmw/run.go`). | None: ready for probes and rolling updates. |
| **Leader jobs** | `worker.Runner` elects a leader per job with a session-level `pg_try_advisory_lock` (`internal/worker/runner.go`), in ledger-worker, iam-api, payout-adapter and MOM. | Breaks behind a transaction-mode pooler (§16 R1). |
| **Schema** | golang-migrate one-shot containers (`migrate`, `migrate-payout`, `migrate-money-out`), `migrate-baseline`, and `money-out-db-init`, which creates the `money_out` database on the same server. payout-adapter uses the core database. | Ordering is compose `depends_on`. |
| **Topics** | `kafka-init` creates `ledger.events.v1` (12 partitions); `money-out-kafka-init` creates `money-out.{commands,results,core-acks,bank-events,journal}.v1`. Auto-create is off. | Imperative scripts. |
| **Secrets** | `.env` from `.env.example`: dev tokens and their hashes, the Redis ACL passwords (users `iam`, `guard`, `ledger`, `fraud`), the archive keys. `money-out-keys-init` runs `bank-simulator keygen` into a shared volume (MOM's Ed25519 pair, S:A's RSA pair). | Plain environment variables and a shared volume. |
| **Network** | One compose network. Only iam-api is published on all interfaces (`8080`); everything else binds to `127.0.0.1`. bank-sim-c calls back into bank-middleware-c (`BANK_C_CALLBACK_BASE_URL`). | Port binding is the only isolation: inside the network every container reaches every other. |
| **Logs** | Alloy collects containers labelled `logging=alloy` through the Docker socket. The `level` and `service` stream labels come from the JSON log lines (`loki.process "json"`), not from Docker. | Docker discovery only. |
| **CI** | `money-out-e2e.yml` (vet, unit tests, the compose e2e, 45 min timeout; one run has already hit it) and `lint-openapi.yml`. | No image publishing, no deployment, no infrastructure checks. |

## 2. Goals and non-goals

**Goals**
- **G1 Everything is code.** One `terraform apply` creates a cluster that configures itself from Git; `terraform destroy` removes it.
- **G2 Local first, no cost.** The whole stack runs on kind on an Apple Silicon Mac.
- **G3 Cloud ready.** The same modules and manifests target GKE or EKS. Cloud code is checked on every PR without cloud credentials. Going live is a tfvars and overlay change, not a rewrite.
- **G4 Pull-based delivery.** CI never holds cluster credentials. Flux, in the cluster, pulls desired state from Git.
- **G5 Defence in depth.** Zones (DMZ, app, data), default-deny networking, workload identity, and only signed images admitted.
- **G6 Every phase proves itself.** Each phase ends with a check that fails when the phase is broken (§17, §19).

**Non-goals (this TRD)**
- Running in the cloud now. §17 phase 7 is a runbook for when there is budget, not a commitment.
- Changing application behaviour, APIs or events. §16 lists where Kubernetes could force a change; none is needed so far.
- Replacing compose. It stays the inner loop and the CI e2e (§13.2).
- Multi-region, highly available control planes, autoscaling tuning, cost optimisation beyond "destroy when idle".
- Metrics and trace export from the services (README "Known gaps"). Separate work.

## 3. Principles

| # | Principle | Consequence |
| :--- | :--- | :--- |
| **P1** | Terraform owns what is outside the cluster, plus a one-time handoff to Flux. Flux owns everything inside. | No `helm_release` or `kubernetes_manifest` for workloads in Terraform: two owners of one object fight over drift. |
| **P2** | Local is an environment, not a toy. | `envs/local` calls modules with the same interface as the cloud environments; differences live in tfvars and overlays. |
| **P3** | Portable core, provider-specific edge. | App manifests, platform add-ons, NetworkPolicies and HTTPRoutes are identical everywhere. Only the Gateway class, the secret store, workload-identity annotations and data endpoints change per environment (§15). |
| **P4** | Build once, promote the digest. | An image is built and signed once on `main`; every environment runs that digest. Nothing is rebuilt per environment. |
| **P5** | Every boundary has a negative test. | A zone, a tenant or an admission rule is done when the thing it forbids fails in CI (§19). |
| **P6** | Upstream, maintained components only. | No Bitnami images or charts (§16 R5), no ingress-nginx (§16 R11). |

## 4. Architecture overview

### 4.1 Layers

| Layer | Owner | Same in every environment? | Local | GKE | EKS |
| :--- | :--- | :--- | :--- | :--- | :--- |
| 1. Cloud resources | Terraform | No | kind cluster, registry container | VPC, GKE, Cloud SQL, bucket, Workload Identity Federation | VPC, EKS, RDS, bucket, IAM roles |
| 2. Flux bootstrap | Terraform, one module | **Yes** | Flux Operator + `FluxInstance` | same | same |
| 3. Platform add-ons | Flux `HelmRelease`s | **Yes** (small per-env values) | CNPG, Strimzi, External Secrets, cert-manager, Kyverno, Grafana stack; Istio later | same | same |
| 4. Environment overlay | Flux, Kustomize | No | Gateway class, `ClusterSecretStore`, identity annotations, data endpoints, image tags | | |
| 5. App manifests | `deploy/k8s/` | **Yes** | Kustomize base + the money-out component | same | same |

### 4.2 Repository

**Decided 2026-12-15 (Q2):** one repository, this one. *(plan; the draft proposed two.)*

```
deploy/k8s/
  base/
    iam-api/  ledger-api/  ledger-worker/  fraud-engine/  ledger-console/
    migrations/        golang-migrate Jobs: core, payout, money-out
    kafka-topics/      Strimzi KafkaTopic resources
    routes/            HTTPRoutes: iam-api (public), ledger-console (ops)
    policies/          NetworkPolicies, PodDisruptionBudgets
  components/
    money-out/         payout-adapter, MOM, bank-middleware-a…d (= the compose profile)
  overlays/
    local/  ci/  gke/  eks/   each with one folder per zone: core/, money-out/
platform/
  terraform/
    modules/  kind-cluster/  gke-cluster/  eks-cluster/  network-gcp/  network-aws/
              data-gcp/  data-aws/  ci-oidc-gcp/  ci-oidc-aws/  flux-bootstrap/
    envs/     bootstrap-gcp/  bootstrap-aws/  local/  gcp-dev/  aws-dev/
    tests/    *.tftest.hcl
  clusters/
    local/  gke-dev/  eks-dev/         FluxInstance, zone tenants, app Kustomizations (cloud: image digests)
  infrastructure/
    controllers/                       HelmReleases: CNPG, Strimzi, ESO, cert-manager, Kyverno, Grafana stack
    configs/base/  configs/{local,gke,eks}/   Gateways, secret stores, data clusters, policies
.github/workflows/
  images.yml  k8s-manifests.yml  kind-e2e.yml  terraform.yml  nightly-local.yml  cloud-plan-apply.yml
```

Why one:
- **One change, one PR.** A service, its manifests and the infrastructure it needs change and are reviewed together; no cross-repo checkout in CI.
- **Less to run.** No second repository, no Git credential for Flux while the repository is public, free Actions minutes for every workflow.

What two repositories would have bought, and how one keeps it:
- **No CI loops.** Nothing commits to `main` but merged PRs: local image updates are Git-less (§13.3, Q6), and cloud promotion is a PR. Workflows are path-filtered, so a `platform/`-only change doesn't run the compose e2e and an app-only change doesn't run Terraform.
- **Separate permissions.** CODEOWNERS on `platform/clusters/`, `platform/terraform/` and each zone's directories (§13.8), with branch protection, if more people join.
- **Quiet reconciliation.** Flux's `GitRepository` ignores everything but `deploy/`, `config/money-out/`, `platform/clusters/` and `platform/infrastructure/`, so an app-code commit produces the same artifact and nothing reconciles.

## 5. Local environment

### 5.1 Host

- Apple Silicon (arm64). Docker Desktop or OrbStack; kind works with both.
- Memory for the Docker VM: **estimated** 12 GB for the core services and the platform, 16 GB or more with money-out, the monitoring stack and Istio. *(plan, measured in K1.4 on the Mac mini, arm64, Docker Desktop VM 11.67 GiB / 10 CPUs, kind v0.33.0)* The core services with the plain data stores (phase 1, no platform add-ons): the four kind nodes use **2.68 GiB idle** after the smokes (control plane 1.08 GiB, app node 1.13 GiB, data 0.28 GiB, dmz 0.20 GiB; plus ~0.11 GiB for cloud-provider-kind, the registry and two Gateway proxies) and **2.80 GiB** under `ledger-credits` at 50/s for 2 minutes (app node 1.26 GiB, ~27 % of a CPU). The 12 GB estimate leaves room for the platform phases; each later phase gate measures again.
- Tools are pinned in `platform/mise.toml` (Appendix B).

### 5.2 Cluster

kind v0.33, whose default node image is Kubernetes 1.37 (containerd 2.x) *(plan, K1.4: v0.33.0 was current when phase 1 started; the TRD said v0.31 / 1.35)*. One control plane and three workers, one per zone (§11). The `kind-cluster` module renders this configuration:

```yaml
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
name: ledger
nodes:
  - role: control-plane
  - role: worker                      # DMZ: gateways only
    labels: { zone: dmz }
    kubeadmConfigPatches:
      - |
        kind: JoinConfiguration
        nodeRegistration:
          taints: [{ key: zone, value: dmz, effect: NoSchedule }]
  - role: worker                      # app zone: core, money-out, observability
    labels: { zone: app }
  - role: worker                      # data zone: Postgres, Redis, Kafka, versitygw
    labels: { zone: data }
    kubeadmConfigPatches:
      - |
        kind: JoinConfiguration
        nodeRegistration:
          taints: [{ key: zone, value: data, effect: NoSchedule }]
```

After creation the module labels the app and data nodes `node.kubernetes.io/exclude-from-external-load-balancers`, so load balancers only send traffic to the DMZ node (§5.4). This is the same label GKE and EKS honour.

### 5.3 Registry

A local registry container, created by the module as kind's `kind-with-registry.sh` does: `registry:3` bound to `127.0.0.1`, attached to the `kind` network, and one containerd `hosts.toml` per node under `/etc/containerd/certs.d/`. The old `containerdConfigPatches` with `registry.mirrors` is deprecated in containerd and is not used (Appendix A).

The local registry serves the inner loop only (`docker push localhost:<port>/…`). Images built by CI come from GHCR (§13.3).

### 5.4 Load balancers and Gateway API

cloud-provider-kind plays the cloud's role:
- It watches every kind cluster for Services of type `LoadBalancer`, starts an Envoy container for each one on the `kind` network, and writes its address into the Service's status.
- On macOS the containers live inside Docker's VM, so their addresses aren't reachable from the Mac. It adds a `kindccm-…` container that publishes the port on `localhost`. It must run with `sudo` on macOS.
- It implements Gateway API (`Gateway`, `HTTPRoute`, GatewayClass `cloud-provider-kind`), passes the upstream conformance tests, and installs the Gateway API CRDs.
- It honours `node.kubernetes.io/exclude-from-external-load-balancers`.
- *(plan)* The `kind-cluster` module runs it as a container with load-balancer port mapping, so no `sudo`; the host process with `sudo` is the fallback if Docker Desktop can't publish the ports that way.
- *(plan, K5.1)* The Gateways use GatewayClass `istio`, not `cloud-provider-kind`: istiod runs each as Envoy pods in `edge` (on the dmz node), inside the mesh, so the hop to the service is mutual TLS with the Gateway's identity (§12.3), and fronts them with a LoadBalancer Service that cloud-provider-kind serves as above. cloud-provider-kind's own Gateways stay off the mesh and can't meet `STRICT`.

Limits: no internal versus external load balancer, no Service annotations, and the project calls itself very alpha. Locally we test routing and policy; cloud-only edge features (WAF, managed certificates, internal load balancers) are in the GKE and EKS overlays only.

**Decided:** Gateway API, not Ingress. The community ingress-nginx controller was retired in March 2026 and receives no fixes (§16 R11). Three Gateways, in namespace `edge`:

| Gateway | Routes | Local | Cloud |
| :--- | :--- | :--- | :--- |
| `public` | iam-api | `localhost` | External load balancer |
| `ops` | ledger-console | `localhost` | Internal load balancer, reached over VPN or IAP |
| `partner` | bank-middleware-c `/callbacks/bank-c` only | `localhost` | External, source-allowlisted to the bank |

*(plan, K6.4)* On GKE and EKS the Gateways stay Istio's, for the same reason as locally: the provider's own Gateway controllers aren't in the mesh. What changes is the Service in front of each: a network load balancer (GKE's own; on EKS the AWS Load Balancer Controller's NLB, straight to the pods), internal for `ops`, and open to one address range each for `public` and `partner`. `public` isn't open to the world while its listener is plain HTTP: that takes a hostname and a certificate, which these environments don't have.

`partner` exists because bank C calls back into the platform: inbound partner traffic enters through the DMZ like any other, never straight into the money-out namespace.

### 5.5 Inner loop

Compose stays the fastest loop for application work. For Kubernetes work: `make k8s-up` / `make k8s-down` (thin wrappers around `terraform -chdir=terraform/envs/local apply|destroy`), and `kind load docker-image` or a push to the local registry for an image under test. Tilt or Skaffold only if that gets slow (Q10).

## 6. Infrastructure as code

### 6.1 Tool

Terraform 1.7 or later, because `terraform test` supports mock providers from 1.7 (Q1: OpenTofu is the drop-in alternative). Provider versions are pinned and `.terraform.lock.hcl` is committed.

### 6.2 Modules

| Module | Local | GCP | AWS |
| :--- | :--- | :--- | :--- |
| **cluster** | `kind-cluster`: `tehcyx/kind` provider, §5.2 config, registry, cloud-provider-kind container | `gke-cluster`: wraps `terraform-google-modules/kubernetes-engine`. Standard, zonal (Q11), private nodes, Workload Identity, Dataplane V2, one node pool per zone with taints and network tags | `eks-cluster`: wraps `terraform-aws-modules/eks`. Managed node groups per zone in their own subnets and security groups, EKS Pod Identity agent add-on, network policy enabled in the VPC CNI |
| **network** | none | VPC, one subnet with secondary ranges, Cloud NAT, firewall rules by node-pool network tag | VPC; public subnets (load balancers only), private app and data subnets, NAT, security groups per zone |
| **data** | none (operators in the cluster, §9) | Cloud SQL Postgres 17 on a private IP (Q4), the archive bucket (§16 R2), Secret Manager secrets | RDS Postgres 17 (Q4), S3 archive bucket with Object Lock in compliance mode, Secrets Manager secrets |
| **ci-oidc** | none | Workload Identity Federation pool and provider for GitHub, a service account per workflow | IAM OIDC provider for GitHub, a role per workflow, trust limited to `repo:dydanz/…:ref:refs/heads/main` and the `cloud` environment |
| **flux-bootstrap** | **same in every environment** | | |

*(plan, K6.1)* The GCP modules as built:
- **`gke-cluster` uses the provider's own resources, not `terraform-google-modules/kubernetes-engine`.** A `terraform test` reads a wrapped module's outputs only, and that module outputs neither the nodes' privacy nor the pools' taints and tags, so §6.4's assertions couldn't be written against it. What we need of it is a cluster, a node pool per zone and the nodes' service account.
- **A pod range per zone.** A firewall rule's source tag matches a VM's primary address only, never the alias addresses pods have, so zones can be told apart by source range alone. Each node pool takes its zone's range. The rules are coarse, under the NetworkPolicies: nothing from `dmz` to `data` or back, only DNS, Loki, HBONE and istiod from either into `app`, and Cloud SQL's range closed to both.
- **The data zone has no NAT.** Cloud NAT serves the nodes, the `dmz` pods and the `app` pods. GKE's own SNAT is off, otherwise a data pod would leave as its node.
- **CI trust is on GitHub's claims** `repository`, `repository_id`, `repository_owner_id`, `ref` and `environment`, not on `sub`: with an environment `sub` doesn't name the branch, and this repository's `sub` has the format with ids (repositories created after 2026-07-15).

*(plan, K6.2)* The AWS modules as built:
- **`eks-cluster` uses the provider's own resources, not `terraform-aws-modules/eks`,** for `gke-cluster`'s reason: that module outputs neither who may reach the API nor the node groups' taints, subnets and security groups. The one wrapped module is `terraform-aws-modules/eks-pod-identity`, for the AWS Load Balancer Controller's policy.
- **A security group per zone holds for its pods too.** The VPC CNI gives a pod an address on its node's interface, so the zones' rules, the same as GCP's, are by security group. Nodes carry their zone's group instead of EKS's own; the module adds the rules between them and the control plane.
- **The data zone can reach the internet on 443.** A pod leaves by its node's route, and the data nodes pull images, so NAT can't be withheld from the pods alone as on GCP. Security groups allow HTTPS out of the VPC and nothing else; for the data pods the NetworkPolicies (§11.3) are the only layer that closes that too. VPC endpoints for every registry would close it at the network, at a price per hour each; not planned.
- **RDS and the control plane sit in subnets without a route out.** RDS makes one database, `auth`; `money_out` is made by a step in the cluster before the migrations (K6.4).
- **CI trust** tests `sub` as well, which AWS insists on, in both of GitHub's formats, beside `repository_id`, `repository_owner_id`, `ref`, `environment` and `workflow`.
- **The archive is reached inside the VPC.** *(K6.4)* `ledger-worker` signs in to S3 with its Pod Identity role: no access key exists. Its NetworkPolicy can't name S3's public addresses without opening 443 to everything, so `data-aws` gives S3 an interface endpoint in the subnets without a route out, for the app zone only and for the archive bucket only, billed by the hour per availability zone. It has no private DNS: image pulls, which come from S3 too, keep their way out.

`flux-bootstrap` follows Flux's own Terraform pattern: Terraform creates a namespace, temporary RBAC and a Kubernetes Job that applies Flux Operator and the `FluxInstance`, only if they are missing, plus the Git credentials. From then on Flux upgrades itself (§7.2).

### 6.3 Environments and state

| Directory | State | Purpose |
| :--- | :--- | :--- |
| `envs/local` | Local file, never shared | The laptop cluster. Also applied nightly in CI on a runner (§19). |
| `envs/bootstrap-gcp`, `envs/bootstrap-aws` | Local file, applied once by hand | The state bucket (versioned) and the CI identity. Solves "where does the state live before the state bucket exists". |
| `envs/gcp-dev`, `envs/aws-dev` | GCS / S3 backend | The cloud environments. Plan-only until there's budget. |

One directory per environment with its own tfvars; no Terraform workspaces, so what an environment is stays visible in the tree. Default regions: `asia-southeast2` (Jakarta) and `ap-southeast-3` (Jakarta) (Q12).

*(plan, K6.3)* As built:
- **No tfvars in Git.** What an environment is stands in its `main.tf`; only the project or account, who may reach the API and the switches are inputs.
- **The cloud environments don't install Flux.** `flux-bootstrap` needs the cluster's API, and CI, which applies these environments, never touches a cluster (§13.1). It gets a root of its own, applied by a person (K6.4).
- **The secrets are made in Terraform and stay out of its state** (`modules/app-env`): ephemeral random values, written with write-only arguments. The drift check needs no access to them: with a write-only value the providers don't read it back.
- **CI's reach.** On GCP `projectIamAdmin` is conditional: apply and destroy can grant the nodes' role and no other. On AWS their policy names this environment's resources, and denies them their own roles. What remains is an inline policy on a role they make, so the account holds this environment and nothing else.
- **Planned on every PR** with mock providers, whole: the environments and the bootstraps, not only the modules.

### 6.4 Testing without cloud accounts

A plan-only test normally needs credentials, because planning calls the provider's API. A mock provider answers with synthetic values instead, so module logic is tested on every PR at no cost:

```hcl
# terraform/tests/data_aws.tftest.hcl
mock_provider "aws" {}

run "archive_bucket_is_worm" {
  command = plan
  module { source = "./modules/data-aws" }
  variables { env = "test" }

  assert {
    condition     = aws_s3_bucket_object_lock_configuration.archive.rule[0].default_retention[0].mode == "COMPLIANCE"
    error_message = "the ledger archive bucket must use Object Lock in compliance mode (L§7.8)"
  }
}
```

Assertions every cloud module carries:
- nodes and databases have no public IP, and the Kubernetes API has no unrestricted public access;
- Workload Identity (GKE) or the Pod Identity agent (EKS) is on;
- deletion protection is on for databases and the archive bucket;
- each zone's node pool has its taint and its network tag or security group;
- the CI identity can only be assumed from this repo's `main` branch and `cloud` environment.

Alongside: `terraform fmt -check`, `terraform validate`, `tflint` with the Google and AWS rulesets, and `trivy config`.

Not used:
- **LocalStack.** Since release 2026.03.0 it needs an auth token to start; the free tier left is a Hobby plan for non-commercial use, and EKS emulation has been a paid feature. GKE has no emulator at all. Mocks plus kind cover what we need.

### 6.5 What mocks can't prove

The first real apply will surface what no mock knows: APIs not enabled, quotas, organisation policies, IAM propagation delays, provider defaults that differ from the docs. Phase 7 budgets the first cloud day for exactly these.

*(plan, K6.4)* The manifests have theirs. Rendered and checked against schemas only, to look at first on the first cluster:
- **GKE:** whether Dataplane V2 lets a pod reach the API server through a NetworkPolicy that names the nodes' range; whether the control plane reaches the operators' admission webhooks, whose ports GKE's own firewall rule doesn't open; Istio's CNI plugin next to Google's.
- **EKS:** whether the VPC CNI applies the edge NetworkPolicies to traffic that a load balancer sends straight to a pod; the order in which the Gateway API's CRDs and istiod arrive; whether `ledger-worker` gets its credentials from the Pod Identity Agent through ztunnel, and reaches the archive at its endpoint (`ledger.archive` at the worker's start says).
- **Both:** the managed Postgres' certificate isn't verified (`sslmode=require`); how long a Gateway waits for its load balancer.

## 7. GitOps

### 7.1 Flux, and Argo CD later

**Decided pending Q3:** Flux.
- Everything is a Kubernetes resource; there's no separate server to run.
- Flux documents a Terraform bootstrap path, which matches P1.
- Image update automation is built in, and its APIs are GA (`image.toolkit.fluxcd.io/v1`) since Flux 2.7.

Argo CD is worth learning too: AWS offers it as a managed EKS capability that runs in AWS's control plane rather than on the worker nodes. Because the app overlays are plain Kustomize, trying Argo CD is a second kind cluster with one `Application` per overlay (phase 5).

### 7.2 Installation

Flux Operator and a `FluxInstance` (distribution `2.7.x` or later), syncing `platform/clusters/<env>` of this repository. No Git credential while the repository is public; a read-only deploy key or GitHub App if it becomes private. Upgrading Flux is a change to the `FluxInstance` in Git.

### 7.3 Reconciliation order

```
infra-controllers ─► infra-configs ─► data ─► migrations ─► apps-core ─► apps-money-out (optional)
```

Each arrow is a Flux `dependsOn`, with `wait: true` so a step starts only when the previous one is healthy. `infra-configs` holds the Gateways, the secret stores and the policies; `data` holds the CNPG `Cluster`, the Strimzi `Kafka` and `KafkaTopic`s, Redis and versitygw.

### 7.4 Zone tenants

Each zone namespace has its own Flux `Kustomization`, running as a ServiceAccount bound to a Role in that namespace only. A bad commit to the money-out manifests can then create nothing in `data` or `core`. Platform Kustomizations run as Flux's own account.

```yaml
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: apps-core
  namespace: core
spec:
  serviceAccountName: deployer          # Role in namespace core only
  sourceRef: { kind: GitRepository, name: ledger-app }
  path: ./deploy/k8s/overlays/local/core
  dependsOn: [{ name: migrations, namespace: data }]
  interval: 10m
  prune: true
  wait: true
  images:
    - name: ghcr.io/dydanz/ledger-api
      newTag: main-d0b5ef9-1765612345   # cloud: pinned by a promotion PR; local: set by the ResourceSet (§13.3)
```

### 7.5 Migrations

The compose one-shots become Kubernetes Jobs in the `migrations` step: `migrate-baseline`, then core, payout and money-out (`money_out` is created by CNPG, §9). Jobs are immutable, so a changed Job is recreated: its name carries the image tag, or it carries Flux's `kustomize.toolkit.fluxcd.io/force: enabled` annotation. Rules for writing migrations are in §13.6.

### 7.6 Pruning

`prune: true` for workloads, so a resource removed from Git is removed from the cluster. Stateful resources (the CNPG `Cluster`, `KafkaTopic`s, persistent volume claims, the archive bucket's credentials) carry `kustomize.toolkit.fluxcd.io/prune: disabled`: deleting a ledger database must never be a side effect of a bad commit.

## 8. Packaging the services

### 8.1 Workloads

| Service | Namespace | Local replicas | Probes | Exposure |
| :--- | :--- | :--- | :--- | :--- |
| iam-api | `core` | 2 | HTTP `/healthz`, `/readyz` | Gateway `public` |
| ledger-api | `core` | 2 | HTTP | None: ClusterIP only, as its `127.0.0.1` binding today |
| ledger-worker | `core` | 2 (leader per job, §16 R1) | exec `/app healthcheck` | None |
| fraud-engine | `core` | 1 (Kafka consumer group) | exec | None |
| ledger-console | `core` | 1 | HTTP | Gateway `ops` |
| payout-adapter | `money-out` | 2 | HTTP | None |
| money-out-middleware | `money-out` | 2 | HTTP | None |
| bank-middleware-a…d | `money-out` | 1 each (§16 R7) | HTTP | bank-middleware-c's callback path on Gateway `partner` |
| bank-sim-a…d | outside the cluster (§11.5): Docker containers on the partner network, run by Terraform *(plan, K5.3)* | 1 each | Docker | Partner network only |

Exec probes work on distroless images: the kubelet runs `/app healthcheck` directly, with no shell.

### 8.2 Common rules

Every workload has:
- CPU and memory requests and limits;
- `runAsNonRoot` (the images already run as uid 65532), `readOnlyRootFilesystem` and `allowPrivilegeEscalation: false` (compose already sets `read_only` and `no-new-privileges`, `L§12.1`), all capabilities dropped, `seccompProfile: RuntimeDefault`. This meets Pod Security `restricted`, enforced on every app namespace (§12.5);
- a PodDisruptionBudget where replicas are above 1;
- `terminationGracePeriodSeconds` longer than the service's own shutdown timeout;
- labels `app.kubernetes.io/name: <service>` and `logging: alloy` (the existing opt-in, §14).

### 8.3 Configuration

Each service gets a ConfigMap for non-secret settings and a Secret, written by External Secrets (§10), for the rest. The classification rule: anything in `.env.example` that is a token, a hash of a token, a password or a key is a secret; everything else is configuration.

### 8.4 Money-out as a component

The compose profile `money-out` becomes the Kustomize component `components/money-out`. Each overlay switches it on or off, so the core stack stays light on a laptop.

## 9. Data services

| Store | Local (in the cluster) | GKE | EKS |
| :--- | :--- | :--- | :--- |
| **Postgres 17** | CloudNativePG `Cluster`, 1 instance; `money_out` as a declarative `Database` | Cloud SQL, private IP, or CNPG (Q4) | RDS, or CNPG (Q4) |
| **Redis 7.4** with one ACL user per service | StatefulSet; `aclfile` rendered from a Secret (§10) | In the cluster unless the managed service supports per-service ACL users (§16 R3) | Same; ElastiCache RBAC to be checked |
| **Kafka** | Strimzi (v1 APIs, KRaft, one dual-role `KafkaNodePool`); `KafkaTopic` resources replace `kafka-init` | Strimzi (Q4) | Strimzi (Q4) |
| **Archive store** (S3, Object Lock) | versitygw StatefulSet, as in compose | §16 R2 | S3 with Object Lock in compliance mode |

Notes:
- **Kafka version.** Current Strimzi releases ship Kafka 4.2 and 4.3 images; compose runs 4.1.0. `make test-integration` must pass against the version the cluster runs (§16 R4). *(plan, K3.2: Strimzi 1.4.0 runs 4.4.0; compose moved to 4.4.0.)*
- **Topic settings.** The `KafkaTopic` resources carry what `kafka-init` sets today (`ledger.events.v1`: 12 partitions, 7-day retention, `L§12.1`); auto-create stays off.
- **Archive bucket.** In the cloud Terraform creates the bucket with its lock, so `ARCHIVE_CREATE_BUCKET=false` and `ARCHIVE_RETENTION_DAYS` keeps its default (compose sets `true` and `1` day). *(plan, K6.4)* That is EKS; GKE keeps versitygw and the local settings (Q5). The archiver still checks the lock at each run (`ledger.archive` `bucket_not_worm`).
- **Leader jobs.** ledger-worker, iam-api, payout-adapter and MOM connect to Postgres directly, never through a transaction-mode pooler (§16 R1).
- **Backups.** CNPG backs up to versitygw locally. Phase 5 times a full restore. *(plan, K5.4: through CloudNativePG's Barman Cloud plugin, the CNPG-I successor of the in-tree `barmanObjectStore`: an `ObjectStore` for the bucket `pg-backups`, WAL archived continuously with `archive_timeout: 60s`, and a daily `ScheduledBackup`. `make k8s-restore-drill` deletes the Cluster and its volume and restores it from the bucket under the same name; its first run on kind took 26 s to Ready, with the state equal, an account written after the base backup back from the WAL, and the reconciler's full sweep at 0 mismatches. On a cloud, the same `ObjectStore` points at the cloud bucket with the workload identity of §12.4.)*
- **Placement.** Data workloads tolerate the `zone=data` taint and select the data node; nothing else lands there.

## 10. Secrets

**Decided pending Q9:** External Secrets Operator (ESO) in every environment. Each service has an `ExternalSecret`; only the `ClusterSecretStore` behind it changes:

| Environment | Store | Authentication |
| :--- | :--- | :--- |
| local | ESO `kubernetes` provider *(plan)*, reading a `local-secrets` namespace that `envs/local` seeds with the dev values from `.env.example` (already public, never real) and the keys generated for this cluster. A `fake` store would keep its values in Git, where generated keys can't go. *(plan, K3.3: `ClusterSecretStore` `app-secrets`, the same name in every environment.)* | a ServiceAccount that may only `get` the store's two Secrets |
| GKE | Secret Manager | Workload Identity |
| EKS | Secrets Manager | EKS Pod Identity |

Special cases:
- **Redis ACL users.** An `ExternalSecret` template renders the `aclfile` from the four passwords, so the per-service users of IAM TRD §6.4 survive unchanged.
- **MOM's signing keys (ADR-002).** Locally, `bank-simulator keygen` generates them once, in a Job owned by `envs/local`, into the `local-secrets` namespace *(plan)*. In the cloud they are generated outside the cluster and stored in the secret manager. Rotation uses two live `kid`s, as ADR-002 already allows.
- **Flux's Git credentials.** Created by `flux-bootstrap` (§6.2).

SOPS was the alternative: it keeps encrypted secrets in Git and needs no extra controller. It loses "the provider changes, the object doesn't", which is what makes the overlays portable.

## 11. Network zones

### 11.1 Model

In a data centre a DMZ is a separate network segment behind firewalls. A Kubernetes pod network is flat by default: every pod reaches every pod. Zones are rebuilt from four layers, and only the first is cloud-only:

| Layer | What it enforces | Local (kind) | GKE / EKS |
| :--- | :--- | :--- | :--- |
| **1. Network** | Load balancers are the only public resources; nodes and databases sit in private subnets | Not possible in general: all nodes share the `kind` Docker network. The partner network (§11.5) is the exception. | Terraform: subnets, firewall rules or security groups, private cluster |
| **2. Node pools** | Each zone runs on its own nodes (labels and taints); load balancers target DMZ nodes only | kind workers labelled `zone=dmz/app/data` (§5.2) | GKE node pools with network tags; EKS node groups in their own subnets and security groups |
| **3. Namespaces and NetworkPolicy** | Default deny, then only the flows in §11.3 | Enforced out of the box by kind since v0.24 (kindnet with kube-network-policies) | The same YAML: GKE Dataplane V2, EKS VPC CNI network policy |
| **4. Workload identity** | mTLS between workloads; per-caller rules on routes | Istio ambient (§12.3) | The same Istio configuration |

Policies are written as standard `NetworkPolicy` only, so they port unchanged. Cilium can replace kindnet locally for its flow view (Hubble shows each allowed and dropped flow); GKE's Dataplane V2 is itself Cilium-based.

### 11.2 Zones and namespaces

| Zone | Namespace | Nodes | Contents |
| :--- | :--- | :--- | :--- |
| DMZ | `edge` | `zone=dmz` | Gateways `public`, `ops`, `partner` (§5.4); the egress gateway (phase 5) |
| App | `core` | `zone=app` | iam-api, ledger-api, ledger-worker, fraud-engine, ledger-console |
| App | `money-out` | `zone=app` | payout-adapter, MOM, bank-middleware-a…d. Its own namespace because it's the only zone that talks to the outside world, and only through the egress gateway. |
| Data | `data` | `zone=data` | Postgres (CNPG), Redis, Kafka (Strimzi), versitygw, migration Jobs. No egress. |
| Observability | `observability` | `zone=app` (Alloy on every node) | Loki, Alloy, Grafana, kube-prometheus-stack |
| Partners | outside the cluster | Docker network `partners` | bank-sim-a…d (§11.5) |
| Platform | `flux-system`, `cert-manager`, `external-secrets`, `kyverno`, `cnpg-system`, `strimzi`, `istio-system` | any | Controllers |

### 11.3 Allowed flows

Everything not listed is denied, in both directions. Every pod may also reach cluster DNS on port 53.

| From | To | Port | Source in the code today |
| :--- | :--- | :--- | :--- |
| `edge` Gateway `public` | iam-api | 8080 | `HTTP_ADDR` |
| `edge` Gateway `ops` | ledger-console | 8090 | `CONSOLE_HTTP_ADDR` |
| `edge` Gateway `partner` | bank-middleware-c, path `/callbacks/bank-c` only | 8086 | `BANK_C_CALLBACK_BASE_URL` |
| iam-api, ledger-api | Postgres, Redis | 5432, 6379 | `DATABASE_URL`, `REDIS_ADDR` |
| ledger-worker | Postgres, Kafka, versitygw (EKS: S3's endpoint and the node's Pod Identity Agent) | 5432, 9092, 7070 (443, 80) | `KAFKA_BROKERS`, `ARCHIVE_S3_ENDPOINT` |
| fraud-engine | Kafka, Redis, ledger-api | 9092, 6379, 8081 | `LEDGER_API_URL` |
| ledger-console | iam-api, ledger-api, Redis, Loki | 8080, 8081, 6379, 3100 | `CONSOLE_AUTH_API_URL`, `CONSOLE_LEDGER_API_URL`, `CONSOLE_LOKI_URL` |
| payout-adapter | ledger-api, Postgres, Kafka | 8081, 5432, 9092 | `PAYOUT_LEDGER_URL`, `PAYOUT_DATABASE_URL` |
| money-out-middleware | ledger-api, Postgres (`money_out`), Kafka, bank-middleware-a…d | 8081, 5432, 9092, 8086 | `MOM_LEDGER_URL`, `MOM_DATABASE_URL`, `MOM_BANK_MIDDLEWARES` |
| bank-middleware-a…d | the egress gateway → bank-sim-a…d | 8090 | `BANK_<X>_BASE_URL` |
| bank-middleware-c, -d | Kafka | 9092 | `KAFKA_BROKERS` |
| Alloy, Grafana | Loki | 3100 | `deploy/alloy/config.alloy` |
| Platform operators | their workloads (e.g. CNPG's status port on instances) | per operator | — |

A sketch of the data zone's policies:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: { name: default-deny, namespace: data }
spec:
  podSelector: {}
  policyTypes: [Ingress, Egress]
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: { name: postgres-from-app-zones, namespace: data }
spec:
  podSelector:
    matchLabels: { cnpg.io/cluster: ledger-pg }
  policyTypes: [Ingress]
  ingress:
    - from:
        - namespaceSelector:
            matchExpressions:
              - { key: kubernetes.io/metadata.name, operator: In, values: [core, money-out] }
      ports: [{ port: 5432, protocol: TCP }]
```

Namespace-level rules are the first step; phase 4 narrows them to pod selectors per row of the table.

### 11.4 Egress

Only the money-out zone leaves the cluster, and only through the egress gateway in `edge` (phase 5), which allows the four bank endpoints and nothing else. Until phase 5, an egress NetworkPolicy on `money-out` limits it to the partner network's address range.

*(plan, K5.3)* The egress gateway is an Istio waypoint `egress` in `edge`, on the dmz node. Each bank is a `ServiceEntry` (`bank-sim-a.partners.internal` …, `MESH_EXTERNAL`, a static address on the partner network) bound to that waypoint, and an `AuthorizationPolicy` on each admits only its bank middleware's identity. The bank middlewares' NetworkPolicy allows only the waypoint; the waypoint's allows only the partner range on the banks' port. A call to a bank's address that skips the name times out, and a pod outside the mesh can't resolve the name (`make k8s-egress`).

### 11.5 The partner network

One real network boundary on a laptop:

```bash
docker network create partners
# bank-sim-a…d run as plain containers on it (image ghcr.io/dydanz/bank-simulator)
docker network connect partners ledger-worker      # the DMZ node only
```

Docker blocks traffic between separate bridge networks, so only pods on the DMZ node (where the egress gateway runs) have a route to the banks; a policy mistake elsewhere can't open one. bank-sim-c reaches the `partner` Gateway on the DMZ node's partner address, as a real bank reaches a public endpoint. *(plan, K5.3: not through cloud-provider-kind's published port, which is bound on the host at a port that changes every run, but through a fixed NodePort, 31880, set in the `partner` Gateway's `parametersRef` ConfigMap; the network, the node's address and the sims are Terraform's, in the modules `kind-cluster` and `partner-banks`.)*

**To verify in phase 5:** this hasn't been tested on Docker Desktop's or OrbStack's VM networking. The check is a `curl` from a pod on the app node, which must fail. *(plan, K5.3: verified on GitHub's Ubuntu runners (Docker 28) by the probe on PR #271 and by `make k8s-egress` on every cluster run: the app and control-plane nodes can't reach the partner subnet, the DMZ node can, and the NodePort answers from the partner network on the DMZ node only. Docker Desktop on the Mac is checked at the end-of-K5 gate.)* *(plan, end-of-K5 gate on the Mac, Docker Desktop 4.103.0, Engine 29.10.2: the isolation holds for a container's unpublished ports, but not for a published one. The engine's rule in the VM accepts a published container port from every other interface (`-A DOCKER -d <container> ! -i <bridge> -o <bridge> -p tcp --dport <port> -j ACCEPT`), even when the port is published on 127.0.0.1 only, and nothing earlier drops it. The runners' Linux Engine 28 does drop it. A plain Docker probe shows the same: a container on another network gets the published port and times out on the unpublished one. The simulators' host ports were published for the e2e suite only, so `envs/local` now publishes them only with the ci overlay. Without them, the local overlay keeps the partner network closed on the Mac too. With them (`make k8s-e2e-money-out` on the Mac), isolation rests on the NetworkPolicies, and `make k8s-egress` says so.)*

### 11.6 Negative tests

Each is a Kubernetes Job in CI that passes only when the connection is refused or times out:

| From | To | Must |
| :--- | :--- | :--- |
| A pod in `edge` | Postgres, Redis, Kafka | fail |
| A pod in `money-out` | the internet (e.g. `1.1.1.1:443`) | fail |
| A pod in `core` | bank-sim-a | fail |
| A pod in `data` | anything outside `data` but DNS | fail |
| Gateway `public` | ledger-api, ledger-console | no route |
| Gateway `partner` | bank-middleware-c paths other than `/callbacks/bank-c` | `404` |

## 12. Identity and access

Four separate questions, each with its own control.

### 12.1 People → cluster

Kubernetes RBAC per namespace, so each zone has its owners. Locally there's one admin; practise with `kubectl --as` against the Roles. In the cloud: GKE IAM groups or EKS access entries, both from Terraform.

### 12.2 Pipeline → cluster

Flux tenants per zone (§7.4) and CODEOWNERS on each zone's directories (§13.8). Nothing in CI can apply to a cluster (§13.1).

### 12.3 Service → service (phase 5)

Istio in ambient mode: a ztunnel on each node gives every workload mTLS and a SPIFFE identity from its ServiceAccount, without sidecars. Rules on paths need a waypoint proxy for the namespace.

| Target | Allowed callers (ServiceAccount) |
| :--- | :--- |
| ledger-api | ledger-console (reads), fraud-engine (freeze only), payout-adapter (debit, void, read), MOM (read) |
| bank-middleware-a…d | MOM; and for bank-middleware-c's callback path, the `partner` Gateway |
| iam-api | the `public` Gateway, ledger-console |
| Postgres, Redis, Kafka | the services in §11.3 |

These sit under the controls that already exist: `LEDGER_CLIENTS` per-operation tokens, MOM's `MOM_CLIENTS`, and the Redis ACL users. The same least privilege, enforced again one layer down.

*(plan, K5.2)* The waypoints are `waypoint` in `core` and `money-out` (platform-owned), and a namespace-wide policy applied by ztunnel admits only the waypoint's identity to the pods, so the rules can't be gone around. ledger-console's demo actions (open, credit, debit) are allowed while they are on; payout-adapter has no reads, as its code makes none; ledger-console takes calls only from the `ops` Gateway; payout-adapter and MOM take none in the cluster.

It also narrows a gap ADR-002 records: a request replayed to a different bank-middleware replica passes that replica's nonce cache. With only MOM's identity able to reach a bank middleware, a replay needs MOM's identity too. Bank middlewares stay at one replica until Q8 is decided.

### 12.4 Service → cloud

One cloud identity per ServiceAccount: GKE Workload Identity Federation or EKS Pod Identity. Users: ledger-worker's archiver (the bucket), ESO (the secret manager), CNPG backups (the bucket). Optional: Cloud SQL or RDS IAM database authentication. Not emulated locally; a cloud-day item (§6.5). *(plan, K6.1)* On GKE the grants name the Kubernetes ServiceAccount itself (`principal://…/subject/ns/<namespace>/sa/<name>`), with no Google service account and no annotation in between. *(plan, K6.2)* On EKS an association names the cluster, namespace and ServiceAccount; the role trusts `pods.eks.amazonaws.com` alone.

### 12.5 Admission

- **Pod Security** `restricted` enforced on `edge`, `core`, `money-out`, `data` and `observability`.
- **Kyverno**:
  - only images from `ghcr.io/dydanz/*` signed by this repo's `images.yml` on `main` run in the app namespaces (sketch below);
  - requests and limits required; `:latest` refused;
  - a `default-deny` NetworkPolicy generated in every new namespace, so a forgotten namespace starts closed.

```yaml
apiVersion: kyverno.io/v1
kind: ClusterPolicy
metadata: { name: verify-ledger-images }
spec:
  validationFailureAction: Enforce      # check the field against the pinned Kyverno version
  rules:
    - name: signed-on-main
      match:
        any:
          - resources: { kinds: [Pod], namespaces: [core, money-out] }
      verifyImages:
        - imageReferences: ["ghcr.io/dydanz/*"]
          attestors:
            - entries:
                - keyless:
                    issuer: https://token.actions.githubusercontent.com
                    subject: https://github.com/dydanz/fintech-ledger-playground/.github/workflows/images.yml@refs/heads/main
```

## 13. CI/CD

### 13.1 Principle: CI never touches a cluster

CI builds, tests, scans, signs and publishes, then records desired state in Git. Flux pulls. Two consequences:
- **It works for a laptop cluster.** GitHub's runners can't reach the Mac, but Flux on the Mac reaches GitHub. The same pipeline deploys to kind now and to GKE or EKS later.
- **No cluster credentials in CI.** A compromised workflow can't run `kubectl` anywhere.

### 13.2 App pipelines

| Trigger | Workflow | Steps |
| :--- | :--- | :--- |
| PR | `money-out-e2e.yml`, `lint-openapi.yml` | Unchanged. Compose stays the fast feedback. |
| PR | `k8s-manifests.yml` | `kustomize build` every overlay, with and without the money-out component; `kubeconform -strict` with the CRD schemas; `kyverno test` on the policies; a check that every compose service has a Kubernetes counterpart (§16 R13). |
| PR | `kind-e2e.yml` | kind on the runner, Flux Operator, the local cluster config with the app source pinned to the PR's commit: *(plan)* the changed images are built on the runner and loaded into kind, the PR's manifests are pushed as an OCI artifact to the cluster's registry, and overlay `ci` sets the signature rule to `Audit` (PR images are unsigned; the negative test proves `Enforce` in `local`). `make smoke`, `make smoke-ledger`; the negative tests (§11.6). Core only on PRs. |
| Nightly | `kind-e2e.yml` | The same with the money-out component and `make test-money-out-e2e`'s scenarios. The full stack doesn't fit a PR's time budget: the compose e2e alone has hit its 45 min limit. |
| Push to `main` | `images.yml` | Build, scan, sign and publish the images (below). |

`images.yml`, in outline:
- One matrix job per image: the eleven binaries built from `Dockerfile` with `CMD`, `ledger-console` from `Dockerfile.console`, and `ledger-migrations` from `Dockerfile.migrate` *(plan)*: golang-migrate, the `migrations/` tree and `baseline.sh` in one image, used by compose's `migrate*` services and by the Kubernetes Jobs (§7.5), because a cluster has no bind mount.
- `linux/amd64` and `linux/arm64`. **Small Dockerfile change:** build stages take `--platform=$BUILDPLATFORM` and set `GOARCH=$TARGETARCH`, so Go cross-compiles instead of running under emulation (the web stage likewise: its output is static files).
- Tag `main-<sha7>-<unix time>` (Flux can't order plain SHA tags; the timestamp gives it something to sort), and *(plan)* move the tag `main` to the new digest for local automation (§13.3). The Kyverno rule refusing `:latest` doesn't apply: pods run by digest.
- `trivy` on the pushed digest; a critical finding fails the job before signing.
- cosign keyless signing with the workflow's OIDC identity; SBOM and provenance attestation attached.

The scan gates the signature, and the signature gates admission (§12.5): an image that failed the scan can sit in GHCR but can't run.

### 13.3 Promotion

| Environment | Trigger | Mechanism | Approval |
| :--- | :--- | :--- | :--- |
| local | A new tag in GHCR | *(plan)* Flux Operator's ResourceSet image automation: a `ResourceSetInputProvider` of type `OCIArtifactTag` follows the moving `main` tag's digest in the cluster and a `ResourceSet` sets `image@digest` on the app Kustomizations. Nothing is written to Git; a `pins.yaml` in `platform/clusters/local/`, changed by PR, overrides it (Q6) | none |
| gke-dev, eks-dev | `images.yml` succeeds | Opens a PR with the new digests for `platform/clusters/<env>` | CODEOWNERS; merging is the deploy |
| prod (later) | A release tag | A PR promoting the digests verified in dev | Two approvals, not the author |

```yaml
# local (plan): the moving tag `main`, which images.yml moves on every main build;
# the provider passes the tag's digest, and the ResourceSet sets image@digest.
apiVersion: fluxcd.controlplane.io/v1
kind: ResourceSetInputProvider
metadata: { name: ledger-api, namespace: flux-system }
spec:
  type: OCIArtifactTag
  url: oci://ghcr.io/dydanz/ledger-api
  filter:
    includeTag: "^main$"
    limit: 1
```

The `main-<sha7>-<unix time>` tags stay: they name each build for people and for the cloud promotion PRs.

### 13.4 Feedback

Flux's notification-controller reports each Kustomization's rollout back as a GitHub commit status on the commit it applied, and sends failures to Teams or Slack. A PR shows "rolled out on local" although CI never touched the cluster.

### 13.5 Rollback and progressive delivery

Rollback is a `git revert` of the promotion PR (cloud), or a `pins.yaml` entry (local). Flagger canary releases over Gateway API come in phase 5, but canary analysis needs a request error-rate metric, and the services export none yet (README "Known gaps"). Until then, phase 5 uses a Loki-derived recording rule or skips analysis.

### 13.6 Migrations in delivery

- A migration Job runs before the services roll out (§7.3), with its own Flux health check.
- **Expand, then contract.** A release only adds (columns, tables, indexes); removal comes in a later release, once nothing reads the old shape. Rolling back the app doesn't roll back the schema.
- The ledger's source-of-truth tables are insert-only, guarded by triggers and grants (`L§3.2`); a migration never rewrites history and must pass `make test-integration` on the previous release's code as well as the new one.

### 13.7 Platform pipelines

| Trigger | Steps |
| :--- | :--- |
| PR touching `platform/` | `terraform fmt -check`, `validate`, `tflint`, `trivy config`, `terraform test` (mocks); `kustomize build` every `platform/clusters/*` directory and `kubeconform`. |
| Merge (cloud enabled) | GitHub OIDC → Workload Identity Federation or an IAM role; `terraform plan` for `gcp-dev` / `aws-dev` in the job's summary, then `terraform apply` behind the GitHub environment `cloud`, which needs a manual approval. |
| Nightly | `terraform apply` then `destroy` of `envs/local` on a runner, to prove the module end to end; `terraform plan -detailed-exitcode` on the cloud environments to catch drift. |

The cloud workflows exist from phase 6 but stay off behind a repository variable (`CLOUD_ENABLED`) until there's budget.

*(plan, K6.5)* As built:
- **No cloud plan on a pull request.** It would give a cloud identity to code nobody has reviewed. A pull request plans both environments whole with mock providers; the plan against the real cloud is what the reviewer reads after the merge, before approving the apply.
- **Two GitHub environments.** `cloud` has the reviewer and is `apply`'s alone. `plan`, `destroy` and `drift` run in `cloud-unattended`: a safety net that waits for a person isn't one. Each identity is bound to its workflow and its environment.
- **The logs are public**, so they show each change's action and address, and no value. For the same reason the plan isn't handed on as an artifact: the apply plans again and compares.
- **The destroy cleans up after the cluster**, without touching it (§13.1): the load balancers and volumes its controllers made are found by name and tag at the cloud.

### 13.8 Separation of duties

- CODEOWNERS on `platform/clusters/*`, `platform/terraform/` and on each zone's directories; branch protection; no self-approval.
- The audit trail is Git history, Flux's events, and the GitHub audit log. Nothing changes in a cluster without a commit.

## 14. Observability

- **Alloy** moves from Docker discovery to Kubernetes: a DaemonSet tails pod logs, keeps only pods labelled `logging=alloy` (the existing opt-in), and passes them through the existing `loki.process "json"` stage unchanged. The `level` and `service` stream labels come from the log lines, so every dashboard, alert rule and LogQL query in `deploy/grafana` works as is.
- **Grafana** is provisioned from `deploy/grafana` (dashboards and alert rules as ConfigMaps, generated by a `deploy/grafana/kustomization.yaml` *(plan)*, since a Kustomize root can't read files above itself). `deploy/grafana` stays the single source.
- **kube-prometheus-stack** adds cluster and platform metrics; Flux, CNPG and Strimzi expose their own.
- **Hubble** (if Cilium) shows network flows per zone.
- **No new application events.** The logging rules and the event catalog are unchanged. Platform signals (Flux, Kyverno denials, NetworkPolicy drops) are metrics and Kubernetes events, not application log events.

## 15. Cloud mapping and cost

| Concept | Local | GKE | EKS |
| :--- | :--- | :--- | :--- |
| Cluster | kind | Standard, zonal (Q11) | Managed node groups |
| Zone nodes | kind workers | Node pools, network tags | Node groups, subnets, security groups |
| NetworkPolicy | kindnet (or Cilium) | Dataplane V2 | VPC CNI network policy |
| Gateways | Istio, behind `cloud-provider-kind`'s load balancers | Istio, behind Google's network load balancers: external and source-restricted for `public` and `partner`, internal for `ops` *(plan, K6.4: §5.4)* | Istio, behind Network Load Balancers (AWS Load Balancer Controller): internet-facing and source-restricted for `public` and `partner`, internal for `ops` *(plan, K6.4)* |
| Secrets | ESO `fake` | Secret Manager + Workload Identity | Secrets Manager + Pod Identity |
| Postgres | CNPG | Cloud SQL or CNPG (Q4) | RDS or CNPG (Q4) |
| Redis | StatefulSet | StatefulSet (§16 R3) | StatefulSet or ElastiCache (§16 R3) |
| Kafka | Strimzi | Strimzi (Q4) | Strimzi (Q4) |
| Archive | versitygw | §16 R2 | S3 Object Lock, compliance mode |
| Images | GHCR | GHCR | GHCR |
| CI identity | none | Workload Identity Federation | IAM OIDC role |
| GitOps | Flux | Flux | Flux (managed Argo CD as the alternative) |
| Region | none | `asia-southeast2` (Jakarta) | `ap-southeast-3` (Jakarta) |

*(plan, K6.4)* What differs between the local cluster and a cloud one, as `scripts/k8s/cloud.py` holds it (anything else fails `make k8s-lint`):
- **P3's list:** the Gateways' load balancers, the secret store, and Postgres' address, with the CloudNativePG objects gone. Workload-identity annotations aren't needed: both clouds bind the ServiceAccounts by name, in Terraform.
- **What only the laptop has:** one replica each, the load test's clients, and the data stores' host ports.
- **What the cluster itself is:** the API server's port in the NetworkPolicies, Istio told that it runs on GKE, and on EKS the Gateway API's CRDs and the AWS Load Balancer Controller, which kind and GKE bring.

**Cost (checked 2026-12-13; prices change).**
- **GKE:** the free tier gives each billing account $74.40 of credit a month, which covers the management fee of one Autopilot or zonal Standard cluster. It doesn't cover compute or regional clusters. New Google Cloud customers also get $300 in credits.
- **AWS:** a new account gets $100 at sign-up and can earn up to $100 more, for up to six months. Some services aren't available on the Free plan; on the Paid plan the same credits still apply. EKS bills its control plane by the hour, with no free cluster.
- **Rules for any cloud session:** a zonal cluster, spot or preemptible nodes, budget alerts set up before the first apply, destroy the same day, and a scheduled destroy workflow as the safety net.

## 16. Risks and known gaps

| # | Risk | Impact | Mitigation |
| :--- | :--- | :--- | :--- |
| **R1** | `worker.Runner` holds a session-level advisory lock. Behind a transaction-mode pooler (PgBouncer, CNPG's `Pooler` in transaction mode, some managed poolers), sessions are shared between clients. | Two instances could both run a leader job: two sweepers, two archivers, two recon runs. | ledger-worker, iam-api, payout-adapter and MOM connect to Postgres directly or through a session-mode pooler. A test in phase 3 runs two replicas through the chosen path and asserts one `app.leader` `acquired` per job. |
| **R2** | The archiver (minio-go) creates the bucket with Object Locking and calls `SetObjectLockConfig` / `GetObjectLockConfig`. GCS's S3-compatible XML API names lock headers `x-goog-*`, and at least one backup vendor documents that it can't read or set a bucket's default retention through it. | On GCS the archiver's WORM check would likely fail: `ledger.archive` `bucket_not_worm`, nothing archived (`L§7.8`). | On AWS, S3 Object Lock works as is. On GCP (Q5): keep versitygw for dev, or write a GCS adapter with the retention set on the bucket by Terraform. Test against GCS before relying on it. |
| **R3** | Redis uses one ACL user per service (IAM TRD §6.4). | A managed Redis that only supports one shared password would weaken the per-service limits. | Check Memorystore and ElastiCache support before using them; otherwise keep Redis in the cluster in the cloud too. |
| **R4** | Current Strimzi releases ship Kafka 4.2/4.3; compose runs 4.1.0. | A broker version difference between compose and Kubernetes. | `make test-integration` against the cluster's Kafka version; bump compose to match. |
| **R5** | Bitnami's free images moved to `bitnamilegacy` in 2025 and get no updates. | Unpatched images if a chart pulls them. | No Bitnami charts or images (P6); operators and official images only. |
| **R6** | cloud-provider-kind is alpha, needs `sudo` on macOS, and has no internal load balancers. | Local edge behaviour isn't the cloud's. | Test routing and policy locally; edge features only in the cloud overlays. |
| **R7** | ADR-002: each bank-middleware replica has its own nonce cache. | A replay to another replica passes its cache. | One replica each (Q8); only MOM's identity can reach them (§12.3). |
| **R8** | Laptop resources. | The full stack plus Istio may not fit. | Money-out and Istio are optional per overlay; measure in phase 1 (§5.1). |
| **R9** | Mocked plans don't prove the cloud accepts a module. | Surprises on the first cloud day. | Phase 7 runbook; one environment at a time; destroy the same day. |
| **R10** | Git-based image automation would need write access to the repository. | A laptop would hold a credential that can push to `main`. | *(plan)* Not used: Flux Operator's in-cluster image automation writes nothing to Git (Q6). |
| **R11** | The community ingress-nginx controller was retired in March 2026: no fixes, security ones included. | Unpatched edge. | Not used: Gateway API (§5.4). |
| **R12** | LocalStack needs an auth token since 2026.03.0. | A sign-up for every developer and CI. | Not used (§6.4). |
| **R13** | Compose and Kubernetes are two descriptions of the same stack. | They drift. | `k8s-manifests.yml` checks that every compose service has a Kubernetes counterpart; the kind e2e runs the same smoke scripts as compose. |

## 17. Delivery plan

Phases run in order; 4–6 can overlap once phase 3 is done. Pacing is part-time.

| Phase | Builds | Done when |
| :--- | :--- | :--- |
| **0. Decisions** | Answers to §18; tools pinned; this TRD approved. | A development plan exists: [phases K1–K7](<2026-12-15 Development Plan - Platform, IaC & GitOps.md>), one per row below. |
| **1. App on Kubernetes** | `images.yml` (multi-arch, signed, GHCR) and the Dockerfile change (§13.2); `deploy/k8s/base` for the core services; data stores as plain manifests; kind with the registry; `kubectl apply -k` by hand. | `make smoke` and `make smoke-ledger` pass against kind. Docker VM memory measured (§5.1). |
| **2. Cluster as code** | `platform/`; `kind-cluster` and `flux-bootstrap` modules; `envs/local`; Terraform CI with mocks. | `terraform apply` on a clean Mac gives a cluster that syncs from Git; `terraform destroy` leaves nothing. |
| **3. GitOps platform** | Operators (CNPG, Strimzi, ESO, cert-manager); the reconciliation order (§7.3); migrations as Jobs; secrets through ESO; image automation and notifications; the money-out component; observability (§14); the R1 leader test. | A merged app PR reaches kind with no manual step; `git revert` rolls it back; switching on money-out brings up MOM, payout-adapter and the bank middlewares; dashboards show the same data as compose. |
| **4. Zones** | Namespaces and zone nodes; default deny and §11.3's flows; Flux tenants; Pod Security `restricted`; Kyverno (signatures, limits, generated default deny); negative tests in CI. Cilium and Hubble optional. | Every row of §11.6 fails as it must, in CI; an unsigned image is refused; a tenant can't write outside its namespace. |
| **5. Identity and egress** | Istio ambient; AuthorizationPolicies (§12.3); the egress gateway; the partner network (§11.5); chaos drills as pod and node kills; CNPG backup and timed restore; upgrade drills (kind node image, Flux); Argo CD on a second cluster. | A call from the wrong identity is refused; bank traffic only leaves through the egress gateway; the Chaos Runbook's drills recover on Kubernetes. |
| **6. Cloud code, plan-only** | `gke-cluster`, `eks-cluster`, network, data and CI-identity modules with mock tests; the `gke` and `eks` overlays; the cloud workflows, off. | Every PR proves all three environments still render and plan, at no cost. |
| **7. Cloud day** | Runbook: bootstrap stack → apply `gcp-dev` or `aws-dev` → Flux takes over → smoke → destroy. Budget alerts first. | The same smoke tests pass in the cloud and nothing is left running. |

## 18. Open questions

| # | Question | Recommended |
| :--- | :--- | :--- |
| **Q1** | Terraform or OpenTofu? | **Terraform ≥ 1.7** (mock providers). OpenTofu is the drop-in if its licence matters. |
| **Q2** | One repository or two? | **Decided 2026-12-15: one** (§4.2). The draft recommended two (no CI loops, separate permissions); §4.2 says how one repository keeps both. |
| **Q3** | Flux or Argo CD? | **Flux** (§7.1); Argo CD on a second cluster in phase 5. |
| **Q4** | Managed data services in the cloud, or operators in the cluster? | **Postgres managed** (Cloud SQL / RDS), to learn the managed path and its IAM; **Kafka and Redis in the cluster** (cost, R3). |
| **Q5** | The archive on GCP (R2)? | **versitygw for dev**; a GCS adapter only if GCP is chosen for real. |
| **Q6** | How does local image automation get Git write access (R10)? | *(plan, follows Q2)* **It doesn't need any:** Flux Operator's Git-less image automation for `local`; PRs for the cloud environments. |
| **Q7** | Istio ambient, or Cilium alone, for service identity? | **Istio ambient**: mature `AuthorizationPolicy` and an egress gateway. Cilium only as the network plugin, for Hubble. |
| **Q8** | More than one bank-middleware replica? | **No**, until ADR-002's per-replica nonce cache is addressed (R7). |
| **Q9** | ESO or SOPS for secrets? | **ESO** (§10). |
| **Q10** | Tilt or Skaffold for the Kubernetes inner loop? | **Neither at first**; Tilt if iteration on Kubernetes gets slow. |
| **Q11** | GKE Standard or Autopilot? | **Standard, zonal**: explicit node pools per zone, as kind has, and within the free-tier credit. |
| **Q12** | Default cloud regions? | **Jakarta**: `asia-southeast2`, `ap-southeast-3`. |

## 19. Testing

Follows the repo's rules: real output in each PR's test evidence (`.claude/rules/pr-test-evidence.md`).

| Area | Tests |
| :--- | :--- |
| **Terraform** | `fmt`, `validate`, `tflint`, `trivy config`; mock-provider tests for every cloud module (§6.4); nightly real apply and destroy of `envs/local` on a runner. |
| **Manifests** | `kustomize build` of every overlay and component; `kubeconform -strict` with CRD schemas; `kyverno test`; the compose-to-Kubernetes parity check (R13). |
| **End to end** | kind e2e on every PR (core) and nightly (money-out): the existing smoke scripts and money-out scenarios, unchanged. |
| **Negative** | §11.6's connectivity matrix; an unsigned image refused; a tenant ServiceAccount refused outside its namespace; a pruned stateful resource kept. |
| **Leader election** | Two replicas of each leader-job service through the production connection path: one `app.leader` `acquired` per job (R1). |
| **Resilience** | The Chaos Runbook's drills as pod and node kills; a timed CNPG restore; a Kafka broker restart; upgrades of the kind node image and of Flux. |
| **Mutation checks** | Remove the `default-deny` policy → a negative test fails; push an unsigned image → admission refuses it; give a tenant `cluster-admin` → the tenancy test fails; route ledger-worker through a transaction-mode pooler → the leader test fails. |

---

## Appendix A: Review of the first local-setup suggestion

The starting point was a suggested kind + Flux + ingress-nginx setup. What changed, and why:

| Suggestion | Issue | This TRD |
| :--- | :--- | :--- |
| `ingress-nginx` via Helm | Retired by the Kubernetes project in March 2026; no releases or fixes, security ones included. | Gateway API (§5.4). |
| `docker run -p 5050:5050 registry:2` | The registry listens on 5000 inside the container, so the mapping reaches nothing. | `registry:3` bound to `127.0.0.1:<port>:5000`, as kind's script does (§5.3). |
| `containerdConfigPatches` with `registry.mirrors` | Deprecated by containerd in favour of `hosts.toml` under `config_path`; reported to break cluster creation on the Kubernetes 1.35 node image. | `hosts.toml` per node (§5.3). |
| Host ports 80/443 on the control-plane node, controller with `hostPort` | The controller lands on the worker (the control plane is tainted), so the mapped ports reach nothing. | cloud-provider-kind and Gateways on the DMZ node (§5.4). |
| `cloud-provider-kind` in the table | Never installed; needs `sudo` (or container mode with port mapping) on macOS. | Installed by the `kind-cluster` module (§6.2). |
| `flux install` | Nothing lands in Git; Flux can't upgrade itself. | Flux Operator and `FluxInstance` from Terraform (§7.2). |
| Shell steps throughout | Nothing is reproducible from code. | Terraform for the cluster, Git for everything in it (P1). |

## Appendix B: Versions to pin

As of 2026-12-13. Renovate proposes upgrades; each is a PR with test evidence.

| Component | Version |
| :--- | :--- |
| kind | v0.33.x (Kubernetes 1.37 node image, by digest) *(plan, K1.4)* |
| cloud-provider-kind | v0.12.0, the latest release at phase 1 (image `registry.k8s.io/cloud-provider-kind/cloud-controller-manager`) *(plan, K1.4)* |
| Flux | Operator latest; `FluxInstance` distribution `2.7.x` or later |
| Terraform | ≥ 1.7 |
| Strimzi | 1.x (v1 APIs) |
| External Secrets Operator | 2.x |
| CloudNativePG, cert-manager, Kyverno, Istio, Cilium | latest stable at phase 3–5 |
| Postgres / Redis | 17 / 7.4, as compose |

## Appendix C: References

- Kubernetes: [Ingress NGINX retirement](https://kubernetes.io/blog/2025/11/11/ingress-nginx-retirement/); [Experimenting with Gateway API using kind](https://kubernetes.io/blog/2026/01/28/experimenting-gateway-api-with-kind/)
- kind: [Local registry](https://kind.sigs.k8s.io/docs/user/local-registry/); [Releases](https://github.com/kubernetes-sigs/kind/releases); [kindnet network policies](https://kindnet.sigs.k8s.io/docs/user/network-policies/)
- containerd: [Registry hosts configuration](https://containerd.io/docs/2.2/hosts/)
- [cloud-provider-kind](https://github.com/kubernetes-sigs/cloud-provider-kind)
- Flux: [Installation](https://fluxcd.io/flux/installation/); [ResourceSets for image update automation](https://fluxoperator.dev/docs/resourcesets/image-automation/); [Terraform bootstrap with Flux Operator](https://v2-8.docs.fluxcd.io/blog/2026/04/terraform-flux-operator-bootstrap/); [Flux 2.7 (image automation GA)](https://v2-7.docs.fluxcd.io/blog/2025/09/flux-v2.7.0/); [Image policies](https://fluxcd.io/docs/components/image/imagepolicies/)
- Terraform: [Test mocking](https://developer.hashicorp.com/terraform/language/tests/mocking)
- AWS: [EKS Capabilities](https://docs.aws.amazon.com/eks/latest/userguide/capabilities.html); [Argo CD on EKS](https://docs.aws.amazon.com/eks/latest/userguide/argocd.html); [Load Balancer Controller Gateway API GA](https://aws.amazon.com/ko/blogs/networking-and-content-delivery/aws-load-balancer-controller-adds-general-availability-support-for-kubernetes-gateway-api/); [Free Tier](https://aws.amazon.com/free/)
- Google Cloud: [GKE pricing](https://cloud.google.com/kubernetes-engine/pricing); [Object Retention Lock](https://cloud.google.com/storage/docs/object-lock)
- GCS and Object Lock through the XML API: [NetBackup note on default retention](https://docs.cohesity.com/docs/netbackup/11.0/25074086-168257404-0/v163645836-168257404)
- [LocalStack 2026.03.0 release](https://blog.localstack.cloud/localstack-for-aws-release-2026-03-0/)
- [Bitnami image changes](https://www.docker.com/blog/broadcoms-new-bitnami-restrictions-migrate-easily-with-docker/)
- [Strimzi releases](https://github.com/strimzi/strimzi-kafka-operator/releases)
- [Cilium on kind](https://docs.cilium.io/en/stable/installation/kind/)
