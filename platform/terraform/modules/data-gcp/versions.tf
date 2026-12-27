terraform {
  required_version = ">= 1.11" # write-only arguments and ephemeral inputs

  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 8.12"
    }
  }
}
