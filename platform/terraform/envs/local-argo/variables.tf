variable "node_image" {
  description = "kind node image, pinned by digest; null keeps the kind-cluster module's default. make k8s-argo-up NODE_IMAGE=..."
  type        = string
  default     = null
}

variable "sync_ref" {
  description = "Git ref Argo CD follows instead of main (refs/heads/<branch>, pushed to GitHub). make k8s-argo-up SYNC_REF=..."
  type        = string
  default     = null
}

variable "apps_overlay" {
  description = "The app overlay the Applications deploy, deploy/k8s/overlays/<apps_overlay>/core: local (the default, images from GHCR's main tag) or ci (the images kind-e2e.yml built and loaded, tag ci). make k8s-argo-up APPS_OVERLAY=ci"
  type        = string
  default     = null

  validation {
    condition     = var.apps_overlay == null || contains(["local", "ci"], coalesce(var.apps_overlay, "local"))
    error_message = "apps_overlay is local or ci."
  }
}

variable "image_automation" {
  description = "As envs/local's: false when the images were loaded into kind (make k8s-argo-up LOAD_IMAGES=1), so Kyverno's signed-image rule only reports (Audit). There is no image automation on this cluster: the overlays' own tags stand either way."
  type        = bool
  default     = true
}
