variable "name" {
  description = "Prefix of every resource's name, and the cluster's name: the load balancers' controller finds the subnets and security groups by it. E.g. ledger-dev."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,22}[a-z0-9]$", var.name))
    error_message = "name: 3 to 24 lower-case letters, digits and hyphens, starting with a letter."
  }
}

variable "region" {
  description = "AWS region, for the S3 endpoint's service name."
  type        = string
}

variable "availability_zones" {
  description = "Two availability zones: EKS and RDS both want subnets in two. The nodes go in the first."
  type        = list(string)

  validation {
    condition     = length(var.availability_zones) == 2 && length(distinct(var.availability_zones)) == 2
    error_message = "availability_zones: two different ones."
  }
}

variable "node_availability_zones" {
  description = "How many of them the nodes use. 1 as the zonal GKE cluster; 2 for production, with volumes and replicas to match."
  type        = number
  default     = 1

  validation {
    condition     = contains([1, 2], var.node_availability_zones)
    error_message = "node_availability_zones is 1 or 2."
  }
}

variable "vpc_cidr" {
  description = "The VPC's addresses, a /16: pods have addresses of it too."
  type        = string
  default     = "10.40.0.0/16"

  validation {
    condition     = can(cidrhost(var.vpc_cidr, 0)) && endswith(var.vpc_cidr, "/16")
    error_message = "vpc_cidr is a /16."
  }
}

variable "app_zone_ports" {
  description = "TCP ports dmz and data may reach in the app zone: DNS, Loki, Istio's HBONE (the waypoints and ztunnel) and istiod. As network-gcp's."
  type        = list(number)
  default     = [53, 3100, 15008, 15012]
}

variable "tags" {
  description = "Tags on everything, for the bill."
  type        = map(string)
  default     = {}
}
