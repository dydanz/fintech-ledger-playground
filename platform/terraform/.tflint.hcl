# tflint for every module and environment under platform/terraform
# (`tflint --recursive`, run by `make tf-check`). The terraform ruleset is
# bundled; `tflint --init` downloads the google and aws ones (K6),
# signed by their maintainers, once.
config {
  call_module_type = "local"
}

plugin "terraform" {
  enabled = true
  preset  = "recommended"
}

plugin "google" {
  enabled = true
  version = "0.41.0"
  source  = "github.com/terraform-linters/tflint-ruleset-google"
}

plugin "aws" {
  enabled = true
  version = "0.50.0"
  source  = "github.com/terraform-linters/tflint-ruleset-aws"
}
