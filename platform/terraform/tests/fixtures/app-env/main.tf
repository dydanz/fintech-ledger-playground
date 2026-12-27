# app-env's output is ephemeral, which a root module can't output and a test
# can't read. An ephemeral variable's validation can: ./check asserts in it.
terraform {
  required_version = ">= 1.11"
}

variable "dotenv" {
  type = string
}

module "app_env" {
  source = "../../../modules/app-env"
  dotenv = var.dotenv
}

module "check" {
  source = "./check"
  values = module.app_env.values
  dotenv = var.dotenv
}
