# Kubernetes manifests

How the app runs on Kubernetes: what is where under `deploy/k8s/`, and how to
check and apply it. The design is the
[Platform TRD](<../2026-12-13 TRD - Platform, IaC & GitOps.md>); the order of work is the
[development plan](<../2026-12-15 Development Plan - Platform, IaC & GitOps.md>).
This page grows with each phase. It describes **K1.3–K3.2**: a kind cluster
made by Terraform (`make k8s-up`, K2.4) with Flux, which deploys the
operators, the Gateways, the data stores and the core services from Git in
order (K3.1). Since K3.2 Postgres and Kafka run on their operators, so the
app always comes through Flux; `K8S_FLUX=0` gives a bare cluster.

## Layout

| Path | What it holds |
| :--- | :--- |
| `deploy/k8s/base/<service>/` | One directory per core service (`iam-api`, `ledger-api`, `ledger-worker`, `fraud-engine`, `ledger-console`): Deployment, ConfigMap, ServiceAccount, and a Service (the three with an API) and a PodDisruptionBudget (those with 2 replicas). No namespace, image tag or Secret. |
| `deploy/k8s/base/migrations/` | Job `migrate-core`: init container `baseline` (compose's `migrate-baseline`), then `migrate up` (compose's `migrate`), on the `ledger-migrations` image. |
| `deploy/k8s/data/` | The data stores, all on the data node (K3.2, TRD §9): Postgres 17 as the CNPG `Cluster` `ledger-pg` (database `auth`, owner `auth` with CREATEDB) and the `Database` `money_out`; Kafka 4.4.0 as the Strimzi `Kafka` `ledger` with one dual-role KRaft node pool, and a `KafkaTopic` per topic (`ledger.events.v1` and the five `money-out.*`, compose's settings); Redis 7.4 and versitygw as StatefulSets with compose's images. The stateful objects carry `kustomize.toolkit.fluxcd.io/prune: disabled` (TRD §7.6). |
| `deploy/k8s/tests/prune-keeps-state/` | Test fixture: the local data overlay without the `Cluster`, the `Database` and the topics, for `scripts/k8s/prune-keeps-state.sh`. |
| `deploy/k8s/overlays/local/core/` | Namespace `core`, image tags, one replica each, and the Secrets from `secrets/*.env`. |
| `deploy/k8s/overlays/local/data/` | Namespace `data` (prune disabled too) and the data stores' Secrets: `postgres-app` (CNPG's basic-auth Secret for `auth`), Redis's `users.acl`, versitygw's keys. |
| `deploy/k8s/base/routes/` | HTTPRoutes: iam-api on Gateway `public`, ledger-console on `ops`. ledger-api has none (internal). |
| `platform/infrastructure/configs/{base,local}/` | Namespace `edge` and the Gateways `public` and `ops` (GatewayClass `cloud-provider-kind`): platform config since K3.1, applied before the data stores. |
| `platform/infrastructure/controllers/` | The operators (cert-manager, CloudNativePG, Strimzi, External Secrets), as HelmReleases of charts pinned in OCI registries (K3.1). |
| `platform/clusters/local/` | What Flux syncs: Flux itself, the `ledger-app` source and the reconciliation order `infra-controllers` → `infra-configs` → `data` → `apps-core` (TRD §7.3). |
| `platform/terraform/envs/local/` | The kind cluster (module `kind-cluster`: a control plane and workers `dmz`, `app`, `data`, TRD §5.2) and Flux (module `flux-bootstrap`): `make k8s-up` / `make k8s-down`. See [platform/README.md](../../platform/README.md). |
| `deploy/k8s/policies/` | Kyverno policies. `common-rules` is the workload baseline; for now it is only unit-tested (`policies/tests/`), K4.5 enforces it at admission. |
| `scripts/k8s/` | `lint.sh` (`make k8s-lint`), `parity.py` and its allowlist; `kind-load.sh`; `flux-order.sh` (waits for Flux's chain and checks its order); `smoke.sh` (`make k8s-smoke`); `test-integration.sh` (`make k8s-test-integration`); `prune-keeps-state.sh`; `dump.sh` (diagnostics). |
| `deploy/k8s/overlays/ci/core/` | The local core overlay with CI's freshly built images (tag `ci`, never pulled) and small requests. |
| `scripts/lib/runtime.sh` | What the smokes need from the stack, on compose or Kubernetes (`SMOKE_RUNTIME`). |

### What every app workload has (TRD §8)

- Probes: startup and liveness on `/healthz`, readiness on `/readyz`, all on
  the container port `http` (every service, worker and fraud engine included,
  serves both).
- Pod: `runAsNonRoot` as uid 65532 (the distroless `nonroot` user; the
  migrations run as 70, the image's `postgres` user), seccomp `RuntimeDefault`,
  no service account token, no service links,
  `terminationGracePeriodSeconds: 30` (above the 15 s `SHUTDOWN_TIMEOUT`).
- Container: read-only root filesystem, no privilege escalation, all
  capabilities dropped, CPU and memory requests and limits.
- Labels `app.kubernetes.io/name`, `app.kubernetes.io/part-of: fintech-ledger`,
  and `logging: alloy` on the pod (what Alloy will select in K3.8).
- Settings split as TRD §8.3 says: the ConfigMap `<service>` holds the
  non-secret settings (compose's defaults, with in-cluster hostnames such as
  `redis.data.svc.cluster.local`, or `ledger-pg-rw` and
  `ledger-kafka-bootstrap` for the operators' Services); the Secret
  `<service>` holds the rest,
  and each overlay provides it. The deployment's header lists its keys.

### The local Secrets

`overlays/local/*/secrets/` hold only the public dev values that
`.env.example` and `docker-compose.yml`'s defaults already publish
(`auth_dev_password`, `dev-fraud-token`, the hashed `LEDGER_CLIENTS`, …),
one file per Secret so that a service gets only its own keys. They are never
a real credential. K3.3 replaces them with ESO `ExternalSecret`s reading a
`local-secrets` namespace that Terraform seeds.

## Checks

```bash
make k8s-lint
```

It needs `kustomize`, `kubeconform`, `kyverno` and `python3` with PyYAML on
`PATH` (CI installs the versions pinned in
`.github/workflows/k8s-manifests.yml`). It runs:

1. `kustomize build` of every overlay, validated by `kubeconform -strict`
   against Kubernetes 1.37.0 (`K8S_VERSION`, kind v0.33.0's default node);
2. `kyverno test deploy/k8s/policies/tests`: every app workload passes each
   rule of `common-rules`, and a deliberately bad Deployment fails each one;
3. `scripts/k8s/parity.py`: every service in `docker-compose.yml` has a
   workload or container of the same name (`migrate` is `migrate-core`,
   `migrate-baseline` its init container `baseline`), or an entry with a
   reason in `scripts/k8s/parity-allowlist.yaml`. An allowlist entry that is
   no longer needed fails too.

CI runs the same on every PR that touches `deploy/k8s/`, `scripts/k8s/`,
`docker-compose.yml` or the `Makefile`.

## The local cluster

Tools: Docker (the core stack's four nodes use about 2.7 GiB; TRD §5.1),
kind v0.33, kubectl, kustomize.

Tools: `cd platform && mise install` (terraform, kubectl, kind, flux, …).

`make k8s-up` writes the cluster's kubeconfig to `.local/kubeconfig`, never
to `~/.kube/config` (which may point at a real cluster):
`export KUBECONFIG=$PWD/.local/kubeconfig` in every shell that works on it.
`make k8s-smoke` and the scripts in `scripts/k8s/` refuse any context but `kind-ledger`.

```bash
make images                                   # the 13 images, one at a time
make k8s-up LOAD_IMAGES=1                     # cluster, registry, cloud-provider-kind, Flux, images
export KUBECONFIG=$PWD/.local/kubeconfig
scripts/k8s/flux-order.sh                     # waits for Flux to deploy it all, checks the order
make k8s-smoke
make k8s-down                                 # destroys it all; leftovers.sh must find nothing
```

Your own images instead of GHCR's `main`: `make images IMAGE_TAG=ci`, then
`make k8s-up APPS_OVERLAY=ci LOAD_IMAGES=1 IMAGE_TAG=ci` (what
`kind-e2e.yml` does). Flux follows `main` unless `SYNC_REF=refs/heads/<branch>`
names a pushed branch.

On the cluster's data stores:

```bash
make k8s-test-integration      # make test-integration on 127.0.0.1:15432, 16379, 19094
scripts/k8s/prune-keeps-state.sh   # a commit dropping the database and topics deletes nothing
```

`make k8s-up` maps three NodePorts of the data node to the host (module input
`data_ports`): the CNPG primary on `127.0.0.1:15432` (Service
`ledger-pg-host`), Redis on `16379` (`redis-host`) and the Kafka broker's
listener `host` on `19094` (a nodeport listener advertising
`127.0.0.1:19094`), all from `overlays/local/data`. They aren't compose's
ports, so both stacks can run at once. Not `kubectl port-forward`: it exits on
the first connection the server resets, which the integration tests do on
purpose.

`make k8s-up` (`terraform apply` of `platform/terraform/envs/local`; run it
again to repair drift) makes:

- `ledger-registry` (`registry:3`) on `127.0.0.1:5001`, with a containerd
  `hosts.toml` on every node, so `docker push localhost:5001/<image>` and
  pods using `localhost:5001/<image>` work (TRD §5.3);
- the cluster `ledger` (module `kind-cluster`), context `kind-ledger`;
  the app and data nodes labelled
  `node.kubernetes.io/exclude-from-external-load-balancers`;
- `ledger-cloud-provider-kind`: cloud-provider-kind v0.12.0 as a container
  with the Docker socket and `--enable-lb-port-mapping`, so no `sudo`. It
  installs the Gateway API CRDs and the GatewayClass `cloud-provider-kind`,
  and runs each Gateway as an Envoy container whose port 80 is published on
  an ephemeral localhost port;
- Flux (module `flux-bootstrap`), following `main`'s `platform/clusters/local`
  (`SYNC_REF=refs/heads/<branch>` follows a pushed branch; `K8S_FLUX=0` skips
  Flux). Flux then deploys, each step once the one before is healthy
  (TRD §7.3): `infra-controllers` (the operators), `infra-configs` (the
  Gateways), `data` (the data stores), `apps-core` (the core services and
  their migration). The images are GHCR's `main` (or the loaded ones);
- with `LOAD_IMAGES=1`, `kind-load.sh`: the images `make images` built,
  loaded into the nodes as `ghcr.io/dydanz/<name>:main`, the names the
  overlays use (so nothing is pulled from GHCR).

Without `LOAD_IMAGES`, the nodes pull GHCR's `main` images (public once the
packages are made public after K1.2).

### Reaching the services

| Service | Locally | Why |
| :--- | :--- | :--- |
| iam-api | Gateway `public`: `docker port $(docker ps -q --filter label=io.x-k8s.cloud-provider-kind.gateway.name=ledger/edge/public) 80` | Public API. |
| ledger-console | `kubectl -n core port-forward svc/ledger-console 8090` → `http://localhost:8090` | It answers only on the hosts in `CONSOLE_ALLOWED_HOSTS` (host and port, a DNS-rebinding guard), and the `ops` Gateway's local port changes. Through `ops` it answers `/healthz` and refuses the rest with `host_not_allowed`. |
| ledger-api | `kubectl -n core port-forward svc/ledger-api 8081` | Internal by design: no route. |

### `make k8s-smoke`

Runs `smoke`, `smoke-ledger`, `smoke-iam`, `smoke-console` and
`smoke-fraud` (`SMOKES=` picks some) with `SMOKE_RUNTIME=k8s`: iam-api through
Gateway `public`, ledger-api and the console through port-forwards on their
compose ports. It also checks the `ops` Gateway: `/healthz` reaches the
console, and the console refuses the Gateway's own host. Logs go to
`.local/k8s-smoke/`.

`SMOKE_RUNTIME=k8s` changes what the smokes need from the stack itself
(`scripts/lib/runtime.sh`): an env value of a service is read from its
Deployment, ConfigMap and Secret; `iam-api bootstrap-superadmin` runs in a
one-off pod with iam-api's image, ServiceAccount, ConfigMap, Secret and
security settings (`kubectl run --rm -i`, the password on stdin); the
throwaway admin is cached in `.smoke/admin-k8s-kind-ledger`. Unset, the smokes
run on compose as before.

A Job's pod template can't change: `migrate-core` carries Flux's
`kustomize.toolkit.fluxcd.io/force: enabled`, so Flux recreates it when its
template changes (K3.1). K3.4 moves it into its own `migrations` step.

### In CI

`.github/workflows/kind-e2e.yml` runs on every PR that touches the
manifests, the code, the Dockerfiles or the scripts: it builds the six core
images (GHA build cache), `make k8s-up SYNC_REF=<the PR's branch>
APPS_OVERLAY=ci LOAD_IMAGES=1 IMAGE_TAG=ci`, waits for Flux to deploy the
operators, the data stores and `overlays/ci/core` (`flux-order.sh`), then
`make k8s-smoke`. On failure, `dump.sh` output (events, pods, Flux's objects,
the data stores' resources, every pod's logs, the smoke logs) is the
`kind-e2e-diagnostics` artifact. `nightly-local.yml` runs the same cluster on
GHCR's images every night and on PRs that change the environment, and adds
`make k8s-test-integration` and `prune-keeps-state.sh`.

### Differences from compose

- Postgres is CloudNativePG's image (`ghcr.io/cloudnative-pg/postgresql`
  17, minimal), not `postgres:17-alpine`; `auth` is the database owner with
  CREATEDB, not a superuser (compose's `auth` is the superuser). `money_out`
  is a CNPG `Database`, not compose's `money-out-db-init` one-shot.
- Kafka is Strimzi's image of the same version (4.4.0), its topics are
  `KafkaTopic`s instead of compose's `kafka-init` and `money-out-kafka-init`,
  and the host reaches the broker on 19094 (compose: 9094).
- Redis reads its four ACL users from a file (`--aclfile`) instead of the
  command line, so the passwords live in a Secret.
- versitygw runs as uid 65532 instead of root.
