variable "flux" {
  description = "Bootstrap Flux. false: a bare cluster (make k8s-up K8S_FLUX=0), with no operators and no app."
  type        = bool
  default     = true
}

variable "node_image" {
  description = "kind node image, pinned by digest; null keeps the kind-cluster module's default. A new one is a new cluster (plan K5.6: scripts/k8s/upgrade-drill.sh). make k8s-up NODE_IMAGE=..."
  type        = string
  default     = null
}

variable "flux_version" {
  description = "Flux version the bootstrap installs (the bootstrap copy of flux-instance.yaml only); null is the committed one. For a cluster that follows another ref than this checkout's (plan K5.6's upgrade drill starts on an older one). make k8s-up FLUX_VERSION=..."
  type        = string
  default     = null
}

variable "sync_ref" {
  description = "Git ref Flux follows instead of main (refs/heads/<branch>, pushed to GitHub). make k8s-up SYNC_REF=..."
  type        = string
  default     = null
}

variable "apps_overlay" {
  description = "The app overlay Flux deploys, deploy/k8s/overlays/<apps_overlay>/core: local (the default, images from GHCR) or ci (the images kind-e2e.yml built and loaded, tag ci). make k8s-up APPS_OVERLAY=ci"
  type        = string
  default     = null

  validation {
    condition     = var.apps_overlay == null || contains(["local", "ci"], coalesce(var.apps_overlay, "local"))
    error_message = "apps_overlay is local or ci."
  }
}

variable "image_automation" {
  description = "Pin the app images to GHCR's main digests (platform/clusters/local/image-automation, K3.5). false: the overlays' own tags stand, for images loaded into kind (make k8s-up LOAD_IMAGES=1; APPS_OVERLAY=ci implies it). Written to flux-runtime-info as image_automation = enabled | disabled."
  type        = bool
  default     = true
}

variable "money_out" {
  description = "Run the money-out component (deploy/k8s/components/money-out: MOM, payout-adapter, the bank middlewares) (K3.6), and the bank simulators, containers on the partner network (module partner-banks, K5.3). false: Flux removes their workloads and Terraform the simulators; the money_out database, the topics and the schemas stay. With APPS_OVERLAY=ci it is the e2e suite's variant (overlays/ci/money-out, K3.7); kind-e2e.yml's core job turns it off. Written to flux-runtime-info as money_out = enabled | disabled. make k8s-up MONEY_OUT=0."
  type        = bool
  default     = true
}

variable "github_status_token_file" {
  description = "Path to a file outside the repository holding a GitHub token that may write commit statuses on dydanz/fintech-ledger-playground (K3.5: Flux reports each Kustomization's rollout as local/NAME). Stored in the Secret flux-system/github-status as a write-only value: never in the Terraform state or plan. null: no statuses. make k8s-up STATUS_TOKEN_FILE=..."
  type        = string
  default     = null

  validation {
    condition     = var.github_status_token_file == null || !startswith(abspath(coalesce(var.github_status_token_file, "/")), abspath("${path.root}/../../../.."))
    error_message = "github_status_token_file must be outside the repository (a token file inside it could be committed)."
  }
}

variable "github_status_token_revision" {
  description = "Bump to rewrite the Secret github-status after the token file changed (a write-only value is only sent when this changes)."
  type        = number
  default     = 1
}
