# Kubernetes manifests

How the app runs on Kubernetes: what is where under `deploy/k8s/`, and how to
check and apply it. The design is the
[Platform TRD](<../2026-12-13 TRD - Platform, IaC & GitOps.md>); the order of work is the
[development plan](<../2026-12-15 Development Plan - Platform, IaC & GitOps.md>).
This page grows with each phase. It describes **K1.3–K3.6**: a kind cluster
made by Terraform (`make k8s-up`, K2.4) with Flux, which deploys the
operators, the Gateways, the data stores, the schema, the core services and
the money-out component from Git in order (K3.1–K3.6). Since K3.2 Postgres and Kafka run on their operators, so the
app always comes through Flux; `K8S_FLUX=0` gives a bare cluster.

## Layout

| Path | What it holds |
| :--- | :--- |
| `deploy/k8s/base/<service>/` | One directory per core service (`iam-api`, `ledger-api`, `ledger-worker`, `fraud-engine`, `ledger-console`): Deployment, ConfigMap, ServiceAccount, and a Service (the three with an API) and a PodDisruptionBudget (those with 2 replicas), and an `ExternalSecret` for its Secret (K3.3). No namespace or image tag. |
| `deploy/k8s/migrations/` | The schema step, outside `base` since K3.4: Job `migrate-core` (init containers `baseline`, compose's `migrate-baseline`, and `migrate`, then container `migrate-payout`) and Job `migrate-money-out`, on the `ledger-migrations` image; their ServiceAccount and `ExternalSecret`. |
| `deploy/k8s/data/` | The data stores, all on the data node (K3.2, TRD §9): Postgres 17 as the CNPG `Cluster` `ledger-pg` (database `auth`, owner `auth` with CREATEDB) and the `Database` `money_out`; Kafka 4.4.0 as the Strimzi `Kafka` `ledger` with one dual-role KRaft node pool, and a `KafkaTopic` per topic (`ledger.events.v1` and the five `money-out.*`, compose's settings); Redis 7.4 and versitygw as StatefulSets with compose's images; their Secrets as `ExternalSecret`s (`externalsecrets.yaml`: `postgres-app`, CNPG's basic-auth Secret for `auth`; `redis` and `redis-acl`, Redis's `users.acl` rendered from the four passwords; `archive-store`, versitygw's keys). The stateful objects carry `kustomize.toolkit.fluxcd.io/prune: disabled` (TRD §7.6). Backups (`backups.yaml`, K5.4): the `ObjectStore` `ledger-pg-backups` (bucket `pg-backups` in versitygw) and the `ScheduledBackup` `ledger-pg-daily`. |
| `deploy/k8s/components/money-out/` | The money-out component (K3.6, TRD §8.4), compose's profile `money-out`: `money-out-middleware` and `payout-adapter` (2 replicas, PDBs) and `bank-middleware-a…d` (1 each, TRD §16 R7), each with its ConfigMap, Service, ServiceAccount and `ExternalSecret`s (its tokens; the generated keys it reads as files under `/keys`); `routes/`: bank-middleware-c's callback path on Gateway `partner`; and `config/money-out` (MOM's `routing.yaml` as the ConfigMap `money-out-routing`). A Kustomize `Component`, without namespace or image tags. |
| `deploy/k8s/tests/prune-keeps-state/` | Test fixture: the local data overlay without the `Cluster`, the `Database` and the topics, for `scripts/k8s/prune-keeps-state.sh`. |
| `deploy/k8s/overlays/local/migrations/` | Namespace `core` (created by this step, the first in it) and the migrations image tag. |
| `deploy/k8s/overlays/local/core/` | Image tags, one replica each, in namespace `core`. |
| `deploy/k8s/overlays/local/money-out/` | Namespace `money-out`, image tags, one MOM and one payout-adapter, and bank-middleware-c's callback URL (the `partner` Gateway's NodePort on the dmz node's partner address, below). |
| `deploy/k8s/overlays/local/data/` | Namespace `data` (prune disabled too), the NodePorts and the Kafka listener `host` for `make k8s-test-integration`. |
| `deploy/k8s/base/routes/` | HTTPRoutes: iam-api on Gateway `public`, ledger-console on `ops`. ledger-api has none (internal). |
| `platform/infrastructure/configs/{base,local}/` | Namespace `edge` and the Gateways `public`, `ops` and `partner` (K3.6; routes only from `money-out`) (GatewayClass `istio` since K5.1; on kind their Envoy pods run on the dmz node): platform config since K3.1, applied before the data stores. The `ClusterSecretStore` `app-secrets` (K3.3). The mesh's `PeerAuthentication` STRICT (K5.1). The waypoints of `core` and `money-out`, the policy `waypoint-only` and the waypoints' own NetworkPolicies (`waypoints.yaml`, K5.2). The egress gateway: edge's waypoint `egress` on the dmz node, a `ServiceEntry` and an `AuthorizationPolicy` per bank (`edge/egress.yaml`, K5.3), and the Gateway `partner`'s pinned NodePort (`edge/gateway-partner.yaml`). |
| `platform/infrastructure/controllers/istio*.yaml` | Istio 1.32.2 in ambient mode (K5.1): HelmReleases `istio-base`, `istiod`, `istio-cni`, `ztunnel` from Istio's Helm repository, and `istio-system`'s NetworkPolicies. |
| `platform/infrastructure/observability/` | Namespace `observability` (K3.8, TRD §14): Loki (StatefulSet), Alloy (DaemonSet), Grafana, with compose's images and their configuration from `deploy/loki`, `deploy/alloy` and `deploy/grafana` (each folder's `kustomization.yaml` makes the ConfigMaps); kube-prometheus-stack (Prometheus, its operator, kube-state-metrics) as a HelmRelease, with PodMonitors for Flux and CloudNativePG. The Flux Kustomization `observability`, after `infra-configs`. |
| `platform/infrastructure/controllers/` | The operators (cert-manager, CloudNativePG, Strimzi, External Secrets), as HelmReleases of charts pinned in OCI registries (K3.1). CloudNativePG's Barman Cloud plugin (`barman-cloud.yaml`, K5.4). |
| `platform/clusters/local/` | What Flux syncs: Flux itself, the `ledger-app` source and the reconciliation order `infra-controllers` → `infra-configs` → `data` → `migrations` → `apps-core` (TRD §7.3), the last two rendered by the `ResourceSet` `apps`, which also renders `apps-money-out` when the runtime variable `money_out` is enabled (K3.6); `image-automation/`: the image providers, `pins.yaml` and the GitHub commit-status alert (K3.5). |
| `platform/terraform/envs/local/` | The kind cluster (module `kind-cluster`: a control plane and workers `dmz`, `app`, `data`, TRD §5.2, and the partner network, K5.3), the secret store (module `local-secrets`, K3.3), the bank simulators as containers on the partner network (module `partner-banks`, K5.3) and Flux (module `flux-bootstrap`): `make k8s-up` / `make k8s-down`. See [platform/README.md](../../platform/README.md). |
| `deploy/k8s/policies/` | Kyverno policies. `common-rules` is the workload baseline; for now it is only unit-tested (`policies/tests/`), K4.5 enforces it at admission. |
| `scripts/k8s/` | `lint.sh` (`make k8s-lint`), `parity.py` and its allowlist; `kind-load.sh`; `flux-order.sh` (waits for Flux's chain and checks its order); `smoke.sh` (`make k8s-smoke`); `leader-once.sh` (`make k8s-leader-once`, in `k8s-smoke`, K3.9); `test-integration.sh` (`make k8s-test-integration`); `prune-keeps-state.sh`; `migrations-rerun.sh` (a new migrations image reruns the Jobs, K3.4); `image-automation-check.sh` (K3.5); `image-automation-hold.sh` (holds the image providers during a check run); `money-out-check.sh` (K3.6); `egress-check.sh` (`make k8s-egress`, K5.3); `restore-drill.sh` (`make k8s-restore-drill`, K5.4; `PHASE=export|import` for K5.6); `upgrade-drill.sh` (`make k8s-upgrade-drill`, K5.6) and `s3mirror` (Go); `scripts/chaos/run-k8s.sh` (`make k8s-chaos`, K5.5); `e2e-money-out.sh` (`make k8s-e2e-money-out`, K3.7); `observability-check.sh` (`make k8s-observability-check`, K3.8); `render-apps.py` (in `make k8s-lint`: the `ResourceSet` rendered offline); `secret-classes.py` (in `make k8s-lint`); `cloud.py` (in `make k8s-lint`: the cloud clusters differ from the local one only as listed, K6.4); `secrets-check.sh` (`make k8s-secrets-check`); `dump.sh` (diagnostics). |
| `deploy/k8s/overlays/ci/core/`, `overlays/ci/migrations/` | The local overlays with CI's freshly built images (tag `ci`, never pulled) and small requests. |
| `deploy/k8s/overlays/ci/money-out/` | The same for the money-out component, with compose's e2e project settings and a second MOM (K3.7, `make k8s-e2e-money-out`); Terraform gives bank C the e2e timings. |
| `deploy/k8s/overlays/{gke,eks}/` | The cloud environments' overlays (K6.4): the base's two replicas, Postgres outside the cluster (`components/managed-postgres`: connection strings and NetworkPolicies; `components/without-cnpg`: the data zone without CloudNativePG's objects). On EKS the money-out migration first creates its database, which RDS can't. |
| `platform/infrastructure/configs/{gke,eks}/`, `platform/infrastructure/clouds/{gke,eks}/` | The Gateways' load balancers and the cloud's secret store; what the operators and observability need on that cloud (K6.4). |
| `platform/clusters/{cloud,gke-dev,eks-dev}/` | What Flux syncs on the cloud clusters, images pinned by digest (K6.4). See [platform/README.md](../../platform/README.md). |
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
  `<service>` holds the rest, written by External Secrets from the
  service's `ExternalSecret`. The deployment's header lists its keys.

### Secrets (K3.3, TRD §10)

Every Secret comes from External Secrets; no overlay has a Secret or a
`secretGenerator`. Each `ExternalSecret` reads the `ClusterSecretStore`
`app-secrets`, names each key it reads (as in `.env.example`) and assembles
the service's variables with a template (`DATABASE_URL` from the Postgres
user, password and database; `REDIS_PASSWORD` from the service's ACL user;
Redis's `users.acl` from the four passwords). The `ExternalSecret`s are the
same in every environment; only the store changes:

- **local**: `platform/terraform/envs/local` (module `local-secrets`) seeds
  the namespace `local-secrets` before Flux starts: the Secret `app-env` with
  the public dev values of `.env.example` (and compose's defaults for the
  dev tokens it doesn't list), and the Secret `money-out-keys`, which a Job
  makes once with `bank-simulator keygen` (MOM's Ed25519 pair, bank A's RSA
  pair; used from K3.6). The keys are written in memory and stored by
  kubectl in the cluster: never in Git, on the host or in Terraform's state.
  The store reads them as `eso-reader`, which may only `get` those two
  Secrets.
- **GKE / EKS** (K6): Secret Manager with Workload Identity, Secrets Manager
  with Pod Identity.

`scripts/k8s/secret-classes.py` (in `make k8s-lint`) keeps the two apart:
every `.env.example` key is in a ConfigMap or read from the store, never
both, never neither (Grafana's admin login is read from the store, its user
name with its password, as `POSTGRES_USER` is);
no ConfigMap entry holds a secret by name, value, token hash or URL
password; and every key an `ExternalSecret` reads is one the local store
seeds, or one of the four files in `money-out-keys`. `make k8s-secrets-check` (nightly) checks the store is Ready, every
`ExternalSecret` is `SecretSynced`, and that the generated keys are in no
object of Git's history (a full clone) or the working tree.

External Secrets updates a Secret in place; pods read their variables at
start, so a changed value needs a `kubectl rollout restart` (no reloader yet).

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
  installs the Gateway API CRDs and serves each LoadBalancer Service as an
  Envoy container whose ports are published on ephemeral localhost ports.
  The Gateways are Istio's since K5.1 (GatewayClass `istio`): istiod runs
  each as Envoy pods in `edge` behind a LoadBalancer Service
  `<gateway>-istio`, so their port 80 reaches the host through such a
  container (its GatewayClass `cloud-provider-kind` is unused);
- Flux (module `flux-bootstrap`), following `main`'s `platform/clusters/local`
  (`SYNC_REF=refs/heads/<branch>` follows a pushed branch; `K8S_FLUX=0` skips
  Flux). Flux then deploys, each step once the one before is healthy
  (TRD §7.3): `infra-controllers` (the operators, and Istio since K5.1),
  `infra-configs` (the Gateways, the mesh's mutual TLS), `data` (the data stores), `migrations` (the migration Jobs,
  K3.4), `apps-core` (the core services). The images are GHCR's `main`,
  pinned by digest (below), or the loaded ones;
- with `LOAD_IMAGES=1`, `kind-load.sh`: the images `make images` built,
  loaded into the nodes as `ghcr.io/dydanz/<name>:main`, the names the
  overlays use (so nothing is pulled from GHCR).

Without `LOAD_IMAGES`, the nodes pull GHCR's `main` images (public once the
packages are made public after K1.2).

### Zone tenants (K4.4, TRD §7.4)

Each zone's Flux Kustomizations live in the zone's namespace and run as its
ServiceAccount `deployer` (`spec.serviceAccountName`), bound to a Role in that
namespace only (`platform/clusters/local/tenants`):

| Namespace | Kustomizations | The Role adds to the common kinds |
| :--- | :--- | :--- |
| `data` | `data` | CNPG `clusters`, `databases`, `scheduledbackups`; Barman Cloud `objectstores`; Strimzi `kafkas`, `kafkanodepools`, `kafkatopics` |
| `core` | `migrations`, `apps-core` | `jobs`, `httproutes` |
| `money-out` | `apps-money-out` | `httproutes` |

The common kinds are ConfigMaps, Services, ServiceAccounts, Deployments,
StatefulSets, PodDisruptionBudgets, NetworkPolicies and ExternalSecrets, and
reading Pods and ReplicaSets (Flux's health checks run as the deployer). No
Role grants RBAC objects, Secrets (External Secrets writes those), namespaces,
quotas or limits. So a bad commit to one zone's manifests can create nothing
in another zone or cluster-wide: Flux reports it as forbidden and applies
nothing of it. The namespaces, with their Pod Security labels, are the
platform's: `money-out` stays, empty, when money-out is off.
The platform's Kustomizations (`infra-*`, `policies`, `observability`, `flux-system`)
stay in `flux-system` under Flux's own account, and the Gateways in `edge`
are the platform's (`infra-configs`).

- `make k8s-lint` (`scripts/k8s/tenants.py`, from `render-apps.py`) checks the
  tenants, who runs each Kustomization, and that every object a zone's
  overlay renders is in its namespace and allowed by its Role.
- `make k8s-tenant-confined` (`scripts/k8s/tenant-confined.sh`, in
  nightly-local and kind-e2e `core`) checks it on the cluster:
  `kubectl auth can-i` for each deployer, then a Kustomization of the
  money-out tenant whose second ConfigMap is in `core` must fail as forbidden
  with nothing created, while its control, all in `money-out`, applies.
- Inspect: `flux get kustomizations -A`; the scripts find each Kustomization's
  namespace with `scripts/lib/flux-ns.sh`.

`.github/CODEOWNERS` lists each zone's directories (one owner today; one team
per line once more people join).

### Admission: Kyverno (K4.5, TRD §12.5)

Kyverno 1.19.2 (`platform/infrastructure/controllers/kyverno.yaml`, chart
3.9.2) runs the policies in `deploy/k8s/policies/kyverno`, which the Flux
Kustomization `policies` applies after the operators and before
`infra-configs`, so before any app pod:

| Policy | Where | What it refuses |
| :--- | :--- | :--- |
| `verify-ledger-images` (an `ImageValidatingPolicy`) | `core`, `money-out` | a `ghcr.io/dydanz/*` image that `images.yml` on `main` didn't sign (cosign keyless). Tags are allowed: Kyverno verifies the digest the tag resolves to |
| `require-requests-limits` | `core`, `money-out` | a container without CPU and memory requests and limits, in a pod or in a Deployment, Job, … (Flux's apply fails) |
| `disallow-latest` | `core`, `money-out` | an image tagged `latest`, or untagged |
| `generate-default-deny` | every new namespace but Kubernetes' and Kyverno's | creates nothing it refuses: the namespace gets the NetworkPolicy `generated-default-deny` (every pod, no flow), kept by Kyverno |

The image rule is `Deny` where the images come from GHCR, and `Audit` where
they were loaded into kind (`APPS_OVERLAY=ci`, `LOAD_IMAGES=1`: local builds,
unsigned): Terraform writes `image_verification` to `flux-runtime-info`, and
the Kustomization `policies` patches the rule with it. An image that fails in
`Audit` is a `PolicyViolation` event; there are no policy reports (the
reports and cleanup controllers are off, to save memory).

- `make k8s-lint` runs the unit tests (`deploy/k8s/policies/tests/kyverno-*`,
  each rule with a resource that passes and one that fails; the image test
  reads GHCR and Sigstore, so it needs the network) and applies the two
  registry-free rules to every rendered overlay.
- `make k8s-admission` (`scripts/k8s/admission-check.sh`, in nightly-local
  and kind-e2e `core`) checks them on the cluster with server-side dry runs:
  the running iam-api image admitted; its `linux/amd64` manifest, a real
  image with no signature (cosign signs the index it is given), refused in
  `core` and `money-out` (not checked with `Audit`); `:latest`, an untagged
  image and a pod or Deployment without limits refused; the same images
  admitted in `data`; a new namespace gets `generated-default-deny`, and gets
  it back when it is deleted.
- Inspect: `kubectl get imagevalidatingpolicies,clusterpolicies`;
  `kubectl get events -A --field-selector reason=PolicyViolation`.

### The mesh: Istio ambient (K5.1, TRD §12.1)

Istio 1.32.2 runs in ambient mode (`platform/infrastructure/controllers/istio.yaml`):
no sidecars; istio-cni hands each pod of a meshed namespace to ztunnel, the
per-node proxy, which opens its sockets inside the pod. `core` and
`money-out` are in the mesh by the label `istio.io/dataplane-mode: ambient`
on their Namespaces in `platform/clusters/local/tenants` (in Git: Flux
removes a label set with kubectl). The `PeerAuthentication`
`istio-system/default` is `STRICT`, so a meshed pod accepts only mutual TLS
from another mesh identity. `data` and `observability` stay out: a meshed
pod reaches them in plaintext on their own ports.

- On the wire, a call between two meshed pods is HBONE: TCP to the callee's
  port 15008, whatever the service port (`netpol.py` judges such a flow on
  15008). A rule that opens 15008 to a pod opens every port of it, so only
  the pod's waypoint has one (below).
- The Gateways' Envoy pods (namespace `edge`) speak HBONE with the
  Gateway's own identity, to the waypoint of their backend's namespace.
- A pod can stay out with the label `istio.io/dataplane-mode: none`: the
  negative tests' probes do, because in the mesh a connection is first
  accepted by the pod's own ztunnel, whatever the zone allows.
- `make k8s-ambient` (`scripts/k8s/ambient-check.sh`, in nightly-local and
  kind-e2e `core`): Istio's releases Ready and ztunnel on every node; the
  labels and `STRICT`; every running pod of `core` and `money-out` on HBONE
  in `istioctl ztunnel-config workloads`; a probe pod out of the mesh,
  which a NetworkPolicy the check adds lets call ledger-api, has its
  connection reset by ledger-api's ztunnel, while the same probe in the
  mesh gets an answer (since K5.2 the waypoint's 403: its identity is the
  namespace's default); the
  Gateways Programmed, on the dmz node. `istioctl` is pinned in
  `platform/mise.toml`.
- istio-cni takes a pod out of ztunnel when its API object is deleted. A
  normal delete keeps the object until the containers have stopped, but a
  force delete (`--grace-period=0 --force`, as `leader-once.sh` kills a
  leader) removes it first: for its last moments the process finds its
  connections reset and DNS failing, and may log so (ledger-worker's
  `outbox.publish` warn `pg_error`; `observability-events-diff.py`
  `MAY_ONE_SIDE`). istiod also writes the ConfigMap `istio-ca-root-cert`
  (label `istio.io/config: "true"`) into every namespace.
- Inspect: `istioctl ztunnel-config workloads`;
  `kubectl -n istio-system logs -l app=ztunnel` (one access line per
  connection, with both identities).

### Who may call what: waypoints and AuthorizationPolicies (K5.2, TRD §12.3)

ztunnel knows who calls, not what is asked; rules on methods and paths need
a waypoint, an Envoy per namespace. `core` and `money-out` each have one,
the Gateway `waypoint` of GatewayClass `istio-waypoint`
(`platform/infrastructure/configs/base/mesh/waypoints.yaml`, platform-owned:
istiod deploys it on an app node), and their Namespaces carry
`istio.io/use-waypoint: waypoint`.

- A meshed caller's call to a Service of those namespaces goes to the
  waypoint (HBONE, 15008), which applies the Service's
  `AuthorizationPolicy` and passes it on to the pod (HBONE, 15008). A call
  no rule allows gets `403 RBAC: access denied` from the waypoint and never
  reaches the pod. The Services a Gateway routes to (iam-api,
  ledger-console, bank-middleware-c) carry `istio.io/ingress-use-waypoint:
  "true"`, so the Gateways' calls take the same path.
- The policies name callers by ServiceAccount (the principal
  `cluster.local/ns/<ns>/sa/<sa>`) and, where it matters, method and path:
  `deploy/k8s/base/authorizationpolicies.yaml` (ledger-api: fraud-engine's
  freeze, payout-adapter's debit and void, MOM's transaction read,
  ledger-console's reads and its demo's writes; iam-api: the Gateway
  `public` and ledger-console; ledger-console: the Gateway `ops`),
  `deploy/k8s/components/money-out/authorizationpolicies.yaml` (the bank
  middlewares: MOM; bank-middleware-c's `/callbacks/bank-c`: the Gateway
  `partner`; payout-adapter and MOM: no caller), and the local overlay's
  load client (`overlays/local/*/load-client.yaml`, ServiceAccount
  `money-out-check`). Each tenant may write AuthorizationPolicies in its
  namespace; a Gateway it may not.
- `waypoint-only` (no `targetRefs`, so ztunnel's, layer 4; a waypoint
  ignores such a policy) admits only the waypoint's identity to the pods of
  the namespace: no call goes around the waypoint, even one a NetworkPolicy
  lets through. Kubelet's probes and `kubectl port-forward` don't pass
  through ztunnel.
- The NetworkPolicies follow the same path: callers reach their callee's
  waypoint on 15008, the waypoint reaches the pods behind it on 15008, and
  the pods admit only their waypoint (`scripts/k8s/flows.yaml` lists the
  wire, `netpol.py` checks it).
- `scripts/k8s/authz.yaml` lists calls by identity, each allowed or denied.
  `make k8s-lint` runs `scripts/k8s/authz.py`: every Service of a meshed
  zone has a policy, every rule names existing ServiceAccounts and nothing
  broader, and each call gets what the file wants. `make k8s-authz`
  (`scripts/k8s/authz-check.sh`, in nightly-local and kind-e2e `core`)
  makes each call on the cluster from a k6 pod running as that
  ServiceAccount (a Gateway's in `edge`, enrolled in the mesh by its pod
  label), through NetworkPolicies it adds for the run: a denied call must
  get the waypoint's 403, an allowed one the service's own answer, and a
  call straight to a pod's address must never be answered.
- `flux-order.sh` waits for the waypoints to be Available: no Kustomization
  does (istiod deploys them).
- Inspect: `kubectl get gateways,authorizationpolicies -A`;
  `istioctl ztunnel-config services` (the WAYPOINT column);
  `kubectl -n core logs deployment/waypoint`.

### The way to the banks: partner network and egress gateway (K5.3, TRD §11.4, §11.5)

The banks are outside the cluster, as real banks are: the bank simulators
are containers on a Docker network of their own, `partners`
(`172.29.0.0/24`, Terraform: `kind-cluster` makes the network,
`partner-banks` the four containers at `.11`–`.14`). Only the dmz node is
attached (`172.29.0.2`). Docker drops traffic between bridge networks, so
the app and data nodes, and every pod on them, have no route to a bank,
whatever a NetworkPolicy says.

One exception, on Docker Desktop: it lets every network reach a container's
published port directly, even one published on 127.0.0.1 only (the
end-of-K5 gate, Engine 29.10.2; the runners' Linux Engine 28 drops it). The
simulators publish their port on the host (127.0.0.1:18191…) only for the
e2e suite, that is with the ci overlay (`make k8s-e2e-money-out`). Then, on
the Mac, the banks are reachable from every node, and only the
NetworkPolicies keep the other pods away. The local overlay publishes
nothing, so the partner network stays closed.

- The egress gateway is edge's waypoint `egress` (GatewayClass
  `istio-waypoint`, on the dmz node like the Gateways). Each bank is a
  `ServiceEntry` in `edge` (`bank-sim-<x>.partners.internal`, `MESH_EXTERNAL`,
  `STATIC`: its container's address, from `flux-runtime-info`) labelled
  `istio.io/use-waypoint: egress`. istiod gives the host a virtual address,
  which ztunnel's DNS proxy answers to meshed pods; ztunnel sends a call to
  it to the egress waypoint over HBONE with the caller's identity; the
  waypoint applies the bank's `AuthorizationPolicy` (its own bank
  middleware's ServiceAccount, nothing else: a wrong identity gets `403 RBAC:
  access denied`) and connects to the bank from the dmz node.
- The bank middlewares' `BANK_<X>_BASE_URL` is that host
  (`http://bank-sim-<x>.partners.internal:8090`); their NetworkPolicy opens
  edge's `egress` on 15008 only. A pod outside the mesh can't resolve the
  name; a pod that dials a bank's address has no route.
- Bank C calls back on the Gateway `partner`'s NodePort, pinned to 31880
  (`gateway-partner.yaml`, an istiod `service` overlay), on the dmz node's
  partner address: `BANK_C_CALLBACK_BASE_URL` is
  `http://<partner_dmz_ip>:31880/callbacks/bank-c`, Flux substituting the
  address. cloud-provider-kind's load balancer is on the kind network, which
  the partner network doesn't reach.
- `make k8s-lint`: `netpol.py` models a bank (`bank-sim`) and the egress
  waypoint (only the bank middlewares reach it, only it reaches a bank, a
  bank reaches only the Gateway `partner`); `authz.py` checks that each
  `ServiceEntry` is bound to the egress waypoint and has a policy, and the
  bank rows of `authz.yaml`.
- `make k8s-egress` (`scripts/k8s/egress-check.sh`, nightly-local, kind-e2e
  `core` and `money-out`): only the dmz node on the partner network, a bank
  answering from it and from no other node; the waypoint on the dmz node,
  each `ServiceEntry` bound and pointing at its container; then from k6 pods
  in `money-out`: each bank middleware's identity reaches its bank, a wrong
  one gets the 403, a bank's address dialled directly or its name from
  outside the mesh never answers; from the partner network, the dmz node's
  NodePort answers and the app node's doesn't. `make k8s-negative` adds
  the bank's address to the rows from core, money-out and data.
- Inspect: `docker network inspect partners`; `kubectl -n edge get
  gateways,serviceentries,authorizationpolicies`; `kubectl -n edge logs
  deployment/egress`; `docker logs ledger-bank-sim-a`.

### Backups and the restore drill (K5.4, TRD §9)

- ledger-pg is backed up by CloudNativePG's Barman Cloud plugin (CNPG-I),
  chart 0.9.0 = plugin v0.16.0, in `cnpg-system` after the operator and
  cert-manager (the plugin and the operator talk over mutual TLS).
- The `ObjectStore` `ledger-pg-backups` is the bucket `pg-backups` in
  versitygw (`archive-store`, path-style, gzip, 7 days' retention). versitygw
  makes the bucket at start: in its posix backend a top-level directory is a
  bucket. The Cluster names the plugin as its WAL archiver, with
  `archive_timeout: 60s`, so at most about a minute of commits is only on
  the primary's disk. The `ScheduledBackup` `ledger-pg-daily` takes a base
  backup at 03:00 UTC and one when it is created.
- `make k8s-restore-drill` (`scripts/k8s/restore-drill.sh`, nightly-local
  after `k8s-egress`):
  1. archiving on and a completed backup;
  2. `smoke-ledger` (an account and its balance), an on-demand `Backup`,
     `smoke-ledger` again: that second account is only in the WAL archive;
  3. the state (row count, sum and md5 of the rows of the ledger tables,
     users, payouts and transfers) read twice around a WAL switch, once that
     segment is archived;
  4. the loss: Flux's `data` suspended (it would recreate an empty
     ledger-pg), the Cluster and its volume deleted;
  5. timed: the Cluster from Git with a `recovery` bootstrap from the
     `ObjectStore`, until Ready. It restores under the same name and the
     same archive place, on a new timeline, so CNPG's empty-archive check is
     skipped (`cnpg.io/skipEmptyWalArchiveCheck`);
  6. the state the same, both accounts with their balances, and
     ledger-worker's new leader running a full reconcile with 0 mismatches;
  7. Git's Cluster applied back over it (the recovery fields go), Flux
     resumed and its reconcile handled, archiving on again.
  The restore time goes to the job summary.
- Inspect: `kubectl -n data get backups,scheduledbackups,objectstores`;
  `kubectl -n data get cluster ledger-pg -o
  jsonpath='{.status.conditions}'`; `kubectl -n cnpg-system logs
  deployment/plugin-barman-cloud`.

### Upgrade drills (K5.6)

- `make k8s-upgrade-drill UPGRADE_TO=refs/heads/<branch>`
  (`scripts/k8s/upgrade-drill.sh`) upgrades a cluster that `make k8s-up`
  built from an older ref, the way a merge does: Flux's ref (the ConfigMap
  `flux-runtime-info`, `sync_ref`) moves to `UPGRADE_TO`. Build the older
  cluster with that ref's Flux, or Flux would be asked to downgrade (its
  CRDs refuse it): `make k8s-up SYNC_REF=<older ref> FLUX_VERSION=<its
  version> NODE_IMAGE=<older image>`.
- The steps:
  1. Flux: the CloudNativePG chart's `OCIRepository` held
     (`kustomize.toolkit.fluxcd.io/reconcile=disabled`), the ref moved;
     FluxInstance on the new version, Flux's controllers replaced, every
     Kustomization Ready at the new commit, no app pod restarted or replaced;
  2. CloudNativePG: the chart released; the operator restarts ledger-pg's
     instance (its pod and `cnpg.io/operatorVersion` change), the Cluster
     Ready and archiving, `smoke-ledger`, no app pod restarted;
  3. with `NODE_IMAGE_TO`: a new cluster, timed. `PHASE=export
     scripts/k8s/restore-drill.sh` (a base backup, the state, and
     `pg-backups/ledger-pg/` copied to `.local/k8s-restore-drill/backup` by
     `scripts/k8s/s3mirror` through a port-forward), `make k8s-down` (with
     `NODE_IMAGE_FROM`), `make k8s-up NODE_IMAGE=...`, Flux's chain,
     `PHASE=import` (the new cluster's own archive replaced by the copy, then
     the restore and its checks), the smokes.
- CI: kind-e2e dispatched with `job=upgrade` and `upgrade_from`,
  `node_image_from`, `node_image_to`. Results and the run's numbers: the
  plan's K5.6 note.

### Argo CD on a second cluster (K5.7)

- `make k8s-argo-up` (with `SYNC_REF=`, `APPS_OVERLAY=ci`, `LOAD_IMAGES=1` as for `k8s-up`) makes the cluster `ledger-argo` with Argo CD instead of Flux. Then:
  - `export KUBECONFIG=$PWD/.local/kubeconfig-argo`;
  - `make k8s-argo-check`;
  - `K8S_CLUSTER=ledger-argo LEADER=0 scripts/k8s/smoke.sh`.
  `make k8s-argo-down` destroys it.
- Its root Application deploys `platform/clusters/local-argo`, which is Flux's chain up to apps-core:
  - the operators, generated from Flux's HelmReleases by `scripts/k8s/argo-apps.py`;
  - the tenants, istio-system's NetworkPolicies, the policies, infra-configs, data, migrations and apps-core, on Flux's paths.
  They come in sync waves, through the plugin `kustomize-envsubst`. The zone Applications apply as their `deployer` (sync impersonation).
- `scripts/k8s/argo-check.sh` checks:
  1. every Application is Synced and Healthy;
  2. the order: each wave's first sync came after the earlier waves were Healthy, and the migration Jobs finished before apps-core's first Deployment;
  3. the tenants: a ResourceQuota in core is refused as forbidden for `system:serviceaccount:core:deployer`, and an Application of project core aimed at namespace data is refused by the project.
- `make k8s-lint` renders it offline (`scripts/k8s/argo-render.py`).
- CI: kind-e2e dispatched with `job=argo`.
- What it took and how the two compare: `platform/docs/argo-vs-flux.md`.

### Chaos drills (K5.5, TRD §13.5)

- The Chaos Runbook's drills run on this cluster with the same client
  (`scripts/load/ledger-chaos.js`) and checks as on compose:
  `RUNTIME=k8s make chaos FAULT=redis|kafka|postgres|worker|drain`, or
  `make k8s-chaos` for all five. They kill pods and drain a node: use a
  throwaway cluster.
- The faults: Redis scaled to 0; the Kafka broker pod gone (Strimzi paused,
  its StrimziPodSet deleted); the CNPG primary's `postgres` container
  killed (SIGKILL through `crictl` on its node; the kubelet restarts it);
  the `outbox_relay` leader of two ledger-worker replicas killed the same
  way; the app node drained (its pods deleted) and uncordoned.
- For the run the runner suspends Flux on `apps-core` (and `data` for Redis
  and Kafka) and raises fraud-engine's thresholds; it puts both back on
  exit. k6 runs in Docker on the host, through a port-forward to ledger-api.
  Its retries back off (1 to 16 s, jittered), and every request is let
  finish (Chaos Runbook §3, §6.5).
- Results in `chaos-results/k8s-<run>-<fault>/`; how to read them, and the
  recorded runs, in the Chaos Runbook (§3, §5).

### Delivery: images follow `main` (K3.5, TRD §13.3)

Nothing is written to Git when an image changes. A merge to `main` runs
`images.yml`, which moves GHCR's `main` tag of each image it rebuilt to a new
digest, once that digest is scanned and signed (so `verify-ledger-images` on
`Deny` never meets an unsigned `main`). On the cluster, `platform/clusters/local/image-automation/images.yaml`
has one Flux Operator `ResourceSetInputProvider` per image
(`OCIArtifactTag`, only the tag `main`, checked every 3 minutes), and the
`ResourceSet` `apps` (`platform/clusters/local/apps.yaml`) renders the
`migrations` and `apps-core` Kustomizations with `spec.images` set to
`main@<that digest>`. A new digest changes the Kustomization, so Flux rolls
the Deployments, and for `ledger-migrations` recreates the Jobs first
(`apps-core` waits for `migrations` at its new generation). Each
Kustomization's result is a commit status `local/<name>` on the commit it
applied (`notifications.yaml`; with a token, below).

```bash
kubectl -n flux-system get rsip                      # each image's main digest (.status.exportedInputs)
kubectl -n flux-system get kustomization apps-core -o jsonpath='{.spec.images}'
flux-operator -n flux-system reconcile rsip image-ledger-api   # look at GHCR now
scripts/k8s/image-automation-check.sh                # digests = GHCR's, a pin rolls back and forward
scripts/k8s/image-automation-hold.sh hold|release|status   # pause the providers for a check run
```

**Holding the providers for a check run**: a merge to `main` rolls every
pod within minutes, which breaks a check that is running (its
port-forwards, the pod logs it reads). `image-automation-hold.sh hold` sets
`fluxcd.controlplane.io/reconcile: disabled` on each `image-*` provider
(its own field manager, so Flux's apply leaves it), checks that a reconcile
request goes unhandled, and waits until what they last exported is rolled
out; `release` removes it. nightly-local holds them after `flux-order.sh`;
`image-automation-check.sh` releases them for its own run and holds them
again. `pins` is never held.

**Rolling back** is a PR, two ways:

- **Pin**: add `<image>: <tag or sha256:digest>` under `defaultValues` in
  `platform/clusters/local/image-automation/pins.yaml`, e.g. the previous
  `main-<sha7>-<unix time>` tag. Once merged, Flux rolls that image back and
  keeps it there, whatever `main` does, until a PR removes the entry.
- **Revert**: `git revert` the app change. `images.yml` publishes the old
  code as a new `main` digest, which rolls forward like any change. No pin to
  clean up afterwards.

Disabled (the overlays' own tags stand) when the images are loaded into kind:
`APPS_OVERLAY=ci` or `LOAD_IMAGES=1` sets the runtime variable
`image_automation` to `disabled`, and the `ResourceSet` selects no provider.

**Rollout status on GitHub**: `make k8s-up STATUS_TOKEN_FILE=<file outside
the repo>` with a GitHub token that may write commit statuses
(fine-grained: this repository, "Commit statuses: write"). Terraform puts it
in the Secret `flux-system/github-status` as a write-only value: it is never
in the Terraform state or plan. Without it, nothing is posted.
`nightly-local.yml` passes the run's own token.

**Cloud environments differ** (K6): there, promotion is a PR changing
`platform/clusters/<env>` (a digest per image, opened with a GitHub App token),
reviewed and merged like code, so production never follows a moving tag.

### Reaching the services

| Service | Locally | Why |
| :--- | :--- | :--- |
| iam-api | Gateway `public`: `docker port $(docker ps -q --filter label=io.x-k8s.cloud-provider-kind.loadbalancer.name=ledger/edge/public-istio) 80` (`scripts/lib/gateway.sh`) | Public API. |
| ledger-console | `kubectl -n core port-forward svc/ledger-console 8090` → `http://localhost:8090` | It answers only on the hosts in `CONSOLE_ALLOWED_HOSTS` (host and port, a DNS-rebinding guard), and the `ops` Gateway's local port changes. Through `ops` it answers `/healthz` and refuses the rest with `host_not_allowed`. |
| ledger-api | `kubectl -n core port-forward svc/ledger-api 8081` | Internal by design: no route. |
| money-out-middleware | `kubectl -n money-out port-forward svc/money-out-middleware 8085` (ops API, `Authorization: Bearer dev-ops-token`) | Internal, as its `127.0.0.1` binding in compose. |
| payout-adapter | `kubectl -n money-out port-forward svc/payout-adapter 8087` | Internal. |
| bank-middleware-c's callbacks | Gateway `partner`, `/callbacks/bank-c` only | The banks' way in (TRD §5.4). |
| Grafana | `kubectl -n observability port-forward svc/grafana 3000` → `http://localhost:3000` (compose's login: `GRAFANA_ADMIN_USER` / `_PASSWORD`) | Ops tool: no route yet. |
| Loki, Prometheus | `kubectl -n observability port-forward svc/loki 3100`, `svc/kps-prometheus 9090` | Internal. |

### Observability (K3.8, TRD §14)

The same logs, dashboards and alert rules as compose, from the same files:

- **Alloy** runs on a folder of `*.alloy` files, which it combines: compose
  mounts `deploy/alloy/compose/docker.alloy` (the Docker socket) with
  `deploy/alloy/process.alloy`; the cluster's DaemonSet mounts
  `deploy/alloy/kubernetes/pods.alloy` (the pods labelled `logging=alloy` on
  its node, read through the API server, so no host path) with the same
  `process.alloy`. That file is the JSON stage, the `level` and `service`
  stream labels and the push to `loki:3100`, which resolves on both (the
  compose service, or the Service in the same namespace).
- **Loki** runs compose's image with `deploy/loki/config.yaml`.
- **Grafana** runs compose's image; `deploy/grafana/kustomization.yaml`
  turns the provisioning files and the dashboards into ConfigMaps, mounted
  where compose mounts the folders, plus a Prometheus datasource
  (`deploy/grafana/kubernetes/`). Their names carry a content hash, so a
  changed rule or dashboard rolls Grafana. ledger-console reads Loki at
  `loki.observability.svc.cluster.local:3100`, so its ops screens show the
  activity signals.
- **kube-prometheus-stack** adds the cluster's metrics (API server, kubelet,
  kube-state-metrics, CoreDNS) and the platform's (Flux's controllers,
  CloudNativePG); no Alertmanager, Grafana or default rules (alerting is
  Grafana's, on the logs), no node-exporter (kind's nodes are containers).

`make k8s-observability-check` (nightly, before the smokes): everything
Ready with an Alloy pod per node, Loki's stream labels the same as compose's
(and no high-cardinality one), lines from every running service, every
Prometheus target up, Grafana provisioned with the same rules as compose, and
`scripts/check-alerts.sh` against the cluster (port-forwards; `GRAFANA_URL`,
`LOKI_URL`). With the `observability` Kustomization on the cluster,
`make k8s-smoke` waits for it and `smoke-console` requires the activity
signals. nightly-local's jobs `compose-events` and `event-parity` run the
same check-alerts and smokes on a compose stack of the same images and
compare the `(service, event, level)` sets
(`scripts/observability-events.sh`, `observability-events-diff.py`): the
counts may differ, the set may not, except for triples a check run on one
stack alone causes (`ONE_SIDE` in the script: the kind smoke's `ops` Gateway
host check logs ledger-console's `console.access` warn), which must then be
found on that side.

### `make k8s-smoke`

Runs `smoke`, `smoke-ledger`, `smoke-iam`, `smoke-console` and
`smoke-fraud` (`SMOKES=` picks some) with `SMOKE_RUNTIME=k8s`: iam-api through
Gateway `public`, ledger-api and the console through port-forwards on their
compose ports. It also checks the `ops` Gateway: `/healthz` reaches the
console, and the console refuses the Gateway's own host. Logs go to
`.local/k8s-smoke/`.

Then it runs the leader test, `scripts/k8s/leader-once.sh` (K3.9, TRD §16 R1;
`LEADER=0` skips it). ledger-worker, iam-api, payout-adapter and
money-out-middleware run their periodic jobs on `worker.Runner`: one leader
per job, the replica holding the job's session-level Postgres advisory lock.
For each Deployment (the money-out two only while the component is on), the
script scales it to 2 replicas, waits `STABLE` (20 s), and reads both pods'
logs: each job has exactly one pod whose last `app.leader` is `acquired`, and
none changed hands during the wait. Then it kills the pod that leads the most
jobs (`--grace-period=0 --force`, so the process releases nothing) and
expects exactly one new `acquired` per job it led, on another pod, within
`TAKEOVER` (10 s: `AcquireEvery` 5 s + 5 s). It reads pod logs with kubectl
rather than Loki, since the pod isn't a Loki label and kind-e2e's core job
has no observability stack. While it runs, Flux is suspended on `apps-core`
and `apps-money-out` (so the scale isn't undone halfway); on exit the replica
counts are put back and Flux resumed. A pooler in transaction mode in front
of Postgres would break the advisory locks (two leaders): the K3.9 mutation
shows the test catches it.

`SMOKE_RUNTIME=k8s` changes what the smokes need from the stack itself
(`scripts/lib/runtime.sh`): an env value of a service is read from its
Deployment, ConfigMap and Secret; `iam-api bootstrap-superadmin` runs in a
one-off pod with iam-api's image, ServiceAccount, ConfigMap, Secret and
security settings (`kubectl run --rm -i`, the password on stdin); the
throwaway admin is cached in `.smoke/admin-k8s-kind-ledger`. Unset, the smokes
run on compose as before.

A Job's pod template can't change: the migration Jobs carry Flux's
`kustomize.toolkit.fluxcd.io/force: enabled`, so Flux recreates them when
their template changes, a new image included (K3.1). Since K3.4 they are
Flux's `migrations` step, after `data`; `apps-core` waits for it, so the
services start on a migrated schema (`flux-order.sh` checks the Jobs completed
before iam-api was created). `scripts/k8s/migrations-rerun.sh` (nightly-local)
pins the image by digest and checks Flux replaced both Jobs, they ran (`no
change`) and `apps-core` stayed Ready. Migrations must be expand-only while
the previous release runs: Operations Guide §3 and the `migrations compat`
workflow.

### Money-out (K3.6, TRD §8.4)

The component is on by default: `apps-money-out` (`overlays/local/money-out`)
starts after `apps-core`, and Terraform runs the bank simulators on the
partner network (K5.3, above). `make k8s-up MONEY_OUT=0` writes
`money_out: disabled` to `flux-runtime-info`; the `ResourceSet` `apps` then
doesn't render the Kustomization, Flux deletes its workloads, and Terraform
the simulators; the namespace stays, empty but for its tenant (K4.4, Zone
tenants). What the component uses but doesn't own stays: the `money_out`
database (a CNPG `Database` in `data`), the five money-out topics, and the
schemas (`migrations`). `make k8s-up` turns it back on; MOM finds its
transfers as they were. With `APPS_OVERLAY=ci` it is the e2e suite's
variant, `overlays/ci/money-out` (K3.7, below); `kind-e2e.yml`'s `core` job
passes `MONEY_OUT=0`.

MOM reads `routing.yaml` from the ConfigMap `money-out-routing`, generated
from `config/money-out/routing.yaml` (the file compose mounts) without a name
hash and mounted as a directory: a merged change reaches the pods within a
minute or so and MOM reloads it, keeping the live chain if it doesn't
validate, as under compose.

Bank C calls bank-middleware-c back (ACK-1, ACK-2) through the Gateway
`partner`, not straight into `money-out` (TRD §5.4, §11.3). Locally the
simulator, on the partner network, reaches that Gateway on its NodePort 31880
on the dmz node's partner address (K5.3; until then by the name of
cloud-provider-kind's container). `make k8s-lint` checks the URL's port
against the pinned NodePort and that Flux substitutes the address; a cloud
overlay puts the public hostname there instead.

`scripts/k8s/money-out-check.sh` (nightly-local):

- `payouts`: `apps-money-out` Ready, every Deployment Available, every
  `ExternalSecret` synced, the four simulators running and answering; from
  the partner network (k6 in a container there), `/callbacks/bank-c` on the
  Gateway's NodePort reaches bank-middleware-c and any other path is a 404;
  then
  `scripts/load/money-out.js` in a k6 pod at 1/s for 30 s through
  payout-adapter from 2 accounts, and every payout read back with
  `GET /transfers/{id}` until it is `SUCCEEDED` or `FAILED` with the core's
  acknowledgement (at least one `SUCCEEDED`, none in review). fraud-engine's
  payout rule (10 payouts or 500 M IDR an hour per account, as in compose)
  freezes both accounts during the run, so the later payouts are refused by
  the core (`account_frozen`, stage `REFUSED`, no command to MOM): those must
  follow a `fraud.decision` freeze, and k6's own thresholds (every payout
  `201`) are off. It prints the outcomes by bank middleware and rail.
- `off` (after `make k8s-up MONEY_OUT=0`): the Kustomization, its workloads
  and the simulators are gone, the namespace keeps only its tenant,
  `apps-core` is Ready, and the database, its transfers and the topics are
  still there.
- `on` (after `make k8s-up`): the component and the simulators are back and
  MOM serves the same transfers in the same states.

### The money-out e2e suite on Kubernetes (K3.7)

`make k8s-e2e-money-out` runs `e2e/moneyout`, the suite of
`make test-money-out-e2e`, with `E2E_STACK=kube`. The scenarios are the same
Go tests; `e2e/moneyout/stack_test.go` puts what they did with
`docker compose` behind one interface:

| The suite… | compose | kube |
| :--- | :--- | :--- |
| calls MOM, payout-adapter, ledger-api, the bank middlewares and simulators | ports published on `127.0.0.1` | a `kubectl port-forward` per Service on the same ports, started again whenever it drops; the simulators' containers publish theirs on `127.0.0.1` (K5.3) |
| reads and writes Kafka | `127.0.0.1:19094` | the listener `host`, `127.0.0.1:19094` |
| runs MOM's CLI (`route`, `policy`, `recon`, `breaker`, `resolve`) | `docker compose run` a one-off container | `kubectl exec` the binary in the running container (distroless: no shell) |
| runs SQL | `psql` in the postgres container as `auth` | `psql` in the CNPG primary as its superuser |
| reads MOM's signing key | `docker compose cp` | the Secret `money-out-middleware-keys` |
| reads a service's logs | `docker compose logs` | `kubectl logs -l app.kubernetes.io/name=<svc>` |
| restarts, stops, kills, starts a service | `restart`, `stop`, `kill -s SIGKILL`, `up --wait` | scale the Deployment to 0 (force-deleting the pods for a kill) and back to 1, then `rollout status` |
| stops Kafka | `stop kafka` | pause Strimzi's reconciliation, delete the `StrimziPodSet` (the volume stays); starting it resumes reconciliation and waits for the broker |
| edits `routing.yaml` | writes `deploy/e2e/money-out/routing.yaml` | patches the ConfigMap `money-out-routing-e2e`, nudges the kubelet with a pod annotation and waits until both MOM instances log the reload |

It needs the cluster with the ci overlays and the component on:
`make images`, then `make k8s-up APPS_OVERLAY=ci LOAD_IMAGES=1 IMAGE_TAG=ci`.
`overlays/ci/money-out` carries compose's e2e project settings
(`deploy/e2e/money-out.yml`): its `routing.yaml` (ConfigMap
`money-out-routing-e2e` from `deploy/e2e/money-out`), the short timings of
MOM, payout-adapter, the bank middlewares and bank C, and a second MOM,
`money-out-middleware-2`, in its own consumer group (P§5 #12). The script
waits for the simulators to answer, and suspends `apps-money-out` while the
suite runs, so Flux doesn't
undo a scaled-down service or an edited `routing.yaml` halfway through a
scenario, and resumes them after (Flux then puts the manifests back); a Kafka
left stopped is started again. Logs: `.local/k8s-e2e-money-out/`.
`kind-e2e.yml`'s `money-out` job runs it every night (20:00 UTC) and on
dispatch.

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
`make k8s-test-integration` and `prune-keeps-state.sh`. `kind-e2e.yml`'s
`money-out` job (nightly, dispatch) builds the money-out images too and runs
`make k8s-e2e-money-out` (above). Its `chaos` job (dispatch with
`job=chaos` only) runs `make k8s-chaos` on a core cluster and uploads the
results as the `kind-chaos-results` artifact.

### Differences from compose

- Postgres is CloudNativePG's image (`ghcr.io/cloudnative-pg/postgresql`
  17, minimal), not `postgres:17-alpine`; `auth` is the database owner with
  CREATEDB, not a superuser (compose's `auth` is the superuser). `money_out`
  is a CNPG `Database`, not compose's `money-out-db-init` one-shot.
- Kafka is Strimzi's image of the same version (4.4.0), its topics are
  `KafkaTopic`s instead of compose's `kafka-init` and `money-out-kafka-init`,
  and the host reaches the broker on 19094 (compose: 9094).
- Redis reads its four ACL users from a file (`--aclfile`) instead of the
  command line, so the passwords live in a Secret (rendered by External
  Secrets).
- The dev keys (`money-out-keys-init`) are made by the secret store's
  keygen Job, once per cluster.
- versitygw runs as uid 65532 instead of root.
- The bank simulators are containers on the partner network, outside the
  cluster, reached only through the egress gateway (compose: services on the
  default network, called directly), and bank C's callbacks come through the
  `partner` Gateway instead of straight to `bank-middleware-c:8086`.
- MOM's `routing.yaml` is a ConfigMap (the same file); compose mounts the
  directory.
- Loki's streams carry `namespace` and `container` (compose: `container` and
  `compose_service`) besides `level` and `service`; Loki keeps its data on a
  2 GiB volume, Grafana's database is an emptyDir (compose: volumes).
