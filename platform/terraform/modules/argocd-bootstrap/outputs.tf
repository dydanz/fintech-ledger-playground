output "namespace" {
  description = "Argo CD's namespace."
  value       = local.namespace
}

output "values" {
  description = "The argo-cd chart's values, as YAML."
  value       = yamlencode(local.values)
}

output "root" {
  description = "The root Application."
  value       = local.root
}

output "project" {
  description = "The AppProject platform."
  value       = local.project
}

output "bootstrap_yaml" {
  description = "What kubectl applies after the chart: the platform's account, the AppProject platform, the root Application."
  value       = local.bootstrap_yaml
}
