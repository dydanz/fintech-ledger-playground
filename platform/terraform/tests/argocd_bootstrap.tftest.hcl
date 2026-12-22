# Plan task K5.7: the argocd-bootstrap module's plan, with a mock Helm
# provider (no cluster). What Argo CD then does on a cluster (the waves, the
# tenants, the smokes) is scripts/k8s/argo-check.sh's, in kind-e2e's
# dispatch-only job argo.

mock_provider "helm" {}

variables {
  kubeconfig_path = "/tmp/kubeconfig"
  context         = "kind-ledger-argo"
}

run "root_follows_main_by_default" {
  command = plan
  module {
    source = "./modules/argocd-bootstrap"
  }

  assert {
    condition     = output.root.spec.source.path == "platform/clusters/local-argo" && output.root.spec.source.repoURL == "https://github.com/dydanz/fintech-ledger-playground.git"
    error_message = "the root Application follows platform/clusters/local-argo in this repository"
  }
  assert {
    condition     = output.root.spec.source.targetRevision == "refs/heads/main"
    error_message = "without sync_ref the root follows main"
  }
  assert {
    condition     = output.root.spec.source.plugin.env == [{ name = "sync_ref", value = "refs/heads/main" }]
    error_message = "the root's plugin gets sync_ref, the children's targetRevision"
  }
  assert {
    condition     = output.root.spec.project == "platform" && output.root.spec.syncPolicy.automated.prune && output.root.spec.syncPolicy.automated.selfHeal
    error_message = "the root is the platform's, synced automatically with prune and self-heal"
  }
}

run "sync_ref_and_runtime_vars_reach_the_root" {
  command = plan
  module {
    source = "./modules/argocd-bootstrap"
  }
  variables {
    sync_ref     = "refs/heads/feat/x"
    runtime_vars = { apps_overlay = "ci", kind_node_cidr = "172.18.0.0/16" }
  }

  assert {
    condition     = output.root.spec.source.targetRevision == "refs/heads/feat/x"
    error_message = "the root follows sync_ref"
  }
  assert {
    condition     = { for e in output.root.spec.source.plugin.env : e.name => e.value } == { apps_overlay = "ci", kind_node_cidr = "172.18.0.0/16", sync_ref = "refs/heads/feat/x" }
    error_message = "every runtime variable, and sync_ref, is the root's plugin env"
  }
}

run "sync_ref_must_be_a_full_ref" {
  command = plan
  module {
    source = "./modules/argocd-bootstrap"
  }
  variables {
    sync_ref = "main"
  }
  expect_failures = [var.sync_ref]
}

run "runtime_vars_never_sync_ref" {
  command = plan
  module {
    source = "./modules/argocd-bootstrap"
  }
  variables {
    runtime_vars = { sync_ref = "refs/heads/x" }
  }
  expect_failures = [var.runtime_vars]
}

run "argocd_set_up_for_waves_tenants_and_substitution" {
  command = plan
  module {
    source = "./modules/argocd-bootstrap"
  }

  assert {
    condition     = yamldecode(output.values).configs.cm["application.sync.impersonation.enabled"] == "true"
    error_message = "sync impersonation on: the zone Applications apply as their deployer"
  }
  assert {
    condition     = strcontains(yamldecode(output.values).configs.cm["resource.customizations.health.argoproj.io_Application"], "obj.status.health.status")
    error_message = "an Application's health is its own status.health, so the root's waves wait for it"
  }
  assert {
    condition     = strcontains(yamldecode(output.values).configs.cmp.plugins["kustomize-envsubst"].generate.args[0], "kustomize build --load-restrictor LoadRestrictionsNone .")
    error_message = "the plugin kustomize-envsubst builds the path with kustomize, files outside it allowed"
  }
  assert {
    condition = one([for c in yamldecode(output.values).repoServer.extraContainers : c.command if c.name == "kustomize-envsubst"]) == ["/var/run/argocd/argocd-cmp-server"] && contains(
      [for m in one([for c in yamldecode(output.values).repoServer.extraContainers : c.volumeMounts if c.name == "kustomize-envsubst"]) : m.subPath if m.mountPath == "/home/argocd/cmp-server/config/plugin.yaml"],
    "kustomize-envsubst.yaml")
    error_message = "the plugin runs as a repo-server sidecar with its config from argocd-cmp-cm"
  }
  assert {
    condition     = output.project.spec.destinationServiceAccounts == [{ server = "https://kubernetes.default.svc", namespace = "*", defaultServiceAccount = "argocd:platform" }]
    error_message = "the AppProject platform syncs as argocd:platform everywhere (impersonation needs an account for every destination)"
  }
  assert {
    condition     = one([for d in [for y in split("---\n", output.bootstrap_yaml) : yamldecode(y)] : [d.roleRef.name, d.subjects] if d.kind == "ClusterRoleBinding"]) == ["cluster-admin", [{ kind = "ServiceAccount", name = "platform", namespace = "argocd" }]]
    error_message = "argocd:platform is bound to cluster-admin, as Flux's controllers are"
  }
}
