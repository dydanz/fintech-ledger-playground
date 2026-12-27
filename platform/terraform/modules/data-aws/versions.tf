terraform {
  required_version = ">= 1.11" # write-only arguments and ephemeral inputs

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.75"
    }
  }
}
