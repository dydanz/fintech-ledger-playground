# Plan task K5.3: the partner-banks module's plan, with a mock provider (no
# Docker, no cluster). What the banks do on a cluster (only the dmz node
# reaches them, each bank middleware its own bank through the egress gateway)
# is scripts/k8s/egress-check.sh (make k8s-egress).

mock_provider "docker" {}

variables {
  cluster_name     = "ledger"
  network          = { name = "partners", cidr = "172.29.0.0/24", dmz_ip = "172.29.0.2" }
  kubeconfig_path  = "/work/.local/kubeconfig"
  context          = "kind-ledger"
  keys_namespace   = "local-secrets"
  keys_secret_name = "money-out-keys"
  keys_dir         = "/work/.local/kind/partner-keys"
  values = {
    SIM_A_CLIENT_KEY    = "a-key", SIM_A_CLIENT_SECRET = "a-secret",
    SIM_B_CLIENT_SECRET = "b-secret", SIM_B_API_KEY = "b-key", SIM_B_API_SECRET = "b-api-secret",
    SIM_C_API_KEY       = "c-key", SIM_C_AAA_SECRET = "c-secret",
    SIM_D_CLIENT_KEY    = "d-key", SIM_D_SECRET = "d-secret",
  }
}

run "four_banks_on_the_partner_network" {
  command = plan
  module {
    source = "./modules/partner-banks"
  }

  assert {
    condition     = sort(keys(docker_container.bank)) == tolist(["a", "b", "c", "d"])
    error_message = "one container per stub bank contract, a to d"
  }
  assert {
    condition     = output.addresses == { a = "172.29.0.11", b = "172.29.0.12", c = "172.29.0.13", d = "172.29.0.14" }
    error_message = "the banks are at .11 to .14 of the partner network (the egress ServiceEntries' endpoints)"
  }
  assert {
    condition = alltrue([for b, c in docker_container.bank :
    length(c.networks_advanced) == 1 && one(c.networks_advanced).name == "partners" && one(c.networks_advanced).ipv4_address == output.addresses[b]])
    error_message = "each bank is on the partner network only, at its address"
  }
  assert {
    condition     = alltrue([for b, c in docker_container.bank : contains([for l in c.labels : "${l.label}=${l.value}"], "io.x-k8s.kind.cluster=ledger")])
    error_message = "each bank carries the cluster's label (platform/scripts/leftovers.sh)"
  }
}

run "host_ports_on_loopback_only" {
  command = plan
  module {
    source = "./modules/partner-banks"
  }

  assert {
    condition = alltrue([for b, c in docker_container.bank :
    alltrue([for p in c.ports : p.ip == "127.0.0.1" && p.internal == 8090])])
    error_message = "the banks' ports are published on 127.0.0.1 only"
  }
  assert {
    condition     = one(docker_container.bank["a"].ports).external == 18191 && one(docker_container.bank["d"].ports).external == 18194
    error_message = "bank a on 18191 … bank d on 18194, as compose (e2e/moneyout helpers_test.go)"
  }
}

run "only_bank_a_mounts_the_public_key" {
  command = plan
  module {
    source = "./modules/partner-banks"
  }

  assert {
    condition     = length(docker_container.bank["a"].volumes) == 1 && one(docker_container.bank["a"].volumes).read_only == true && one(docker_container.bank["a"].volumes).container_path == "/keys"
    error_message = "bank A reads the partner public key read-only from /keys"
  }
  assert {
    condition     = alltrue([for b in ["b", "c", "d"] : length(docker_container.bank[b].volumes) == 0])
    error_message = "only bank A mounts the keys directory"
  }
  assert {
    condition     = contains(docker_container.bank["a"].env, "SIM_A_PARTNER_PUBLIC_KEY_FILE=/keys/bank-a-partner.pub") && contains(docker_container.bank["c"].env, "SIM_C_API_KEY=c-key")
    error_message = "the banks get compose's settings and the store's dev credentials"
  }
}

run "refuses_three_host_ports" {
  command = plan
  module {
    source = "./modules/partner-banks"
  }
  variables {
    host_ports = [18191, 18192, 18193]
  }
  expect_failures = [var.host_ports]
}
