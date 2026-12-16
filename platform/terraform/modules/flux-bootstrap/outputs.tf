output "namespace" {
  description = "Namespace of Flux and its FluxInstance."
  value       = local.instance.metadata.namespace
}

output "instance_name" {
  description = "Name of the FluxInstance."
  value       = local.instance.metadata.name
}

output "sync" {
  description = "What the bootstrapped Flux syncs: kind, url, path, and ref as committed (with its variable)."
  value       = local.instance.spec.sync
}

output "sync_ref" {
  description = "The Git ref the cluster follows (the committed ref's variable, resolved)."
  value       = local.sync_ref
}

output "runtime_info" {
  description = "Data of the ConfigMap flux-runtime-info."
  value       = local.runtime_info
}

output "distribution_version" {
  description = "Flux distribution version the bootstrap installs (after overrides); Flux then follows Git."
  value       = local.instance_override.spec.distribution.version
}

output "bootstrap_yaml" {
  description = "The FluxInstance manifest handed to the bootstrap Job."
  value       = local.bootstrap_yaml
}
