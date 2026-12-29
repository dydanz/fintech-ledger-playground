output "name" {
  description = "The cluster's name."
  value       = google_container_cluster.this.name
}

output "location" {
  description = "The cluster's zone."
  value       = google_container_cluster.this.location
}

output "endpoint" {
  description = "The API server's address, without the scheme."
  value       = google_container_cluster.this.endpoint
}

output "cluster_ca_certificate" {
  description = "The API server's CA, base64-encoded PEM."
  value       = google_container_cluster.this.master_auth[0].cluster_ca_certificate
}

output "workload_principal_prefix" {
  description = "IAM member of a Kubernetes ServiceAccount, up to \"ns/<namespace>/sa/<name>\": grants go straight to it, with no Google service account and no annotation in between."
  value       = "principal://iam.googleapis.com/projects/${data.google_project.this.number}/locations/global/workloadIdentityPools/${google_container_cluster.this.workload_identity_config[0].workload_pool}/subject"
}

output "node_service_account" {
  description = "The nodes' service account."
  value       = google_service_account.nodes.email
}
