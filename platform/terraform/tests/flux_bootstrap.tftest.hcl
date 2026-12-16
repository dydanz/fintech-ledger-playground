# Plan task K2.3: the flux-bootstrap module's plan, with mock providers (no
# cluster), on the committed platform/clusters/local manifests. What the
# bootstrap Job does on a cluster (create-if-missing, idempotent re-runs, the
# temporary RBAC deleted, Flux upgrading itself from Git) is shown by
# scripts/tf/flux-bootstrap-it.sh, run by terraform.yml's flux-bootstrap job.

mock_provider "helm" {}
mock_provider "kubernetes" {}

variables {
  instance_yaml = file("../clusters/local/flux-system/flux-instance.yaml")
}

run "local_instance_syncs_its_own_path" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }

  assert {
    condition     = output.sync.path == "platform/clusters/local"
    error_message = "the local FluxInstance must sync platform/clusters/local, where it lives itself"
  }
  assert {
    condition     = output.sync.url == "https://github.com/dydanz/fintech-ledger-playground.git" && output.sync_ref == "refs/heads/main"
    error_message = "the local FluxInstance syncs this repository's main branch"
  }
  assert {
    condition     = output.sync.ref == "$${sync_ref:=refs/heads/main}"
    error_message = "the committed ref must read the runtime variable sync_ref, main by default"
  }
  assert {
    condition     = output.runtime_info == { cluster = "local" }
    error_message = "flux-runtime-info holds the environment, and no sync_ref unless one is given"
  }
  assert {
    condition     = output.namespace == "flux-system" && output.instance_name == "flux"
    error_message = "FluxInstance flux in flux-system"
  }
}

run "sync_kustomization_substitutes_runtime_info" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }

  # Without this patch Flux would apply the file with the variable's default
  # (main) and move a branch run's cluster to main.
  assert {
    condition = one([for p in yamldecode(output.bootstrap_yaml).spec.kustomize.patches :
      yamldecode(p.patch)[0].value.substituteFrom[0].name if p.target.kind == "Kustomization" && p.target.name == "flux-system"
    ]) == "flux-runtime-info"
    error_message = "the flux-system Kustomization must substitute from flux-runtime-info"
  }
}

run "committed_manifest_applied_unchanged" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }

  # Byte for byte, so Flux's first reconcile of the same file is a no-op.
  assert {
    condition     = output.bootstrap_yaml == var.instance_yaml
    error_message = "without overrides the bootstrap must apply the committed file unchanged"
  }
}

run "sync_ref_goes_to_runtime_info_not_the_manifest" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }
  variables {
    sync_ref = "refs/heads/feat/k8s-k2-3-flux-bootstrap"
  }

  assert {
    condition     = output.runtime_info == { cluster = "local", sync_ref = "refs/heads/feat/k8s-k2-3-flux-bootstrap" }
    error_message = "sync_ref must be written to flux-runtime-info"
  }
  assert {
    condition     = output.sync_ref == "refs/heads/feat/k8s-k2-3-flux-bootstrap"
    error_message = "the cluster follows the given ref"
  }
  # The manifest stays the committed one: Flux substitutes the same
  # ConfigMap when it reconciles the file, so nothing flips back to main.
  assert {
    condition     = output.bootstrap_yaml == var.instance_yaml
    error_message = "sync_ref must not edit the manifest"
  }
}

run "runtime_vars_go_to_runtime_info" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }
  variables {
    runtime_vars = { apps_overlay = "ci" }
  }

  assert {
    condition     = output.runtime_info == { cluster = "local", apps_overlay = "ci" }
    error_message = "runtime_vars must be written to flux-runtime-info next to cluster"
  }
}

run "refuses_runtime_vars_that_shadow_an_input" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }
  variables {
    runtime_vars = { sync_ref = "refs/heads/x" }
  }
  expect_failures = [var.runtime_vars]
}

run "refuses_a_short_ref" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }
  variables {
    sync_ref = "main"
  }
  expect_failures = [var.sync_ref]
}

run "distribution_override_for_the_upgrade_check" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }
  variables {
    distribution_version = "2.9.x"
  }

  assert {
    condition     = output.distribution_version == "2.9.x" && output.sync_ref == "refs/heads/main"
    error_message = "distribution_version must set spec.distribution.version only"
  }
  assert {
    condition = (
      yamldecode(output.bootstrap_yaml).spec.kustomize == yamldecode(var.instance_yaml).spec.kustomize &&
      yamldecode(output.bootstrap_yaml).spec.sync == yamldecode(var.instance_yaml).spec.sync &&
      yamldecode(output.bootstrap_yaml).spec.components == yamldecode(var.instance_yaml).spec.components &&
      yamldecode(output.bootstrap_yaml).spec.cluster == yamldecode(var.instance_yaml).spec.cluster
    )
    error_message = "the override must keep the rest of the manifest"
  }
}

run "refuses_a_range_for_the_operator" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }
  variables {
    operator_version = "0.x"
  }
  expect_failures = [var.operator_version]
}

run "refuses_flux_older_than_2_7" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }
  variables {
    instance_yaml = replace(file("../clusters/local/flux-system/flux-instance.yaml"), "\"2.10.x\"", "\"2.6.x\"")
  }
  expect_failures = [var.instance_yaml]
}

run "refuses_an_instance_that_syncs_elsewhere" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }
  variables {
    instance_yaml = replace(file("../clusters/local/flux-system/flux-instance.yaml"), "path: \"platform/clusters/local\"", "path: \"deploy/k8s\"")
  }
  expect_failures = [var.instance_yaml]
}

run "sync_source_and_ledger_app_ignore_the_same_paths" {
  command = plan
  module {
    source = "./modules/flux-bootstrap"
  }

  # The FluxInstance patches its generated GitRepository with spec.ignore;
  # sources/ledger.yaml must keep exactly the same paths (TRD §4.2).
  assert {
    condition = (
      one([for p in yamldecode(output.bootstrap_yaml).spec.kustomize.patches : yamldecode(p.patch)[0].value if p.target.kind == "GitRepository"]) ==
      yamldecode(file("../clusters/local/sources/ledger.yaml")).spec.ignore
    )
    error_message = "the sync source and ledger-app must ignore the same paths"
  }
  assert {
    condition     = yamldecode(file("../clusters/local/sources/ledger.yaml")).spec.ref.name == output.sync.ref
    error_message = "ledger-app follows the same ref as the sync source (the variable sync_ref, main by default)"
  }
}
