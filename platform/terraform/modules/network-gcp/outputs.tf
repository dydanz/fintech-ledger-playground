output "network_id" {
  description = "The VPC."
  value       = google_compute_network.this.id
}

output "subnetwork_id" {
  description = "The nodes' subnet."
  value       = google_compute_subnetwork.nodes.id
}

output "pod_range_names" {
  description = "Each zone's pod range (a secondary range of the subnet), for its node pool."
  value       = { for z, r in local.pod_ranges : z => r.name }
}

output "service_range_name" {
  description = "The ClusterIPs' range."
  value       = "${var.name}-services"
}

output "node_tags" {
  description = "Each zone's network tag, for its node pool: the firewall rules' targets."
  value       = local.node_tags
}

output "node_cidr" {
  description = "The nodes' addresses: where load balancers' and the control plane's traffic comes from, for the NetworkPolicies."
  value       = var.node_cidr
}

output "private_services_connection" {
  description = "The peering Cloud SQL's private address needs: pass it on, so the instance is made after it and destroyed before it."
  value       = google_service_networking_connection.private_services.id
}

output "private_services_cidr" {
  description = "The peered range Cloud SQL's address is in, for the NetworkPolicies."
  value       = var.private_services_cidr
}
