output "context" {
  description = "kube context of the cluster, in kubeconfig_path."
  value       = module.cluster.context
}

output "kubeconfig_path" {
  description = "export KUBECONFIG=<this>."
  value       = module.cluster.kubeconfig_path
}

output "argocd_sync_ref" {
  description = "Git ref the root Application follows."
  value       = module.argocd.root.spec.source.targetRevision
}
