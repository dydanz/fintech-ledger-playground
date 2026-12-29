# platform/

Infrastructure as code and GitOps for the ledger stack: the [Platform TRD](<../spec/2026-12-13 TRD - Platform, IaC & GitOps.md>) (§4.2, §6, §7) built in the phases of the [development plan](<../spec/2026-12-15 Development Plan - Platform, IaC & GitOps.md>). The app's own manifests stay in [`deploy/k8s/`](../spec/k8s/README.md).

## Layout

```
platform/
  mise.toml            pinned tools (terraform, tflint, trivy, kind, kubectl, kustomize, flux, kubeconform, cosign)
  terraform/
    .tflint.hcl        tflint for every module and environment
    modules/           kind-cluster (K2.2), flux-bootstrap (K2.3), local-secrets (K3.3), partner-banks (K5.3), argocd-bootstrap (K5.7); network-gcp, gke-cluster, data-gcp, ci-oidc-gcp (K6.1); network-aws, eks-cluster, data-aws, ci-oidc-aws (K6.2); app-env (K6.3)
    envs/              local (K2.4), local-argo (K5.7: Argo CD instead of Flux); bootstrap-gcp, bootstrap-aws, gcp-dev, aws-dev (K6.3) and cloud-flux (K6.4), never applied before K7
    tests/             *.tftest.hcl, mock providers, run from platform/terraform (tests.tf maps the providers)
      integration/     roots applied for real by scripts/tf/*-it.sh
  clusters/            local (K2.3), gke-dev, eks-dev (K6.4, on cloud/): what Flux syncs; local-argo (K5.7): what Argo CD syncs
  infrastructure/      what Flux installs before the app (K3.1): controllers/ (operators), configs/{base,local,gke,eks}/ (Gateways, the secret store), clouds/{gke,eks}/ (what the operators and observability need there, K6.4)
  docs/                argo-vs-flux.md (K5.7)
```

### `modules/kind-cluster`

The local cluster of TRD §5.2–§5.4: a control plane and one worker per zone (`dmz` and `data` tainted, `app` and `data` excluded from load balancers), the node image pinned by digest, a `registry:3` container on `127.0.0.1:5001` that every node pulls `localhost:5001/...` from (a `hosts.toml` mounted read-only into each node), and cloud-provider-kind as a container with load-balancer port mapping. Inputs: `kubeconfig_path` (never `~/.kube/config`, which may point at a real cluster) and `work_dir` (shared with Docker). The apply also writes the `local-registry-hosting` ConfigMap and waits for the GatewayClass, so it needs `kubectl`. `envs/local` uses it (`make k8s-up`).

Since K5.3 it also makes the partner network (TRD §11.5, input `partner_network`, default `partners` on `172.29.0.0/24`): a Docker bridge network with only the `dmz` node attached, at a fixed address (`172.29.0.2`). Docker drops traffic between bridge networks, so the `app` and `data` nodes, and every pod on them, have no route to it: the egress waypoint on the `dmz` node is the only way to the banks, and bank C's callbacks come in on the Gateway `partner`'s NodePort at that address. Output `partner_network` passes it on (`envs/local` writes `partner_cidr` and `partner_dmz_ip` into `flux-runtime-info`).

`scripts/tf/kind-cluster-it.sh` applies it for real (`tests/integration/kind-cluster`), checks nodes, taints, labels, the registry (a pod pulls through it) and the GatewayClass, plans again (no changes), destroys and checks that nothing is left. CI runs it in `terraform.yml`'s `kind-cluster` job.

### `modules/flux-bootstrap`

Flux on any cluster (TRD §6.2, §7.2), the same module for every environment. It wraps Flux Operator's own bootstrap module ([`controlplaneio-fluxcd/flux-operator-bootstrap/kubernetes`](https://github.com/controlplaneio-fluxcd/terraform-kubernetes-flux-operator-bootstrap), pinned): Terraform owns a bootstrap namespace and a Helm release whose Job installs Flux Operator and applies the environment's `FluxInstance` only if they are missing (or not yet adopted by Flux), waits for it to be Ready, then deletes its temporary ServiceAccount, cluster-admin ClusterRoleBinding and ConfigMap. Flux then reconciles the `FluxInstance` from Git, so upgrading Flux is a commit, not a Terraform run.

