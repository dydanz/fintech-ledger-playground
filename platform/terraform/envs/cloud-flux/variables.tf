variable "cluster" {
  description = "The output `flux` of envs/gcp-dev or envs/aws-dev, as it is."
  type = object({
    instance     = string
    host         = string
    ca           = string
    login        = object({ command = string, args = list(string) })
    runtime_vars = map(string)
  })

  validation {
    condition     = contains(["gke-dev", "eks-dev"], var.cluster.instance)
    error_message = "cluster.instance is a cloud cluster of platform/clusters: gke-dev or eks-dev."
  }
  validation {
    condition     = startswith(var.cluster.host, "https://") && can(base64decode(var.cluster.ca))
    error_message = "cluster.host is an https URL and cluster.ca base64."
  }
}

variable "runtime_vars" {
  description = "More Flux variables, for what Terraform doesn't know: public_client_cidr, the one address range the Gateway `public` takes traffic from (nobody by default), and for money-out partner_cidr, partner_host and bank_sim_<a-d>_ip."
  type        = map(string)
  default     = {}

  validation {
    condition = alltrue([
      for k in ["public_client_cidr", "partner_cidr"] :
      try(tonumber(split("/", var.runtime_vars[k])[1]) >= 16 && cidrhost(var.runtime_vars[k], 0) != "", !contains(keys(var.runtime_vars), k))
    ])
    error_message = "public_client_cidr and partner_cidr are ranges of /16 or smaller: the listeners are plain HTTP, never open to everyone."
  }
}

variable "sync_ref" {
  description = "Git ref the cluster follows instead of main, e.g. refs/heads/<branch>."
  type        = string
  default     = null
}
