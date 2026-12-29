# platform/terraform is the root `terraform test` runs from (tests/*.tftest.hcl
# call the modules with `module { source = "./modules/..." }`). It declares no
# resources; this block only maps the mock providers' names to their sources,
# and its .terraform.lock.hcl pins them.

terraform {
  required_version = ">= 1.7"

  required_providers {
    kind = {
      source  = "tehcyx/kind"
      version = "~> 0.13.0"
    }
    docker = {
      source  = "kreuzwerker/docker"
      version = "~> 4.7"
    }
    local = {
      source  = "hashicorp/local"
      version = "~> 2.9"
    }
    helm = {
      source  = "hashicorp/helm"
      version = "~> 3.3"
    }
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = "~> 3.6"
    }
    random = {
      source  = "hashicorp/random"
      version = "~> 3.9"
    }
    google = {
      source  = "hashicorp/google"
      version = "~> 8.12"
    }
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.75"
    }
  }
}
