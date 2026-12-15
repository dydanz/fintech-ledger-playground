# Kubernetes manifests

How the app runs on Kubernetes: what is where under `deploy/k8s/`, and how to
check and apply it. The design is the
[Platform TRD](<../2026-12-13 TRD - Platform, IaC & GitOps.md>); the order of work is the
[development plan](<../2026-12-15 Development Plan - Platform, IaC & GitOps.md>).
This page grows with each phase. It describes **K1.3**: plain manifests, no
cluster tooling yet (kind arrives in K1.4, Flux in K2–K3).

## Layout

| Path | What it holds |
| :--- | :--- |
| `deploy/k8s/base/<service>/` | One directory per core service (`iam-api`, `ledger-api`, `ledger-worker`, `fraud-engine`, `ledger-console`): Deployment, ConfigMap, ServiceAccount, and a Service (the three with an API) and a PodDisruptionBudget (those with 2 replicas). No namespace, image tag or Secret. |
| `deploy/k8s/base/migrations/` | Job `migrate-core`: init container `baseline` (compose's `migrate-baseline`), then `migrate up` (compose's `migrate`), on the `ledger-migrations` image. |
| `deploy/k8s/dev-data/` | Postgres 17, Redis 7.4, Kafka 4.1.0 (one KRaft node), the `kafka-init` Job and versitygw, as plain StatefulSets with compose's images and settings. They stand in for the operators until K3.2 (CNPG, Strimzi). |
| `deploy/k8s/overlays/local/core/` | Namespace `core`, image tags, one replica each, and the Secrets from `secrets/*.env`. |
| `deploy/k8s/overlays/local/data/` | Namespace `data` and the data stores' Secrets, including Redis's `users.acl`. |
| `deploy/k8s/policies/` | Kyverno policies. `common-rules` is the workload baseline; for now it is only unit-tested (`policies/tests/`), K4.5 enforces it at admission. |
| `scripts/k8s/` | `lint.sh` (`make k8s-lint`), `parity.py` and its allowlist. |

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
  `postgres.data.svc.cluster.local`); the Secret `<service>` holds the rest,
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

## Applying (by hand, until K1.4)

On any cluster with a default StorageClass (kind has one):

```bash
kubectl apply -k deploy/k8s/overlays/local/data
kubectl -n data rollout status statefulset/postgres statefulset/redis statefulset/kafka statefulset/archive-store
kubectl -n data wait --for=condition=complete job/kafka-init --timeout=5m
kubectl apply -k deploy/k8s/overlays/local/core
kubectl -n core wait --for=condition=complete job/migrate-core --timeout=5m
kubectl -n core rollout status deployment
```

The images are GHCR's `main` tag (published by `images.yml` from K1.2). K1.4's
`scripts/k8s/kind-up.sh` loads locally built images under the same names.

A Job's pod template can't change, so applying a new `ledger-migrations` tag
fails while the old `migrate-core` Job exists. Jobs delete themselves ten
minutes after they finish; before that, `kubectl -n core delete job
migrate-core` and apply again (migrations are idempotent). K3.4 hands this to
Flux.

### Differences from compose

- Kafka's log directory is `/var/lib/kafka/data/logs`, a subdirectory of the
  volume (a fresh volume can hold `lost+found`), and its root filesystem is
  writable: the image writes its generated `server.properties` there at start.
- Redis reads its four ACL users from a file (`--aclfile`) instead of the
  command line, so the passwords live in a Secret.
- Postgres keeps its data in `PGDATA=/var/lib/postgresql/data/pgdata` for the
  same reason as Kafka.
- versitygw runs as uid 65532 instead of root.
