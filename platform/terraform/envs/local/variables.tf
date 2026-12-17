variable "flux" {
  description = "Bootstrap Flux. false: a bare cluster (make k8s-up K8S_FLUX=0), with no operators and no app."
  type        = bool
  default     = true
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
