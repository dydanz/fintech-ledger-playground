# Dry run for K2.1 path filters (test PR, not for merge).
# A stand-in so `make tf-check` and terraform.yml have something to check
# before the first real module. K2.2 (kind-cluster) removes it.

terraform {
  required_version = ">= 1.7"
}

variable "environment" {
  description = "Environment name: lower case letters, digits and dashes."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,30}$", var.environment))
    error_message = "environment must be 2-31 characters of a-z, 0-9 and '-', starting with a letter."
  }
}

output "cluster_name" {
  description = "Name the cluster module will use for this environment."
  value       = "ledger-${var.environment}"
}
