variable "name" {
  description = "Prefix of every resource's name, e.g. ledger-dev."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,30}[a-z0-9]$", var.name))
    error_message = "name: 3 to 32 lower-case letters, digits and hyphens, starting with a letter."
  }
}

variable "region" {
  description = "GCP region of the subnet, the router and the NAT."
  type        = string
}

variable "node_cidr" {
  description = "The nodes' addresses (the subnet's primary range)."
  type        = string
  default     = "10.10.0.0/24"
}

variable "pod_cidrs" {
  description = "One pod range per zone. GKE gives each node a /24 of it (110 pods), so a /20 is 16 nodes."
  type = object({
    dmz  = string
    app  = string
    data = string
  })
  default = {
    dmz  = "10.20.0.0/20"
    app  = "10.20.16.0/20"
    data = "10.20.32.0/20"
  }
}

variable "service_cidr" {
  description = "ClusterIPs."
  type        = string
  default     = "10.20.48.0/20"
}

variable "private_services_cidr" {
  description = "The range peered with Google's service network: Cloud SQL's private address is in it. A /24 at least; Google recommends /16 to /20."
  type        = string
  default     = "10.30.0.0/20"

  validation {
    condition     = can(cidrhost(var.private_services_cidr, 0)) && cidrhost(var.private_services_cidr, 0) == split("/", var.private_services_cidr)[0] && tonumber(split("/", var.private_services_cidr)[1]) <= 24
    error_message = "private_services_cidr is a network address with a prefix of /24 or shorter."
  }
}

variable "nat_pod_zones" {
  description = "Zones whose pods may reach the internet, through Cloud NAT. Never data (TRD §11.2)."
  type        = list(string)
  default     = ["dmz", "app"]

  validation {
    condition     = alltrue([for z in var.nat_pod_zones : contains(["dmz", "app"], z)]) && length(var.nat_pod_zones) > 0
    error_message = "nat_pod_zones: dmz, app or both; the data zone has no egress."
  }
}

variable "app_zone_ports" {
  description = "TCP ports dmz and data pods may reach on the app nodes: DNS, Loki, Istio's HBONE (the waypoints and ztunnel) and istiod."
  type        = list(number)
  default     = [53, 3100, 15008, 15012]
}
