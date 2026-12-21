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

# For the kubernetes and helm providers of a root module that creates the
# cluster and installs into it in one apply (envs/local, K2.4): unlike a
# kubeconfig file, these are known to Terraform without reading the disk.
output "client_certificate" {
  description = "Client certificate (PEM) of the cluster's admin user."
  value       = kind_cluster.this.client_certificate
  sensitive   = true
}

output "client_key" {
  description = "Client key (PEM) of the cluster's admin user."
  value       = kind_cluster.this.client_key
  sensitive   = true
}

output "cluster_ca_certificate" {
  description = "CA certificate (PEM) of the cluster's API server."
  value       = kind_cluster.this.cluster_ca_certificate
  sensitive   = true
}

output "node_cidr" {
  description = "The kind Docker network's IPv4 range (nodes, cloud-provider-kind's proxies, the host's gateway). null if it has none."
  value       = one([for c in data.docker_network.kind.ipam_config : c.subnet if can(cidrnetmask(c.subnet))])
}

output "partner_network" {
  description = "The partner network (name, cidr, dmz_ip), or null without one."
  value       = var.partner_network == null ? null : { name = docker_network.partners[0].name, cidr = var.partner_network.cidr, dmz_ip = var.partner_network.dmz_ip }
}
