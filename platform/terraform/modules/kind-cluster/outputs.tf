output "name" {
  description = "Cluster name."
  value       = kind_cluster.this.name
}

output "context" {
  description = "kube context in kubeconfig_path."
  value       = local.context
}

output "kubeconfig_path" {
  description = "File holding the cluster's kubeconfig (use KUBECONFIG=<this>)."
  value       = kind_cluster.this.kubeconfig_path
}

output "endpoint" {
  description = "Kubernetes API endpoint."
  value       = kind_cluster.this.endpoint
}

output "registry" {
  description = "Push images here (docker push localhost:<port>/<name>:<tag>); nodes pull the same reference."
  value       = "localhost:${var.registry_port}"
}

output "registry_container" {
  description = "Name of the registry container on the kind network."
  value       = docker_container.registry.name
}
