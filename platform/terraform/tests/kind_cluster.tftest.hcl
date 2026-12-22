# Plan task K2.2: the kind-cluster module's plan, with mock providers (no
# Docker, no cluster). The real apply and destroy is
# scripts/tf/kind-cluster-it.sh, run by terraform.yml's kind-cluster job.

mock_provider "kind" {}
mock_provider "docker" {}
mock_provider "local" {}

variables {
  kubeconfig_path = "/work/.local/kubeconfig"
  work_dir        = "/work/.local/kind"
}

run "four_nodes_one_per_zone" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }

  assert {
    condition     = length(kind_cluster.this.kind_config[0].node) == 4
    error_message = "the cluster must have four nodes: a control plane and one worker per zone (TRD §5.2)"
  }
  assert {
    condition     = length([for n in kind_cluster.this.kind_config[0].node : n if n.role == "control-plane"]) == 1
    error_message = "exactly one control-plane node"
  }
  assert {
    condition     = sort([for n in kind_cluster.this.kind_config[0].node : n.labels["zone"] if n.role == "worker"]) == tolist(["app", "data", "dmz"])
    error_message = "one worker per zone: dmz, app, data"
  }
}

run "dmz_and_data_tainted" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }

  assert {
    condition = alltrue([
      for n in kind_cluster.this.kind_config[0].node :
      try(length(n.kubeadm_config_patches), 0) == 1 && yamldecode(n.kubeadm_config_patches[0]).nodeRegistration.taints == [
        { key = "zone", value = n.labels["zone"], effect = "NoSchedule" }
      ]
      if n.role == "worker" && contains(["dmz", "data"], n.labels["zone"])
    ])
    error_message = "the dmz and data workers must carry the taint zone=<zone>:NoSchedule"
  }
  assert {
    condition = alltrue([
      for n in kind_cluster.this.kind_config[0].node : try(length(n.kubeadm_config_patches), 0) == 0
      if n.role == "control-plane" || try(n.labels["zone"], "") == "app"
    ])
    error_message = "the app worker and the control plane must not be tainted by the module"
  }
}

run "registry_on_loopback_only" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }

  assert {
    condition     = length(docker_container.registry.ports) == 1 && docker_container.registry.ports[0].ip == "127.0.0.1"
    error_message = "the registry's published port must bind 127.0.0.1 only (TRD §5.3)"
  }
  assert {
    condition     = docker_container.registry.ports[0].external == 5001 && docker_container.registry.ports[0].internal == 5000
    error_message = "the registry listens on 127.0.0.1:5001"
  }
  assert {
    condition     = !coalesce(docker_container.registry.publish_all_ports, false)
    error_message = "the registry must not publish every port"
  }
  assert {
    condition     = local_file.registry_hosts.content == "[host.\"http://ledger-registry:5000\"]\n"
    error_message = "nodes must pull localhost:5001 from the registry container on the kind network"
  }
  assert {
    condition = alltrue([
      for n in kind_cluster.this.kind_config[0].node :
      anytrue([for m in n.extra_mounts : m.container_path == "/etc/containerd/certs.d" && m.read_only])
    ])
    error_message = "every node mounts the registry's hosts.toml (read-only)"
  }
}

run "data_ports_on_the_data_node_loopback_only" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }
  variables {
    data_ports = [{ host_port = 15432, node_port = 30432 }, { host_port = 16379, node_port = 30379 }]
  }

  assert {
    condition = alltrue([
      for n in kind_cluster.this.kind_config[0].node :
      length(try(n.extra_port_mappings, [])) == (try(n.labels["zone"], "") == "data" ? 2 : 0)
    ])
    error_message = "data_ports map onto the data node only"
  }
  assert {
    condition = alltrue(flatten([
      for n in kind_cluster.this.kind_config[0].node : [
        for p in try(n.extra_port_mappings, []) : p.listen_address == "127.0.0.1"
      ]
    ]))
    error_message = "data_ports bind 127.0.0.1 only"
  }
}

run "refuses_a_data_port_outside_the_nodeport_range" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }
  variables {
    data_ports = [{ host_port = 15432, node_port = 5432 }]
  }
  expect_failures = [var.data_ports]
}

run "lb_exclusion_on_app_and_data" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }

  assert {
    condition = alltrue([
      for n in kind_cluster.this.kind_config[0].node :
      contains(keys(n.labels), "node.kubernetes.io/exclude-from-external-load-balancers")
      if n.role == "worker" && contains(["app", "data"], n.labels["zone"])
    ])
    error_message = "the app and data nodes must be excluded from external load balancers (TRD §5.4)"
  }
  assert {
    condition = alltrue([
      for n in kind_cluster.this.kind_config[0].node :
      !contains(keys(n.labels), "node.kubernetes.io/exclude-from-external-load-balancers")
      if n.role == "worker" && n.labels["zone"] == "dmz"
    ])
    error_message = "the dmz node must stay a load-balancer target"
  }
}

run "cloud_provider_kind_on_the_kind_network" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }

  assert {
    condition     = docker_container.cloud_provider_kind.command == tolist(["--enable-lb-port-mapping"])
    error_message = "cloud-provider-kind must map load-balancer ports to localhost (macOS)"
  }
  assert {
    condition     = toset([for n in docker_container.cloud_provider_kind.networks_advanced : n.name]) == toset(["kind"])
    error_message = "cloud-provider-kind runs on the kind network"
  }
}

run "refuses_the_default_kubeconfig" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }
  variables {
    kubeconfig_path = "/Users/someone/.kube/config"
  }
  expect_failures = [var.kubeconfig_path]
}

run "node_image_pinned_by_digest" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }
  variables {
    node_image = "kindest/node:v1.37.0"
  }
  expect_failures = [var.node_image]
}

# K5.6: envs/local passes null unless NODE_IMAGE is set; null is the default.
run "node_image_null_is_the_default" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }
  variables {
    node_image = null
  }

  assert {
    condition     = kind_cluster.this.node_image == "kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5"
    error_message = "node_image = null must give the module's default"
  }
}

# K5.6: the upgrade drill's older node image (kind v0.33.0's v1.36 build).
run "node_image_set" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }
  variables {
    node_image = "kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed"
  }

  assert {
    condition     = kind_cluster.this.node_image == "kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed"
    error_message = "the node image given is the one used"
  }
}

# K5.3: the partner network, only the dmz node on it.
run "partner_network_dmz_only" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }

  assert {
    condition     = docker_network.partners[0].name == "partners" && one(docker_network.partners[0].ipam_config).subnet == "172.29.0.0/24"
    error_message = "the partner network is partners, 172.29.0.0/24 (TRD §11.5)"
  }
  assert {
    condition     = strcontains(terraform_data.partners_dmz[0].input, "partners")
    error_message = "the dmz node is connected to the partner network"
  }
  assert {
    condition     = output.partner_network.dmz_ip == "172.29.0.2" && output.partner_network.cidr == "172.29.0.0/24"
    error_message = "the dmz node's partner address is passed on (bank C's callbacks, the NetworkPolicies)"
  }
}

run "no_partner_network" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }
  variables {
    partner_network = null
  }

  assert {
    condition     = length(docker_network.partners) == 0 && length(terraform_data.partners_dmz) == 0 && output.partner_network == null
    error_message = "partner_network = null: no network, nothing connected"
  }
}

run "refuses_a_dmz_address_outside_the_partner_network" {
  command = plan
  module {
    source = "./modules/kind-cluster"
  }
  variables {
    partner_network = { name = "partners", cidr = "172.29.0.0/24", dmz_ip = "172.30.0.2" }
  }
  expect_failures = [var.partner_network]
}
