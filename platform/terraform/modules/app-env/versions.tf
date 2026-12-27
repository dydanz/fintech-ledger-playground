terraform {
  required_version = ">= 1.11" # ephemeral outputs

  required_providers {
    random = {
      source  = "hashicorp/random"
      version = "~> 3.9"
    }
  }
}
