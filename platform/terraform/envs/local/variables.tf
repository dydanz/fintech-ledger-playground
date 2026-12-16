variable "flux" {
  description = "Bootstrap Flux. kind-e2e.yml sets false: a PR's e2e applies that PR's manifests itself (scripts/k8s/deploy.sh)."
  type        = bool
  default     = true
}

variable "sync_ref" {
  description = "Git ref Flux follows instead of main (refs/heads/<branch>, pushed to GitHub). make k8s-up SYNC_REF=..."
  type        = string
  default     = null
}
