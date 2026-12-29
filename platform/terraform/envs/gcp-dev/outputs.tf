output "cluster" {
  description = "The cluster, for `gcloud container clusters get-credentials`."
  value       = { name = module.cluster.name, location = module.cluster.location, endpoint = module.cluster.endpoint }
}

output "postgres_host" {
  description = "Cloud SQL's private address."
  value       = module.data.postgres_host
}

output "archive_bucket" {
  description = "The ledger archive's bucket."
  value       = module.data.archive_bucket
}

output "flux" {
  description = "What envs/cloud-flux needs: the cluster to install Flux on, how to log in to it, and the values the manifests under platform/ and deploy/k8s read as Flux variables. No secrets."
  value = {
    instance = "gke-dev"
    host     = "https://${module.cluster.endpoint}"
    ca       = module.cluster.cluster_ca_certificate
    # gcloud's own plugin, as the person who runs it.
    login = { command = "gke-gcloud-auth-plugin", args = [] }

    runtime_vars = {
      gcp_project    = var.project_id
      kind_node_cidr = module.network.node_cidr # the nodes', whatever the name says
      postgres_cidr  = module.network.private_services_cidr
      postgres_host  = module.data.postgres_host
    }
  }
}
