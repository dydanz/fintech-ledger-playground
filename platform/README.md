# platform/

Infrastructure as code and GitOps for the ledger stack: the [Platform TRD](<../spec/2026-12-13 TRD - Platform, IaC & GitOps.md>) (§4.2, §6, §7) built in the phases of the [development plan](<../spec/2026-12-15 Development Plan - Platform, IaC & GitOps.md>). The app's own manifests stay in [`deploy/k8s/`](../spec/k8s/README.md).

## Layout

```
platform/
  mise.toml            pinned tools (terraform, tflint, trivy, kind, kubectl, kustomize, flux, kubeconform, cosign)
  terraform/
    .tflint.hcl        tflint for every module and environment
    modules/           kind-cluster (K2.2), flux-bootstrap (K2.3); gke/eks/network/data/ci-oidc (K6)
    envs/              local (K2.4); bootstrap-gcp/aws, gcp-dev, aws-dev (K6)
    tests/             *.tftest.hcl, mock providers, run from platform/terraform (tests.tf maps the providers)
      integration/     roots applied for real by scripts/tf/*-it.sh
  clusters/            local (K2.3), gke-dev, eks-dev: what Flux syncs
  infrastructure/      controllers and configs Flux installs (K3)
```

### `modules/kind-cluster`

The local cluster of TRD §5.2–§5.4: a control plane and one worker per zone (`dmz` and `data` tainted, `app` and `data` excluded from load balancers), the node image pinned by digest, a `registry:3` container on `127.0.0.1:5001` that every node pulls `localhost:5001/...` from (a `hosts.toml` mounted read-only into each node), and cloud-provider-kind as a container with load-balancer port mapping. Inputs: `kubeconfig_path` (never `~/.kube/config`, which may point at a real cluster) and `work_dir` (shared with Docker). The apply also writes the `local-registry-hosting` ConfigMap and waits for the GatewayClass, so it needs `kubectl`. `envs/local` (K2.4) uses it; until then `scripts/k8s/kind-up.sh` stays.

`scripts/tf/kind-cluster-it.sh` applies it for real (`tests/integration/kind-cluster`), checks nodes, taints, labels, the registry (a pod pulls through it) and the GatewayClass, plans again (no changes), destroys and checks that nothing is left. CI runs it in `terraform.yml`'s `kind-cluster` job.

## Tools

```bash
cd platform && mise install    # the versions in mise.toml, on PATH inside platform/
```

CI installs the same versions with `jdx/mise-action`. Renovate proposes upgrades (`renovate.json`); each one is a PR with test evidence.

## Checks

| Command | What | CI |
| :--- | :--- | :--- |
| `make tf-check` | `terraform fmt -check`, `validate` in every module, environment and integration root, `tflint --recursive`, `trivy config` (HIGH and CRITICAL fail), `terraform test` with mock providers | `.github/workflows/terraform.yml` job `check`, on PRs touching `platform/terraform/`, `platform/mise.toml` or `scripts/tf/` |
| `scripts/tf/kind-cluster-it.sh` | `kind-cluster` applied, checked and destroyed for real (Docker, about 3 minutes) | same workflow, job `kind-cluster` |

No check here needs a cloud account or a cluster. Infrastructure-only PRs (`platform/`, `deploy/k8s/`, `deploy/kind/`, `scripts/k8s/`, the platform workflows) skip the 45-minute compose e2e (`money-out-e2e.yml`); app PRs don't run Terraform.

## State

Terraform state is never committed (`.gitignore`): `envs/local` keeps a local file on the machine that applied it; the cloud environments use a GCS or S3 backend made by `envs/bootstrap-*` (TRD §6.3). `.terraform.lock.hcl` of an environment and of `terraform/` (the tests' root) is committed; a module's is not.

## Ownership

`/platform/` has a CODEOWNERS entry (`.github/CODEOWNERS`), which takes effect once branch protection requires code-owner reviews.
