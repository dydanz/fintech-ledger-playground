output "sync" {
  description = "What the cluster's Flux follows."
  value       = merge(module.flux.sync, { ref = module.flux.sync_ref })
}

output "runtime_info" {
  description = "Data of the ConfigMap flux-runtime-info."
  value       = module.flux.runtime_info
}
