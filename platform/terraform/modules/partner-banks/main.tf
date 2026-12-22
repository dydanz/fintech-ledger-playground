# The bank simulators outside the cluster (TRD §11.5, plan K5.3): one
# container per stub bank contract on the partner network, as a real bank is
# a host on another network. Only the dmz node is attached to that network,
# and only the egress waypoint on it (platform/infrastructure/configs/local/
# edge/egress.yaml) has a ServiceEntry for each bank, so a bank middleware reaches
# its bank through the waypoint or not at all. Until K5.3 they were pods in
# a namespace `partners`.
#
# Their settings are compose's (docker-compose.yml bank-sim-*): the non-secret
# ones here, the credentials from the local secret store's dev values (public
# dev values, never a real credential). bank-sim-a verifies bank-middleware-a's
# signatures with the public half of the partner key pair the cluster
# generated (local-secrets' keygen Job); only that file is copied out.

locals {
  ip = { for i, b in ["a", "b", "c", "d"] : b => cidrhost(var.network.cidr, 11 + i) }

  banks = {
    a = {
      SIM_A_PARTNER_ID              = "PG-AGG-001"
      SIM_A_PARTNER_PUBLIC_KEY_FILE = "/keys/bank-a-partner.pub"
      SIM_A_CLIENT_KEY              = var.values["SIM_A_CLIENT_KEY"]
      SIM_A_CLIENT_SECRET           = var.values["SIM_A_CLIENT_SECRET"]
    }
    b = {
      SIM_B_CLIENT_ID     = "bank-middleware-b"
      SIM_B_CORPORATE_ID  = "CORPAGG01"
      SIM_B_CLIENT_SECRET = var.values["SIM_B_CLIENT_SECRET"]
      SIM_B_API_KEY       = var.values["SIM_B_API_KEY"]
      SIM_B_API_SECRET    = var.values["SIM_B_API_SECRET"]
    }
    c = merge({
      SIM_C_API_KEY    = var.values["SIM_C_API_KEY"]
      SIM_C_AAA_SECRET = var.values["SIM_C_AAA_SECRET"]
    }, var.sim_c_timings)
    d = {
      SIM_D_FUNDING_ACCT = "8800112233"
      SIM_D_CLIENT_KEY   = var.values["SIM_D_CLIENT_KEY"]
      SIM_D_SECRET       = var.values["SIM_D_SECRET"]
    }
  }
}

# Bank A's partner public key, from the generated keys Secret: only that
# entry is read (kubectl jsonpath), so the private keys never reach the host
# or Terraform's state.
resource "terraform_data" "bank_a_key" {
  triggers_replace = [var.keys_secret_name, var.keys_namespace]
  input            = var.keys_dir

  provisioner "local-exec" {
    interpreter = ["/bin/sh", "-c"]
    environment = {
      KUBECONFIG = var.kubeconfig_path
    }
    command = <<-SH
      set -e
      mkdir -p '${var.keys_dir}'
      kubectl --context ${var.context} -n ${var.keys_namespace} get secret ${var.keys_secret_name} \
        -o jsonpath='{.data.bank-a-partner\.pub}' | base64 -d > '${var.keys_dir}/bank-a-partner.pub'
      grep -q 'PUBLIC KEY' '${var.keys_dir}/bank-a-partner.pub'
    SH
  }

  provisioner "local-exec" {
    when        = destroy
    interpreter = ["/bin/sh", "-c"]
    command     = "rm -f '${self.input}/bank-a-partner.pub'"
  }
}

resource "docker_image" "bank_simulator" {
  name         = var.image
  keep_locally = true
}

resource "docker_container" "bank" {
  for_each = local.banks

  name    = "${var.cluster_name}-bank-sim-${each.key}"
  image   = docker_image.bank_simulator.image_id
  restart = "unless-stopped"

  env = [for k, v in merge({
    SERVICE_NAME  = "bank-simulator-${each.key}"
    SIM_BANK      = each.key
    SIM_HTTP_ADDR = ":8090"
    LOG_LEVEL     = "info"
  }, each.value) : "${k}=${v}"]

  networks_advanced {
    name         = var.network.name
    ipv4_address = local.ip[each.key]
  }

  dynamic "ports" {
    for_each = length(var.host_ports) == 0 ? [] : [var.host_ports[index(["a", "b", "c", "d"], each.key)]]
    content {
      internal = 8090
      external = ports.value
      ip       = "127.0.0.1"
    }
  }

  dynamic "volumes" {
    for_each = each.key == "a" ? [1] : []
    content {
      host_path      = var.keys_dir
      container_path = "/keys"
      read_only      = true
    }
  }

  labels {
    label = "io.x-k8s.kind.cluster"
    value = var.cluster_name
  }
  labels {
    label = "app.kubernetes.io/name"
    value = "bank-sim-${each.key}"
  }

  depends_on = [terraform_data.bank_a_key]
}
