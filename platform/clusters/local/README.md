# platform/clusters/local

What Flux syncs on the local kind cluster (TRD §7.2, plan K2.3). The FluxInstance's sync path is this directory, so everything here is reconciled from `main` (or from the branch in the cluster's `flux-runtime-info`, for a CI run of a branch).

| Path | What |
| :--- | :--- |
| `kustomization.yaml` | what Flux applies from here: the `infra-controllers` → `policies` → `infra-configs` → `data` → `migrations` → `apps-core` (→ `apps-money-out`) order (K3.1, K3.4, K3.6, K4.5: `policies` is Kyverno's, with the image rule set from the runtime variable `image_verification`), and `observability` after `infra-configs` (K3.8) |
| `flux-system/flux-instance.yaml` | Flux itself: version (`2.10.x`, latest patch), components, and this sync. Terraform applies it once (`modules/flux-bootstrap`); Flux owns it afterwards, so **upgrading Flux is a PR changing `distribution.version`** |
| `sources/ledger.yaml` | `GitRepository` `ledger-app` (TRD §7.4), the source of the app and platform Kustomizations from K3 |
| `apps.yaml` | the `data` Kustomization, and the `ResourceSet` `apps` that renders `migrations` and `apps-core`, and with the runtime variable `money_out` enabled `apps-money-out` (K3.6; the bank simulators are containers on the partner network since K5.3, Terraform module `partner-banks`), with their images pinned to GHCR's `main` digests (K3.5) |
| `tenants/` | the zone tenants (K4.4, TRD §7.4): the namespaces `data`, `core`, `money-out`, each with a ServiceAccount `deployer` bound to a Role in it; the zone Kustomizations in `apps.yaml` live there and run as it |
| `image-automation/` | one `ResourceSetInputProvider` per image (`images.yaml`), the rollback `pins.yaml`, and the GitHub commit-status `Provider` and `Alert` (`notifications.yaml`); see spec/k8s/README.md, Delivery |

Both Git sources (`flux-system`, generated from the FluxInstance, and `ledger-app`) keep only `deploy/`, `config/money-out/`, `platform/clusters/` and `platform/infrastructure/` (`spec.ignore`), so a commit that changes only app code yields the same artifact and reconciles nothing. `terraform test` checks that the two lists are the same.

`${sync_ref:=refs/heads/main}` is a Flux variable: the bootstrap writes it to the ConfigMap `flux-system/flux-runtime-info` only when Terraform is given `sync_ref`, and the sync Kustomization substitutes that ConfigMap, so a cluster made for a branch keeps following that branch. Don't write `${...}` in comments here: the bootstrap substitutes the raw file in strict mode.

Inspect: `flux get all -A` (the zone Kustomizations are in their namespaces), `kubectl -n flux-system get fluxinstance flux`.
