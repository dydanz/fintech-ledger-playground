output "cluster" {
  description = "The cluster, for `aws eks update-kubeconfig`."
  value       = { name = module.cluster.name, region = local.region, endpoint = module.cluster.endpoint }
}

output "postgres_host" {
  description = "RDS' name in the VPC."
  value       = module.data.postgres_host
}

output "archive_bucket" {
  description = "The ledger archive's bucket."
  value       = module.data.archive_bucket
}

output "flux" {
  description = "What envs/cloud-flux needs: the cluster to install Flux on, how to log in to it, and the values the manifests under platform/ and deploy/k8s read as Flux variables. No secrets."
  value = {
    instance = "eks-dev"
    host     = module.cluster.endpoint
    ca       = module.cluster.cluster_ca_certificate
    # As one of admin_principal_arns.
    login = {
      command = "aws"
      args    = ["eks", "get-token", "--region", local.region, "--cluster-name", module.cluster.name, "--output", "json"]
    }

    runtime_vars = {
      archive_bucket   = module.data.archive_bucket
      archive_cidr     = module.network.intra_cidr
      archive_endpoint = module.data.archive_endpoint
      aws_region       = local.region
      cluster_name     = module.cluster.name
      kind_node_cidr   = module.network.vpc_cidr # the nodes', whatever the name says
      postgres_cidr    = module.network.intra_cidr
      postgres_host    = module.data.postgres_host
      vpc_id           = module.network.vpc_id
    }
  }
}
