variable "name" {
  description = "The cluster's name, network-aws' name: e.g. ledger-dev."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,22}[a-z0-9]$", var.name))
    error_message = "name: 3 to 24 lower-case letters, digits and hyphens, starting with a letter."
  }
}

variable "kubernetes_version" {
  description = "Kubernetes minor version, the kind node image's (kind-cluster)."
  type        = string
  default     = "1.37"

  validation {
    condition     = can(regex("^1\\.(3[7-9]|[4-9][0-9])$", var.kubernetes_version))
    error_message = "kubernetes_version is 1.37 or later, without a patch number."
  }
}

variable "control_plane_subnet_ids" {
  description = "network-aws' output intra_subnet_ids: where EKS puts the control plane's interfaces."
  type        = list(string)

  validation {
    condition     = length(var.control_plane_subnet_ids) >= 2
    error_message = "control_plane_subnet_ids: subnets in two availability zones."
  }
}

variable "node_subnet_ids" {
  description = "network-aws' output node_subnet_ids: each zone's private subnets."
  type = object({
    dmz  = list(string)
    app  = list(string)
    data = list(string)
  })
}

variable "zone_security_group_ids" {
  description = "network-aws' output zone_security_group_ids: each zone's security group."
  type = object({
    dmz  = string
    app  = string
    data = string
  })
}

variable "zones" {
  description = "One node group per zone, sized as gke-cluster's. Several instance types, so a spot node is easier to get."
  type = map(object({
    instance_types = list(string)
    nodes          = number
    disk_gb        = optional(number, 50)
  }))
  default = {
    dmz  = { instance_types = ["t3.medium", "t3a.medium"], nodes = 1 }
    app  = { instance_types = ["m6i.xlarge", "m5.xlarge", "t3.xlarge"], nodes = 1 }
    data = { instance_types = ["m6i.large", "m5.large", "t3.large"], nodes = 1 }
  }

  validation {
    condition     = toset(keys(var.zones)) == toset(["dmz", "app", "data"])
    error_message = "zones: exactly dmz, app and data (TRD §11.2)."
  }
}

variable "spot" {
  description = "Spot nodes, the cost rule of every cloud session (TRD §15). AWS may take one back at any time: not for production."
  type        = bool
  default     = true
}

variable "api_authorized_cidrs" {
  description = "Who may reach the Kubernetes API from outside the VPC, by name, e.g. { laptop = \"203.0.113.7/32\" }. Empty: no public endpoint."
  type        = map(string)
  default     = {}

  validation {
    condition     = alltrue([for c in values(var.api_authorized_cidrs) : can(cidrhost(c, 0)) && try(tonumber(split("/", c)[1]) >= 24, false)])
    error_message = "api_authorized_cidrs: CIDRs of /24 or narrower; the API is never open to the internet."
  }
}

variable "admin_principal_arns" {
  description = "IAM roles or users that administer the cluster, by name. Nobody else can, not even whoever ran Terraform."
  type        = map(string)

  validation {
    condition     = length(var.admin_principal_arns) > 0 && alltrue([for a in values(var.admin_principal_arns) : can(regex("^arn:aws:iam::[0-9]{12}:(role|user)/", a))])
    error_message = "admin_principal_arns: at least one IAM role or user ARN; without one nobody could get into the cluster."
  }
}

variable "deletion_protection" {
  description = "EKS refuses to delete the cluster. A cloud day's destroy turns it off first, on purpose."
  type        = bool
  default     = true
}

variable "tags" {
  description = "Tags on everything, for the bill."
  type        = map(string)
  default     = {}
}
