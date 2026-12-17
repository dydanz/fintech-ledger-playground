# Plan task K3.3: the local-secrets module's plan, with a mock provider (no
# cluster). What the store does on a cluster (ESO syncs every ExternalSecret,
# keygen runs once and its keys never reach Git) is shown by nightly-local.yml
# (scripts/k8s/secrets-check.sh, make k8s-secrets-check).

mock_provider "kubernetes" {}

variables {
  dotenv  = file("../../.env.example")
  compose = file("../../docker-compose.yml")
  keys    = ["POSTGRES_PASSWORD", "LEDGER_CLIENTS", "REDIS_GUARD_PASSWORD", "CONSOLE_READ_TOKEN", "FRAUD_CLIENT_TOKEN"]
}

run "dev_values_from_the_repository" {
  command = plan
  module {
    source = "./modules/local-secrets"
  }

  assert {
    condition     = output.values.POSTGRES_PASSWORD == "auth_dev_password" && output.values.REDIS_GUARD_PASSWORD == "guard_dev_password"
    error_message = "passwords come from .env.example"
  }
  assert {
    condition     = length(split(";", output.values.LEDGER_CLIENTS)) == 7 && startswith(output.values.LEDGER_CLIENTS, "onboarding:")
    error_message = "LEDGER_CLIENTS is .env.example's whole line (seven clients)"
  }
  assert {
    condition     = output.values.CONSOLE_READ_TOKEN == "dev-console-token" && output.values.FRAUD_CLIENT_TOKEN == "dev-fraud-token"
    error_message = "the dev tokens .env.example doesn't list come from compose's defaults"
  }
  assert {
    condition     = sort(keys(kubernetes_secret_v1.env.data)) == sort(var.keys)
    error_message = "the store's Secret holds exactly the keys asked for"
  }
}

run "dotenv_wins_over_compose" {
  command = plan
  module {
    source = "./modules/local-secrets"
  }
  variables {
    dotenv  = "# a comment\nA=from-dotenv\nB=first\nB=last\n"
    compose = "x: $${A:-from-compose}\ny: $${C:-only-compose}\nz: $${C:-second}\n"
    keys    = ["A", "B", "C"]
  }

  assert {
    condition     = output.values == { A = "from-dotenv", B = "last", C = "only-compose" }
    error_message = "dotenv wins, a repeated dotenv key keeps its last value, compose's first default fills the rest"
  }
}

run "refuses_a_key_with_no_dev_value" {
  command = plan
  module {
    source = "./modules/local-secrets"
  }
  variables {
    keys = ["POSTGRES_PASSWORD", "NOT_IN_ANY_FILE"]
  }
  expect_failures = [kubernetes_secret_v1.env]
}

run "refuses_a_key_that_is_not_an_env_name" {
  command = plan
  module {
    source = "./modules/local-secrets"
  }
  variables {
    keys = ["postgres-password"]
  }
  expect_failures = [var.keys]
}

run "reader_may_only_get_the_two_secrets" {
  command = plan
  module {
    source = "./modules/local-secrets"
  }

  assert {
    condition = (
      length(kubernetes_role_v1.reader.rule) == 1 &&
      toset(kubernetes_role_v1.reader.rule[0].verbs) == toset(["get"]) &&
      toset(kubernetes_role_v1.reader.rule[0].resources) == toset(["secrets"]) &&
      toset(kubernetes_role_v1.reader.rule[0].resource_names) == toset(["app-env", "money-out-keys"])
    )
    error_message = "the store's ServiceAccount gets app-env and money-out-keys, nothing else (no list, no other Secret)"
  }
  assert {
    condition     = kubernetes_service_account_v1.reader.automount_service_account_token == false
    error_message = "no token is mounted for the reader: ESO requests its own"
  }
  assert {
    condition     = kubernetes_namespace_v1.this.metadata[0].labels["pod-security.kubernetes.io/enforce"] == "restricted"
    error_message = "the store's namespace enforces the restricted Pod Security level"
  }
}

run "keys_are_generated_in_the_cluster" {
  command = plan
  module {
    source = "./modules/local-secrets"
  }

  assert {
    condition     = kubernetes_job_v1.keygen.spec[0].template[0].spec[0].init_container[0].args == tolist(["keygen", "/keys"])
    error_message = "bank-simulator keygen writes the keys"
  }
  assert {
    condition     = kubernetes_job_v1.keygen.spec[0].template[0].spec[0].volume[0].empty_dir[0].medium == "Memory"
    error_message = "the keys are written to memory, never to the node's disk"
  }
  assert {
    condition     = strcontains(kubernetes_job_v1.keygen.spec[0].template[0].spec[0].container[0].args[0], "--ignore-not-found")
    error_message = "the Job keeps existing keys (create only when missing)"
  }
  # The provider sends an unset bool as false; runAsNonRoot=false in a
  # container fails the namespace's restricted Pod Security level (dry run 1).
  assert {
    condition = alltrue([for c in concat(
      kubernetes_job_v1.keygen.spec[0].template[0].spec[0].init_container,
      kubernetes_job_v1.keygen.spec[0].template[0].spec[0].container,
    ) : c.security_context[0].run_as_non_root == true && c.security_context[0].allow_privilege_escalation == false])
    error_message = "every keygen container runs as non-root without privilege escalation (Pod Security restricted)"
  }
  assert {
    condition     = !contains(keys(kubernetes_secret_v1.env.data), "mom-signing.key")
    error_message = "Terraform never holds a generated key"
  }
}

run "refuses_a_kubectl_image_by_tag_only" {
  command = plan
  module {
    source = "./modules/local-secrets"
  }
  variables {
    kubectl_image = "ghcr.io/controlplaneio-fluxcd/flux-operator-bootstrap:v0.11.0"
  }
  expect_failures = [var.kubectl_image]
}
