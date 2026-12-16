output "context" {
  description = "kube context of the cluster, in kubeconfig_path."
  value       = module.cluster.context
}

output "kubeconfig_path" {
  description = "export KUBECONFIG=<this>."
  value       = module.cluster.kubeconfig_path
}

output "registry" {
  description = "Local registry: docker push localhost:5001/<image>; pods pull the same reference."
  value       = module.cluster.registry
}

output "flux_sync_ref" {
  description = "Git ref Flux follows (null without Flux)."
  value       = var.flux ? module.flux[0].sync_ref : null
}
