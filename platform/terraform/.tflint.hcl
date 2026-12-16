# tflint for every module and environment under platform/terraform
# (`tflint --recursive`, run by `make tf-check`). The bundled terraform
# ruleset needs no plugin download; the google and aws rulesets come with the
# cloud modules (K6).
config {
  call_module_type = "local"
}

plugin "terraform" {
  enabled = true
  preset  = "recommended"
}