- Input `instance_yaml`: `file("platform/clusters/<env>/flux-system/flux-instance.yaml")`, applied byte for byte. It must be named `flux` in `flux-system`, sync `platform/clusters/<env>` and ask for Flux 2.7 or later.
- Input `sync_ref` (optional): a branch for the cluster to follow instead of `main`. It goes into the ConfigMap `flux-runtime-info`, which the bootstrap and Flux both substitute into the manifests (`${sync_ref:=refs/heads/main}`), so the cluster stays on that branch after Flux takes over. CI uses it to test a branch before it merges.
- Input `runtime_vars` (optional, K3.2): more variables for `flux-runtime-info`, e.g. `apps_overlay = "ci"`, which `platform/clusters/local/apps.yaml` reads to deploy `overlays/ci/core` (the images `kind-e2e.yml` built) instead of `overlays/local/core`.
- Input `distribution_version` (optional): bootstrap another Flux than Git's; the integration test uses an older one to show Flux upgrading itself.
- The caller configures the `kubernetes` and `helm` providers (from `kind-cluster`'s outputs locally). No Git credential while the repository is public.

`scripts/tf/flux-bootstrap-it.sh` creates a cluster and bootstraps Flux 2.9 in one apply (`tests/integration/flux-bootstrap`), then checks: the Job succeeded and removed its RBAC, Flux owns the `FluxInstance` and follows the branch, Flux upgraded itself to Git's version, Flux's own objects Ready (what `platform/clusters/local` deploys next is the nightly's test), a second plan has no changes, re-running the Job changes nothing; then destroys. CI runs it in `terraform.yml`'s `flux-bootstrap` job.

### `modules/local-secrets`

The local cluster's secret store (TRD §10, K3.3): what Secret Manager or Secrets Manager hold in the cloud, as Secrets in namespace `local-secrets` that External Secrets' `kubernetes` provider reads (the `ClusterSecretStore` `app-secrets` in `infrastructure/configs/local`).

- Secret `app-env`: one entry per key of input `keys`, its value from input `dotenv` (`.env.example`), else from a `${KEY:-default}` in input `compose` (`docker-compose.yml`). A key in neither fails the plan. Public dev values only, so they may sit in the local state.
- Secret `money-out-keys`: a Job runs `bank-simulator keygen` into a memory-backed volume, then kubectl (in Flux Operator's bootstrap image, pinned by digest) stores the files unless the Secret exists. Terraform never sees the keys; `make k8s-secrets-check` shows they are in no commit.
- ServiceAccount `eso-reader`: `get` on those two Secrets only (the store's identity). The namespace enforces the `restricted` Pod Security level.

`tests/local_secrets.tftest.hcl` checks the values come from the repository's files (and `.env.example` wins), a missing key or a key that isn't an env name fails, the reader's RBAC, and that the keys are made in the cluster.

### `modules/partner-banks`

The banks of the local cluster (TRD §11.5, K5.3): one `bank-simulator` container per stub bank contract (a–d) on the partner network at `.11`–`.14`, as a real bank is a host on another network, with its port on `127.0.0.1:18191`–`18194` for the e2e suite and the checks. Their settings are compose's (the credentials from `local-secrets`' dev values); bank A's public key is copied out of the cluster's `money-out-keys` into `.local/kind/partner-keys` (the private half never leaves the cluster). `envs/local` creates them with the money-out component and writes each address into `flux-runtime-info` (`bank_sim_<x>_ip`), the endpoints of the egress gateway's ServiceEntries (`infrastructure/configs/base/edge/egress.yaml`). The image is GHCR's `main` as of the apply, or `bank-simulator:local` when the apps' images are loaded into kind: image automation doesn't follow it, it isn't in the cluster.

### `modules/argocd-bootstrap` and `envs/local-argo` (K5.7)

Argo CD on a second kind cluster, the learning exercise of TRD §7.1. `envs/local-argo` (`make k8s-argo-up` / `make k8s-argo-down`) makes the cluster `ledger-argo`, with kubeconfig `.local/kubeconfig-argo`, registry port 5002 and no partner network or host ports, so it can run beside `envs/local`'s. It also seeds the same secret store (`seed-secrets.tf`, the same keys) and calls `argocd-bootstrap`.

`argocd-bootstrap` installs the argo-cd chart, with these settings:
- sync impersonation on;
- the `Application` health check;
- the plugin `kustomize-envsubst` as a repo-server sidecar.

Then it applies, with `kubectl`, the account `argocd:platform` (cluster-admin), the AppProject `platform` and the root Application. The root follows `platform/clusters/local-argo` at `sync_ref`, with the runtime values as plugin variables. Mock tests: `tests/argocd_bootstrap.tftest.hcl`. What Argo CD then does, and how it compares with Flux: [`docs/argo-vs-flux.md`](docs/argo-vs-flux.md).

### The GCP modules (K6.1): `network-gcp`, `gke-cluster`, `data-gcp`, `ci-oidc-gcp`

Plan-only: they are tested with a mock provider on every PR and have never been applied. The first real apply is K7's, with its own go-ahead (TRD §6.5 lists what the mocks can't show).

- **`network-gcp`**: a VPC, one subnet for the nodes with a pod range per zone, Cloud NAT for the nodes and the `dmz` and `app` pods (the data pods have no way out), firewall rules between the zones by pod range and node tag, and the private range Cloud SQL gets its address from.
- **`gke-cluster`**: a zonal Standard cluster with kind's shape: private nodes, one pool per zone with the zone's label, taint (`dmz`, `data`), network tag and pod range, Dataplane V2, Workload Identity, spot nodes by default. The API answers `api_authorized_cidrs` only, /24 or narrower, and nobody by default.
- **`data-gcp`**: Cloud SQL Postgres 17 on a private address with the databases `auth` and `money_out`, the archive bucket under a retention policy, and the secrets `app-env` and `money-out-keys`, which only External Secrets' ServiceAccount may read. The secret values come in as the ephemeral input `app_env` and are never in the state; bump `secrets_revision` to write new ones.
- **`ci-oidc-gcp`**: Workload Identity Federation for GitHub Actions. A job gets in only from this repository, on `refs/heads/main`, and then only as the service account of its own workflow file in its own GitHub environment.

`deletion_protection` is on by default in `gke-cluster` and `data-gcp`: destroying them takes an apply with it off first. `archive_retention_locked` is on by default too and **can't be undone**: a locked bucket can't be deleted while it holds an object younger than `archive_retention_days`.

### The AWS modules (K6.2): `network-aws`, `eks-cluster`, `data-aws`, `ci-oidc-aws`

Plan-only, as the GCP ones, and the same shape:

- **`network-aws`**: a VPC with a private subnet and a security group per zone, public subnets for the load balancers and one NAT gateway, and subnets with no route out for the control plane's interfaces and RDS. The nodes use one availability zone unless `node_availability_zones` says 2.
- **`eks-cluster`**: EKS with one spot node group per zone (label, taint, subnets, security group), the VPC CNI enforcing NetworkPolicies, EKS Pod Identity, the EBS CSI driver with a default StorageClass, and the role of the AWS Load Balancer Controller. The API has no public endpoint until `api_authorized_cidrs` names a range, /24 or narrower. Only `admin_principal_arns` administer the cluster: whoever ran Terraform doesn't.
- **`data-aws`**: RDS Postgres 17 (TLS only, reached from the app zone alone) with the database `auth`, the archive bucket with Object Lock in compliance mode and an S3 endpoint in the VPC for it, the secrets `<name>/app-env` and `<name>/money-out-keys`, and the roles of External Secrets and ledger-worker. RDS makes one database: `money_out` is made in the cluster, before the migrations. `app_env` and `secrets_revision` work as in `data-gcp`.
- **`ci-oidc-aws`**: GitHub's OIDC provider and a role per workflow, with the conditions of `ci-oidc-gcp`.

`deletion_protection` is on by default here too. Object Lock **can't be undone**: nobody, the root user included, deletes an object before `archive_retention_days`, so an environment that lives for a day sets 1.

### The cloud environments (K6.3): `envs/gcp-dev`, `envs/aws-dev`, `envs/bootstrap-gcp`, `envs/bootstrap-aws`

None has been applied, and none is before K7. Every PR plans all four whole with mock providers (`tests/envs_gcp.tftest.hcl`, `tests/envs_aws.tftest.hcl`), so a change to a module that breaks an environment fails on its own PR.

- **`envs/bootstrap-gcp`, `envs/bootstrap-aws`**: applied once, by hand, with a local state: the versioned state bucket `ledger-tfstate-<project or account>`, the identities of the cloud workflows (`plan`, `apply`, `destroy`, `drift`) and, on GCP, the project's APIs. `plan` and `drift` only read. The other two change this environment and have no role inside a cluster. They can't grant project roles beyond the nodes' (GCP) or change their own roles (AWS).
- **`envs/gcp-dev`, `envs/aws-dev`**: the environment itself, in Jakarta, on spot nodes. The state is in the bootstrap's bucket, whose name isn't in Git because it carries the account: `terraform init -backend-config=bucket=ledger-tfstate-<project or account>`. Inputs: the project or account, `api_authorized_cidrs`, and on AWS `admin_principal_arns`.
- **`modules/app-env`** makes the services' secrets, every one random, with `.env.example`'s clients and operations. The values are ephemeral: written to Postgres and the secret manager when `secrets_revision` changes, never kept in a state or plan. If an apply fails between the two writes, bump `secrets_revision`.
- **To destroy:** `apply -var deletion_protection=false`, then `destroy`. The archive retention is one day in both, unlocked on GCP; on AWS nobody can delete an archived object before that day is over, so archive nothing there that must be gone the same day.

Terraform stops at the clouds' APIs: Flux goes in by hand once a cluster is up, because CI never touches one (TRD §13.1).

### The cloud clusters (K6.4): `clusters/gke-dev`, `clusters/eks-dev`, `envs/cloud-flux`

What Flux runs on the clusters of `envs/gcp-dev` and `envs/aws-dev`. No cluster has run it yet; `make k8s-lint` renders it whole.

- **`clusters/cloud`** is the local reconciliation order for both, on `infrastructure/clouds/<cloud>`, `infrastructure/configs/<cloud>` and `deploy/k8s/overlays/<cloud>`. `clusters/gke-dev` and `clusters/eks-dev` add the FluxInstance, which names the cloud, and `images.yaml`, the digests that cluster runs. A digest changes by pull request only.
- **money-out is off**: it needs banks to call, and the simulators are containers beside the kind cluster. `clusters/<cluster>/money-out` is kept building for when there are.
- **`scripts/k8s/cloud.py`** (in `make k8s-lint`) compares every object with the local cluster's and prints the kinds that differ. A difference that isn't on its list fails: add one there, with its reason, or take it out.
- **`envs/cloud-flux`** installs Flux, once per cluster. A person applies it, as an administrator of the cluster; its `main.tf` has the commands. It takes the cluster's address and login from the environment's output `flux` and reads no kubeconfig. That output also has the values the manifests read as Flux variables: Postgres' address, the network ranges, the project or region.
- **Who gets in:** `public` and `partner` take one address range each, nobody until `envs/cloud-flux` is given `runtime_vars = { public_client_cidr = "…" }`. The listeners are plain HTTP until there is a hostname and a certificate, so the range is never everyone. `ops` has an internal load balancer.
- **The archive** on EKS is the S3 bucket Terraform made with its lock: `ledger-worker` signs in with its Pod Identity, without an access key, and reaches S3 at an endpoint inside the VPC. On GKE it goes to versitygw in the cluster, as locally (TRD R2, Q5). Partitions are archived after seven years (`LEDGER_ARCHIVE_AFTER`), so on a cloud day the archiver only checks the bucket's lock.
- **Before destroying an environment by hand** (`scripts/tf/cloud-destroy.sh` does it from the cloud's side), delete what the cluster itself made at the cloud: `flux suspend kustomization --all -A`, then the Gateways' load balancers (`kubectl delete gateways -A --all`) and the volumes (`kubectl delete pvc -A --all`). Terraform doesn't know them, and a load balancer left behind keeps the network from being deleted.

### The cloud workflows (K6.5): off

Every job in them is skipped until the repository variable `CLOUD_ENABLED` is `true`. That is K7's, on a day with a go-ahead.

| Workflow | When | What |
| :--- | :--- | :--- |
| `cloud-plan-apply.yml` (jobs in `cloud-env.yml`) | a merge that touches `platform/terraform/`, or by hand | Plans each environment with an identity that only reads, and lists the changes in the job's summary. The apply waits for the reviewer of the GitHub environment `cloud`, plans again, and stops if the changes aren't the approved ones. |
| `drift.yml` | 22:30 WIB | Plans an environment that is up; any change fails the job. |
| `cloud-destroy.yml` | 00:30 WIB, or by hand | `scripts/tf/cloud-destroy.sh`: deletion protection off, the cluster, the load balancers and volumes its controllers left (`cloud-sweep.sh`), the rest, then a check that nothing is left. It asks nobody. |
| `images.yml`, job `promote` | after a build of `main` | Opens or updates the pull request that moves `clusters/{gke,eks}-dev` to the new digests (`scripts/k8s/cloud-digests.py`). |

The logs are public, so they name resources and actions and never a value (`scripts/tf/cloud-plan.sh`, `scripts/tf/apply.sh`). A pull request gets no cloud identity, not even to read: it plans with the mock providers.

**Before turning them on**, once per cloud account:

1. A project or account for this environment alone, with a budget alert.
2. Two GitHub environments, both limited to `main`: `cloud` **with a required reviewer**, and `cloud-unattended` without. GitHub makes a missing environment by itself, without any protection, so an apply would ask nobody: make them first.
3. `envs/bootstrap-gcp` or `envs/bootstrap-aws` applied by hand.
4. Repository variables: `GCP_PROJECT_ID` and `GCP_PROJECT_NUMBER`, or `AWS_ACCOUNT_ID`; `CLOUD_ENVS`, the environments in use, e.g. `["gcp-dev"]`.
5. Secrets: `CLOUD_API_AUTHORIZED_CIDRS`, e.g. `{"laptop":"203.0.113.7/32"}`, and on AWS `AWS_ADMIN_PRINCIPAL_ARNS`, both JSON on one line.
6. For `promote`: a GitHub App on this repository with write access to contents and pull requests; its client id in the variable `PROMOTE_APP_CLIENT_ID`, its key in the secret `PROMOTE_APP_PRIVATE_KEY`.
7. `CLOUD_ENABLED` = `true`. Turn it off only after the environments are down: it turns the nightly destroy off too.

### `envs/local`: `make k8s-up` / `make k8s-down`

The laptop cluster (TRD §6.3): `kind-cluster`, `local-secrets` (the secret store External Secrets reads, `seed-secrets.tf`, K3.3) and `flux-bootstrap`, Flux following `main`. State is a local file in this directory, never shared. The kubeconfig is the repository's `.local/kubeconfig`.

```bash
cd platform && mise install && cd ..
make k8s-up                       # cluster, registry, cloud-provider-kind, secret store, Flux (about 2 minutes on a runner)
export KUBECONFIG=$PWD/.local/kubeconfig
flux get all -A
make k8s-down                     # terraform destroy, then platform/scripts/leftovers.sh must find nothing
```

`K8S_FLUX=0` skips Flux: a bare cluster, with no operators and so no app (since K3.2 the data stores need the operators). `SYNC_REF=refs/heads/<branch>` makes Flux follow a pushed branch. `APPS_OVERLAY=ci` makes Flux deploy `overlays/ci/core` (env input `apps_overlay`). `LOAD_IMAGES=1` loads the images `make images` built (`IMAGE_TAG`). `kind-e2e.yml` runs `make k8s-up SYNC_REF=<the PR's branch> APPS_OVERLAY=ci LOAD_IMAGES=1 IMAGE_TAG=ci`.

Both targets run Terraform through `scripts/tf/apply.sh`, which prints the JSON UI stream's messages (resources and actions) instead of the text plan. The text plan of a destroy or replace shows every attribute, and the kind provider doesn't mark the cluster's admin `client_key` sensitive, so `terraform destroy` printed the key. Don't run `terraform destroy` or `plan -destroy` by hand where the output is kept; the nightly fails if `PRIVATE KEY` appears in the `k8s-up` or `k8s-down` output.

`platform/scripts/leftovers.sh` prints each thing a destroy left (a container on the `kind` network, a `ledger-*` container, a load-balancer proxy, the `kind-ledger` context, a resource in the state) and exits 1; on a clean machine it prints nothing.

`.github/workflows/nightly-local.yml` runs `make k8s-up`, waits until Flux has deployed everything in order (`scripts/k8s/flux-order.sh`), runs `make k8s-secrets-check` (every Secret synced by External Secrets, the generated keys in no commit), `make k8s-smoke` against it, `make k8s-test-integration` against its Postgres, Kafka and Redis, and `scripts/k8s/prune-keeps-state.sh` (a commit that drops the database and the topics deletes nothing, TRD §7.6), then `make k8s-down`: every night at 02:30 WIB, on PRs that change the environment or what Flux deploys, and when started by hand; Flux then follows the PR's or the chosen branch.

## `infrastructure/`: what Flux installs before the app

The start of the reconciliation order (TRD §7.3), as Flux Kustomizations in `platform/clusters/local/infrastructure.yaml`:

| Step | Path | What |
| :--- | :--- | :--- |
| `infra-controllers` | `infrastructure/controllers/` | cert-manager v1.21.3, CloudNativePG (chart 0.30.0) and its Barman Cloud plugin (chart 0.9.0, K5.4), Strimzi 1.4.0, External Secrets 2.15.0: an `OCIRepository` (the chart from its OCI registry) and a `HelmRelease` each, CRDs installed and upgraded by the chart |
| `infra-configs` | `infrastructure/configs/local/` (on `configs/base/`) | namespace `edge` and the Gateways `public`, `ops`; the `ClusterSecretStore` `app-secrets` (K3.3: External Secrets' `kubernetes` provider on namespace `local-secrets`, which `envs/local` seeds) |

Then `platform/clusters/local/apps.yaml`: `data` (`deploy/k8s/overlays/local/data`) and `apps-core` (`deploy/k8s/overlays/local/core`). Every step has `wait: true`, so it is Ready only when everything it applied is, and the next one starts only then.

## Tools

```bash
cd platform && mise install    # the versions in mise.toml, on PATH inside platform/
```

CI installs the same versions with `jdx/mise-action`. Renovate proposes upgrades (`renovate.json`); each one is a PR with test evidence.

## Checks

| Command | What | CI |
| :--- | :--- | :--- |
| `make tf-check` | `terraform fmt -check`, `validate` in every module, environment and integration root, `tflint --recursive`, `trivy config` (HIGH and CRITICAL fail), `terraform test` with mock providers. The google provider and tflint's google ruleset are downloaded once, into `.local/tf-plugin-cache` and `~/.tflint.d` | `.github/workflows/terraform.yml` job `check`, on PRs touching `platform/terraform/`, `platform/clusters/`, `platform/mise.toml` or `scripts/tf/` |
| `scripts/tf/kind-cluster-it.sh` | `kind-cluster` applied, checked and destroyed for real (Docker, about 3 minutes) | same workflow, job `kind-cluster` |
| `make k8s-up` / `make k8s-down` | the local environment applied, Flux Ready, destroyed, nothing left | `nightly-local.yml` (nightly, and PRs changing the environment) |
| `scripts/tf/flux-bootstrap-it.sh` | a cluster with Flux bootstrapped for real, Flux's self-upgrade from Git, then destroyed (Docker and GitHub access) | same workflow, job `flux-bootstrap` |
| `make k8s-lint` | also builds `platform/clusters/<env>` and validates it with kubeconform (Flux CRD schemas), and compares the cloud clusters with the local one (`scripts/k8s/cloud.py`, K6.4) | `k8s-manifests.yml` |

No check here needs a cloud account or a cluster. Infrastructure-only PRs (`platform/`, `deploy/k8s/`, `scripts/k8s/`, the platform workflows) skip the 45-minute compose e2e (`money-out-e2e.yml`); app PRs don't run Terraform.

## State

Terraform state is never committed (`.gitignore`): `envs/local` keeps a local file on the machine that applied it; the cloud environments use a GCS or S3 backend made by `envs/bootstrap-*` (TRD §6.3). `.terraform.lock.hcl` of an environment and of `terraform/` (the tests' root) is committed; a module's is not.

## Ownership

`/platform/` and each zone's directories have CODEOWNERS entries (`.github/CODEOWNERS`, K4.4), which take effect once branch protection requires code-owner reviews. The zone tenants that confine each zone's Flux Kustomization to its namespace are platform code: `clusters/local/tenants` (spec/k8s/README.md, Zone tenants).
