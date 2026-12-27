variable "project_id" {
  description = "The Google Cloud project: one per environment."
  type        = string
}

variable "name" {
  description = "The cluster's name, e.g. ledger-dev."
  type        = string

  validation {
    # The nodes' service account is <name>-nodes: 30 characters at most.
    condition     = can(regex("^[a-z][a-z0-9-]{1,22}[a-z0-9]$", var.name))
    error_message = "name: 3 to 24 lower-case letters, digits and hyphens, starting with a letter."
  }
}

variable "location" {
  description = "A zone (asia-southeast2-a), never a region: one zonal cluster's management fee is within the free tier, a regional one's is not (TRD §15)."
  type        = string

  validation {
    condition     = can(regex("^[a-z]+-[a-z]+[0-9]+-[a-z]$", var.location))
    error_message = "location is a zone such as asia-southeast2-a, not a region."
  }
}

variable "kubernetes_version" {
  description = "The oldest version the control plane may run; GKE upgrades it within the Regular channel. The kind node image's minor (kind-cluster)."
  type        = string
  default     = "1.37"

  validation {
    # A cluster without a default node pool needs 1.36.4 or later.
    condition     = can(regex("^1\\.(3[7-9]|[4-9][0-9])(\\.|$)", var.kubernetes_version))
    error_message = "kubernetes_version is 1.37 or later."
  }
}

variable "network_id" {
  description = "network-gcp's output network_id."
  type        = string
}

variable "subnetwork_id" {
  description = "network-gcp's output subnetwork_id."
  type        = string
}

variable "pod_range_names" {
  description = "network-gcp's output pod_range_names: each zone's pods have their own range."
  type = object({
    dmz  = string
    app  = string
    data = string
  })
}

variable "service_range_name" {
  description = "network-gcp's output service_range_name."
  type        = string
}

variable "node_tags" {
  description = "network-gcp's output node_tags: each zone's network tag, which the firewall rules target."
  type = object({
    dmz  = string
    app  = string
    data = string
  })
}

variable "zones" {
  description = "One node pool per zone, sized as the kind cluster was measured (TRD §5.1)."
  type = map(object({
    machine_type = string
    nodes        = number
    disk_gb      = optional(number, 50)
  }))
  default = {
    dmz  = { machine_type = "e2-small", nodes = 1 }
    app  = { machine_type = "e2-standard-4", nodes = 1 }
    data = { machine_type = "e2-standard-2", nodes = 1 }
  }

  validation {
    condition     = toset(keys(var.zones)) == toset(["dmz", "app", "data"])
    error_message = "zones: exactly dmz, app and data (TRD §11.2)."
  }
}

variable "spot" {
  description = "Spot nodes, the cost rule of every cloud session (TRD §15). Google may take one back at any time: not for production."
  type        = bool
  default     = true
}

variable "api_authorized_cidrs" {
  description = "Who may reach the Kubernetes API from outside the VPC, by name, e.g. { laptop = \"203.0.113.7/32\" }. Empty: nobody."
  type        = map(string)
  default     = {}

  validation {
    condition     = alltrue([for c in values(var.api_authorized_cidrs) : can(cidrhost(c, 0)) && try(tonumber(split("/", c)[1]) >= 24, false)])
    error_message = "api_authorized_cidrs: CIDRs of /24 or narrower; the API is never open to the internet."
  }
}

variable "private_endpoint_only" {
  description = "No public endpoint at all: the API is reached from inside the VPC only."
  type        = bool
  default     = false
}

variable "deletion_protection" {
  description = "Terraform refuses to delete the cluster. A cloud day's destroy turns it off first, on purpose."
  type        = bool
  default     = true
}

variable "labels" {
  description = "Labels on the cluster, for the bill."
  type        = map(string)
  default     = {}
}
