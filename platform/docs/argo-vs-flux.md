# Argo CD and Flux, side by side

Plan task K5.7 (TRD §7.1, Q3): the platform runs on Flux. To learn Argo CD, a
second kind cluster runs Argo CD instead, on the same Git repository and the
same manifests. It deploys Flux's chain up to the core services: the
operators, Kyverno's policies, the platform config, the data stores, the
migrations and apps-core. Then `make k8s-smoke` passes against it.

- Terraform: `platform/terraform/envs/local-argo` (`make k8s-argo-up` /
  `make k8s-argo-down`) and the module `argocd-bootstrap`.
- Git: `platform/clusters/local-argo`, the root Application's path.
- Checks:
  - `scripts/k8s/argo-check.sh` (`make k8s-argo-check`) on a cluster;
  - `scripts/k8s/argo-render.py` in `make k8s-lint`, offline;
  - kind-e2e's dispatch-only job `argo`.

What follows is what each piece of the Flux setup became, and what Argo CD
does differently.

## The same manifests, two engines

| | Flux (`platform/clusters/local`) | Argo CD (`platform/clusters/local-argo`) |
| :--- | :--- | :--- |
| Entry point | `FluxInstance` (Flux Operator), bootstrapped by Terraform; it syncs its own path | the root `Application`, created by Terraform; its children are the cluster's Applications ("app of apps") |
| A deploy unit | `Kustomization` (path in a `GitRepository`) | `Application` (repo, revision, path) |
| A chart | `OCIRepository` or `HelmRepository`, plus `HelmRelease` | an `Application` with a Helm source; Argo CD renders the chart with `helm template` and applies the result itself |
| Order | `dependsOn`, plus `wait: true`: the next step starts once everything applied is Ready | sync waves (an annotation) in the root; a wave starts once every Application of the earlier waves is Healthy, **if** Argo CD reads an Application's health (below) |
| Health | kstatus, plus `healthCheckExprs` (CEL) for operators' resources | Lua health checks; built in for many CRDs (CNPG `Cluster`, Strimzi `Kafka` and `KafkaTopic`, `ExternalSecret`, Gateway API, cert-manager) |
| Cluster values | `postBuild.substituteFrom` the ConfigMap `flux-runtime-info` | none built in: the Config Management Plugin `kustomize-envsubst` (below), its variables in each Application |
| Tenancy | each zone's Kustomization runs as its namespace's `deployer` (`serviceAccountName`) | an `AppProject` per zone (destination namespace, kinds) **and** sync impersonation as the same `deployer` |
| Drift | reapplied every `interval` (server-side apply, field ownership) | `selfHeal`: a live diff against Git, synced back when it differs |
| Prune | `prune: true`; stateful objects opt out with `kustomize.toolkit.fluxcd.io/prune: disabled` | `automated.prune`; the opt-out is `argocd.argoproj.io/sync-options: Prune=false` (not set here: the data stores' objects carry Flux's annotation only) |
| Image automation | Flux Operator's `ResourceSet` and `ResourceSetInputProvider` pin GHCR's `main` digests, with no Git writes (K3.5) | not here. Argo CD Image Updater writes back to Git, or to the Application's parameters. |
| Notifications | `Alert` and `Provider` (commit statuses, K3.5) | argocd-notifications (off here) |
| UI | none (the Flux Operator's web UI is optional) | the Argo CD UI and CLI (not exposed here: `kubectl -n argocd port-forward svc/argocd-server 8080:443`) |

## What it took

1. **The operators are generated from Flux's.** `scripts/k8s/argo-apps.py`
   turns each `HelmRelease` of `platform/infrastructure/controllers` into an
   `Application` (`controllers.yaml`). The new Application keeps the chart,
   version, release name, namespace and values. Its sync wave is the depth
   of the release's `dependsOn`, and its namespace's labels (istio-system's
   Pod Security) become `managedNamespaceMetadata`. `make k8s-lint` fails
   while the file is stale, so a Renovate bump of a Flux chart can't leave
   the Argo CD cluster behind. Every operator Application has these options:
   - server-side apply, because several CRDs are too large for a
     last-applied annotation;
   - `ignoreDifferences` for the webhook fields the operators rewrite
     themselves (`caBundle`, `failurePolicy`).

2. **A plugin does the substitution.** Argo CD can't do
   `${name:=default}`. The Config Management Plugin `kustomize-envsubst` does
   it (`modules/argocd-bootstrap/envsubst.sh`). It runs as a sidecar of the
   repo-server, on Argo CD's own image:
   - it runs `kustomize build`, allowing files outside the path, as Flux
     does;
   - it replaces each `${name}` with the Application's plugin env `name`,
     else with its default;
   - it refuses a variable that has neither, as Flux's strict substitution
     does;
   - it leaves `$name` without braces alone, as Flux does.

   The root's variables are this cluster's runtime values (Terraform's,
   Flux's `flux-runtime-info`). The root's render fills them into its
   children's plugin env, the way Flux's `apps.yaml` passes them inline.
   This is the largest gap. Flux has the substitution built in. Argo CD
   leaves it to a plugin: code we run, version and test ourselves (`make
   k8s-lint` checks its edge cases).

3. **Waves only wait if Argo CD reads an Application's health.** Argo CD
   removed the `Application` health check in 1.8. Without it, the root counts
   a child as Healthy the moment it exists, and every wave starts at once.
   The documented Lua check is put back in `argocd-cm`. `argo-check.sh`
   reads the order from each Application's first sync and its first
   "-> Healthy" event, and checks that no wave started early.

   The documented check isn't enough on its own. Argo CD leaves resources
   that aren't live yet out of an Application's health, so right after a
   sync, before its cache has the new Jobs, `migrations` is Healthy while
   still OutOfSync. On the Mac's end-of-K5 gate, apps-core started 2 to 4 s
   before the migration Jobs completed, in both runs. CI's runner had passed
   only on timing. The check in `argocd-cm` (`application-health.lua`)
   therefore also waits for Synced and for no sync running, and a Go test
   runs it the way Argo CD does.

4. **Two locks for tenants instead of one.** Flux runs a zone's
   Kustomization as the zone's `deployer`, so RBAC alone confines it.

   Argo CD applies as itself (cluster-admin) unless sync impersonation is
   on. Impersonation is beta since 3.5. With it on, every destination needs
   an account, so the platform's own Applications get `argocd:platform`,
   bound to cluster-admin as Flux's controllers are.

   The AppProjects `data` and `core` add a lock Flux doesn't have: the
   project refuses another namespace before anything reaches the API server.
   `argo-check.sh` shows both locks:
   - a ResourceQuota in core, which the project allows, fails as forbidden
     for `system:serviceaccount:core:deployer`;
   - an Application of project core aimed at namespace data is refused by
     the project.

5. **Bootstrap.** Terraform installs the chart, then applies with `kubectl`
   the account `argocd:platform`, the AppProject `platform` and the root.
   They need Argo CD's CRDs, which a fresh cluster doesn't have at plan time.
   Flux's bootstrap Job does the same job for the `FluxInstance`.

## What we'd lose by moving

- **Image automation without Git writes.** Flux Operator follows a digest
  and pins it in the rendered Kustomization; nothing is committed. Argo CD
  Image Updater either commits to Git or edits the Application.
- **Substitution and `dependsOn` as first-class fields.** Both become
  conventions on Argo CD: a plugin, waves inside one root, and a Lua health
  check to make the waves wait. A wave orders a whole set of Applications;
  Flux's `dependsOn` names exactly what one step waits for.
- **Tenancy by default.** Flux's `serviceAccountName` is GA. Argo CD's
  impersonation is beta and global: on for one tenant means an account for
  every destination.
- **RBAC objects in a tenant's sync.** On v3.6.7 a sync's dry run is
  always client-side, and a client-side apply sends RBAC objects through
  `kubectl auth reconcile` (`gitops-engine`, `resource_ops.go`). Under
  impersonation, a RoleBinding that the deployer may not create crashed
  there with a nil pointer, instead of getting the API server's refusal.
  It was still not created. So `argo-check.sh`'s escape uses a
  ResourceQuota instead. No zone Application carries RBAC objects, so
  whether an allowed one syncs wasn't tested.
- **A small footprint.** Argo CD here runs an application controller, a
  repo-server with a sidecar, an API server, Redis and the ApplicationSet
  controller. Flux runs its controllers, with no API server, UI or cache.

What Argo CD gives in return: the UI and its live diff, sync windows, manual
sync and rollback per Application, and `ApplicationSet` for many clusters.
AWS also runs Argo CD as a managed EKS capability, off the worker nodes
(TRD §7.1).

## Not on the Argo CD cluster

- The money-out component.
- The observability stack, Loki, Grafana and Prometheus. So `smoke-console`
  doesn't require the console's signals there.
- The image automation.
- The leader test: Argo CD's self-heal would undo its scaling.

Each could be added the same way; none changes the comparison.
