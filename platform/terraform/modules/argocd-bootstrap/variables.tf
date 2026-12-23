variable "chart_version" {
  description = "argo-cd Helm chart version, exact (10.20.13 runs Argo CD v3.6.7)."
  type        = string
  default     = "10.20.13"

  validation {
    condition     = can(regex("^[0-9]+\\.[0-9]+\\.[0-9]+$", var.chart_version))
    error_message = "chart_version must be an exact version such as 10.20.13, never a range or \"latest\"."
  }
}

variable "kubeconfig_path" {
  description = "kubeconfig of the cluster (the kind-cluster module's output); kubectl applies the bootstrap objects with it."
  type        = string
}

variable "context" {
  description = "kube context in kubeconfig_path."
  type        = string
}

variable "repo_url" {
  description = "The Git repository the root Application follows."
  type        = string
  default     = "https://github.com/dydanz/fintech-ledger-playground.git"
}

variable "path" {
  description = "The root Application's path in the repository: the cluster's Applications and AppProjects (platform/clusters/<env>)."
  type        = string
  default     = "platform/clusters/local-argo"

  validation {
    condition     = can(regex("^platform/clusters/[a-z0-9-]+$", var.path))
    error_message = "path must be platform/clusters/<env>."
  }
}

variable "sync_ref" {
  description = "Git ref the cluster follows instead of main, e.g. refs/heads/<branch> for a CI run of an unmerged branch: the root Application's targetRevision, and its plugin variable sync_ref, which the committed Applications read as $${sync_ref:=refs/heads/main}. null: main."
  type        = string
  default     = null

  validation {
    condition     = var.sync_ref == null || can(regex("^refs/(heads|tags)/[A-Za-z0-9._/-]+$", coalesce(var.sync_ref, "x")))
    error_message = "sync_ref must be a full Git ref, refs/heads/<branch> or refs/tags/<tag>."
  }
}

variable "runtime_vars" {
  description = "The root Application's plugin variables (Flux's flux-runtime-info, for Argo CD), read by the committed manifests as $${name:=default}. Never sync_ref, which has its own input."
  type        = map(string)
  default     = {}

  validation {
    condition     = alltrue([for k in keys(var.runtime_vars) : can(regex("^[a-z][a-z0-9_]*$", k)) && k != "sync_ref"])
    error_message = "runtime_vars keys are lower snake case, and never sync_ref."
  }
}
