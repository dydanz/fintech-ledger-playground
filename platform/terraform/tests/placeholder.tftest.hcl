# Plan task K2.1: one test so the Terraform CI has something to run. K2.2
# replaces this with the kind-cluster module's tests.

run "cluster_name_from_environment" {
  command = plan

  module {
    source = "./modules/placeholder"
  }

  variables {
    environment = "local"
  }

  assert {
    condition     = output.cluster_name == "ledger-local"
    error_message = "cluster_name must be ledger-<environment>"
  }
}

run "environment_is_validated" {
  command = plan

  module {
    source = "./modules/placeholder"
  }

  variables {
    environment = "Local_Env"
  }

  expect_failures = [var.environment]
}
