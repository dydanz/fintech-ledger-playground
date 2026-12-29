# Plan task K6.3: the app-env module, with the real random provider (it calls
# nobody). The assertions are the validations in fixtures/app-env/check.

run "secrets_fit_together" {
  command = plan
  module {
    source = "./tests/fixtures/app-env"
  }
  variables {
    dotenv = file("../../.env.example")
  }
}

run "a_dotenv_without_clients_refused" {
  command = plan
  module {
    source = "./modules/app-env"
  }
  variables {
    dotenv = "POSTGRES_USER=auth\n"
  }
  expect_failures = [var.dotenv]
}
