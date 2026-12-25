# The laptop cluster (plan K2.4, TRD §6.3): kind-cluster, the local secret
# store (seed-secrets.tf, K3.3), then Flux following this repository's main.
# `make k8s-up` / `make k8s-down` apply and destroy it; nightly-local.yml does
# the same on a runner every night. State is a local file here
# (terraform.tfstate, ignored), never shared.
#
# The kubeconfig is the repository's .local/kubeconfig, never ~/.kube/config
# (which may point at a real cluster): `export KUBECONFIG=$PWD/.local/kubeconfig`.

terraform {
  required_version = ">= 1.11"

  required_providers {
    kind = {
      source  = "tehcyx/kind"
      version = "~> 0.13.0"
    }
    docker = {
      source  = "kreuzwerker/docker"
      version = "~> 4.7"
    }
    local = {
      source  = "hashicorp/local"
      version = "~> 2.9"
    }
    helm = {
      source  = "hashicorp/helm"
      version = "~> 3.3"
    }
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = "~> 3.6"
    }
  }
}

locals {
  # platform/terraform/envs/local -> the repository root.
  repo = abspath("${path.root}/../../../..")
  # The app images are GHCR's (main@digest, signed by images.yml) unless they
  # were loaded into kind: the ci overlay, or LOAD_IMAGES=1.
  images_from_ghcr = var.image_automation && coalesce(var.apps_overlay, "local") == "local"
}

module "cluster" {
  source = "../../modules/kind-cluster"

  name            = "ledger"
  node_image      = var.node_image
  kubeconfig_path = "${local.repo}/.local/kubeconfig"
  work_dir        = "${local.repo}/.local/kind"

  # The data stores on the host, for make k8s-test-integration (K3.2): the
  # NodePort Services in deploy/k8s/overlays/local/data. Not compose's ports,
  # so both can run at once.
  data_ports = [
    { host_port = 15432, node_port = 30432 }, # Postgres (ledger-pg-host)
    { host_port = 16379, node_port = 30379 }, # Redis (redis-host)
    { host_port = 19094, node_port = 30094 }, # Kafka broker 0, listener host
  ]
}

provider "kubernetes" {
  host                   = module.cluster.endpoint
  client_certificate     = module.cluster.client_certificate
  client_key             = module.cluster.client_key
  cluster_ca_certificate = module.cluster.cluster_ca_certificate
}

provider "helm" {
  kubernetes = {
    host                   = module.cluster.endpoint
    client_certificate     = module.cluster.client_certificate
    client_key             = module.cluster.client_key
    cluster_ca_certificate = module.cluster.cluster_ca_certificate
  }
}

# The bank simulators on the partner network (TRD §11.5, plan K5.3), with
# the money-out component: containers outside the cluster, reached only
# through the egress waypoint on the dmz node.
module "partner_banks" {
  source = "../../modules/partner-banks"
  count  = var.money_out ? 1 : 0

  cluster_name     = module.cluster.name
  network          = module.cluster.partner_network
  values           = module.secrets.values
  kubeconfig_path  = module.cluster.kubeconfig_path
  context          = module.cluster.context
  keys_namespace   = module.secrets.namespace
  keys_secret_name = module.secrets.keys_secret_name
  keys_dir         = "${local.repo}/.local/kind/partner-keys"
  # GHCR's main, or the image `make images` (kind-e2e.yml: its build step)
  # left on the host when the apps' images are loaded into kind
  # (LOAD_IMAGES=1, the ci overlay). Bank C runs on the e2e suite's timings
  # in the ci overlay (deploy/e2e/money-out.yml).
  image         = local.images_from_ghcr ? "ghcr.io/dydanz/bank-simulator:main" : "bank-simulator:local"
  sim_c_timings = coalesce(var.apps_overlay, "local") == "ci" ? { SIM_C_WEBHOOK_DELAY = "100ms", SIM_C_ACK_TTL = "4s", SIM_C_EXEC_TTL = "6s" } : {}
  # Host ports only for the e2e suite (the ci overlay: make k8s-e2e-money-out
  # calls their /_sim API on 127.0.0.1:18191…). Docker Desktop (Engine 29 on
  # the Mac) accepts a published container port from every network, not only
  # through the host address, so a published bank is reachable from every
  # kind node: the partner network's isolation (TRD §11.5) holds only without
  # them (end-of-K5 gate). Linux Docker Engine 28 (the runners) blocks that.
  host_ports = coalesce(var.apps_overlay, "local") == "ci" ? [18191, 18192, 18193, 18194] : []
}

module "flux" {
  source = "../../modules/flux-bootstrap"
  count  = var.flux ? 1 : 0

  instance_yaml        = file("${local.repo}/platform/clusters/local/flux-system/flux-instance.yaml")
  distribution_version = var.flux_version
  sync_ref             = var.sync_ref
  runtime_vars = merge(
    var.apps_overlay == null ? {} : { apps_overlay = var.apps_overlay },
    # Images follow GHCR's main digests unless they were loaded into kind
    # (ci overlay, LOAD_IMAGES=1): platform/clusters/local/apps.yaml.
    { image_automation = local.images_from_ghcr ? "enabled" : "disabled" },
    # Kyverno's signed-image rule (deploy/k8s/policies/kyverno, K4.5) refuses
    # unsigned images where they come from GHCR, and only reports them where
    # they were loaded into kind (local builds carry no signature).
    { image_verification = local.images_from_ghcr ? "Deny" : "Audit" },
    # The money-out component and the bank simulators (K3.6; overlays/ci has
    # them since K3.7, for the e2e suite on Kubernetes).
    { money_out = var.money_out ? "enabled" : "disabled" },
    # Where traffic from outside the pod network comes from: the NetworkPolicies
    # of the kind clusters let the Gateways and the host's NodePorts in from
    # it (deploy/k8s/components/kind-node-network, K4.2).
    module.cluster.node_cidr == null ? {} : { kind_node_cidr = module.cluster.node_cidr },
    # The partner network (K5.3): the egress waypoint's and the Gateway
    # partner's NetworkPolicies, bank C's callback address
    # (platform/infrastructure/configs/local/edge, overlays/local/money-out),
    # and each bank's address, the ServiceEntries' endpoints.
    module.cluster.partner_network == null ? {} : {
      partner_cidr   = module.cluster.partner_network.cidr
      partner_dmz_ip = module.cluster.partner_network.dmz_ip
    },
    length(module.partner_banks) == 0 ? {} : {
      for b, ip in module.partner_banks[0].addresses : "bank_sim_${b}_ip" => ip
    },
  )

  # The secret store first (seed-secrets.tf): the ClusterSecretStore Flux
  # applies is valid on its first reconcile.
  depends_on = [module.cluster, module.secrets]
}
