variable "instance_yaml" {
  description = "The environment's FluxInstance manifest, as committed (file(\"platform/clusters/<env>/flux-system/flux-instance.yaml\")). Applied only if no FluxInstance exists; Flux owns it afterwards."
  type        = string

  validation {
    condition = (
      try(yamldecode(var.instance_yaml).kind, "") == "FluxInstance" &&
      try(yamldecode(var.instance_yaml).metadata.name, "") == "flux" &&
      try(yamldecode(var.instance_yaml).metadata.namespace, "") == "flux-system"
    )
    error_message = "instance_yaml must be a FluxInstance named flux in namespace flux-system."
  }

  validation {
    condition = (
      try(yamldecode(var.instance_yaml).spec.sync.kind, "") == "GitRepository" &&
      can(regex("^platform/clusters/[a-z0-9-]+$", try(yamldecode(var.instance_yaml).spec.sync.path, "")))
    )
    error_message = "instance_yaml must sync a GitRepository at platform/clusters/<env> (TRD §7.2), so Flux reconciles its own FluxInstance from Git."
  }

  validation {
    # 2.7.x or later (TRD §7.2): image automation GA, source-watcher.
    condition     = can(regex("^2\\.([7-9]|[1-9][0-9])\\.", try(yamldecode(var.instance_yaml).spec.distribution.version, "")))
    error_message = "spec.distribution.version must be 2.7.x or later, as a version or a patch range (e.g. \"2.10.x\")."
  }
}

variable "operator_version" {
  description = "Flux Operator Helm chart version, exact (the chart's and the operator's versions are the same). Installed only if Flux Operator is missing; Flux upgrades it from Git afterwards (K3.1)."
  type        = string
  default     = "0.65.0"

  validation {
    condition     = can(regex("^[0-9]+\\.[0-9]+\\.[0-9]+$", var.operator_version))
    error_message = "operator_version must be an exact version such as 0.65.0, never a range or \"latest\"."
  }
}

variable "sync_ref" {
  description = "Git ref the cluster follows instead of main, e.g. refs/heads/<branch> for a CI run of an unmerged branch. Written to the ConfigMap flux-runtime-info as sync_ref; the committed manifests read it as $${sync_ref:=refs/heads/main}, at bootstrap and on every Flux reconcile. null: main."
  type        = string
  default     = null

  validation {
    condition     = var.sync_ref == null || can(regex("^refs/(heads|tags)/[A-Za-z0-9._/-]+$", coalesce(var.sync_ref, "x")))
    error_message = "sync_ref must be a full Git ref, refs/heads/<branch> or refs/tags/<tag>."
  }
}

variable "runtime_vars" {
  description = "More Flux variables for flux-runtime-info, read by the committed manifests as $${name:=default}; e.g. apps_overlay = ci makes platform/clusters/local deploy overlays/ci/core (kind-e2e.yml, K3.2). Never cluster or sync_ref, which have their own inputs."
  type        = map(string)
  default     = {}

  validation {
    condition     = alltrue([for k in keys(var.runtime_vars) : can(regex("^[a-z][a-z0-9_]*$", k)) && !contains(["cluster", "sync_ref"], k)])
    error_message = "runtime_vars keys are lower snake case, and never cluster or sync_ref."
  }
}

variable "distribution_version" {
  description = "Overrides spec.distribution.version of the bootstrap copy only. The integration test bootstraps an older Flux to show that Flux then upgrades itself from Git, with no Terraform run. null: the committed version."
  type        = string
  default     = null
}

variable "revision" {
  description = "Bump to run the bootstrap Job again with unchanged inputs (it then changes nothing that Flux has adopted)."
  type        = number
  default     = 1
}

variable "timeout" {
  description = "How long the bootstrap Job may take, including waiting for the FluxInstance to be Ready."
  type        = string
  default     = "10m"

  validation {
    condition     = can(regex("^[0-9]+[smh]$", var.timeout))
    error_message = "timeout is a number with s, m or h, e.g. 10m."
  }
}
