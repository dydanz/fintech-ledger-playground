# Plan task K6.1: the gke-cluster module's plan, with a mock provider (no
# Google account): TRD §6.4's assertions for a cluster.

mock_provider "google" {
  mock_data "google_project" {
    defaults = {
      number = "123456789012"
    }
  }
}

variables {
  project_id         = "ledger-test-project"
  name               = "ledger-test"
  location           = "asia-southeast2-a"
  network_id         = "projects/ledger-test-project/global/networks/ledger-test"
  subnetwork_id      = "projects/ledger-test-project/regions/asia-southeast2/subnetworks/ledger-test-nodes"
  pod_range_names    = { dmz = "pods-dmz", app = "pods-app", data = "pods-data" }
  service_range_name = "services"
  node_tags          = { dmz = "zone-dmz", app = "zone-app", data = "zone-data" }
}

run "no_public_ips" {
  command = plan
  module {
    source = "./modules/gke-cluster"
  }

  assert {
    condition     = google_container_cluster.this.private_cluster_config[0].enable_private_nodes == true
    error_message = "nodes have private addresses only"
  }
  assert {
    condition     = alltrue([for p in google_container_node_pool.zone : p.network_config[0].enable_private_nodes])
    error_message = "every pool's nodes have private addresses only (a pool can override its cluster)"
  }
}

run "api_not_open_to_world" {
  command = plan
  module {
    source = "./modules/gke-cluster"
  }
  variables {
    api_authorized_cidrs = { laptop = "203.0.113.7/32" }
  }

  assert {
    condition     = length(google_container_cluster.this.master_authorized_networks_config) == 1 && google_container_cluster.this.master_authorized_networks_config[0].gcp_public_cidrs_access_enabled == false
    error_message = "the API takes authorized networks only, and Google Cloud's public addresses aren't among them"
  }
  assert {
    condition     = [for b in google_container_cluster.this.master_authorized_networks_config[0].cidr_blocks : b.cidr_block] == ["203.0.113.7/32"]
    error_message = "the API answers the given ranges and no others"
  }
}

run "api_closed_by_default" {
  command = plan
  module {
    source = "./modules/gke-cluster"
  }

  # Without the block the public endpoint would answer everyone.
  assert {
    condition     = length(google_container_cluster.this.master_authorized_networks_config) == 1 && length(google_container_cluster.this.master_authorized_networks_config[0].cidr_blocks) == 0
    error_message = "with no range given, nobody outside the VPC reaches the API"
  }
}

run "api_open_to_world_refused" {
  command = plan
  module {
    source = "./modules/gke-cluster"
  }
  variables {
    api_authorized_cidrs = { everyone = "0.0.0.0/0" }
  }
  expect_failures = [var.api_authorized_cidrs]
}

run "workload_identity_on" {
  command = plan
  module {
    source = "./modules/gke-cluster"
  }

  assert {
    condition     = google_container_cluster.this.workload_identity_config[0].workload_pool == "ledger-test-project.svc.id.goog"
    error_message = "Workload Identity is on, in the project's own pool"
  }
  assert {
    condition     = alltrue([for p in google_container_node_pool.zone : p.node_config[0].workload_metadata_config[0].mode == "GKE_METADATA"])
    error_message = "pods can't read the node's credentials from the metadata server"
  }
  assert {
    condition     = output.workload_principal_prefix == "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/ledger-test-project.svc.id.goog/subject"
    error_message = "grants name the Kubernetes ServiceAccount itself"
  }
}

run "deletion_protection_on" {
  command = plan
  module {
    source = "./modules/gke-cluster"
  }

  assert {
    condition     = google_container_cluster.this.deletion_protection == true
    error_message = "Terraform refuses to delete the cluster unless told otherwise"
  }
}

run "zone_pools_tainted_and_tagged" {
  command = plan
  module {
    source = "./modules/gke-cluster"
  }

  assert {
    condition     = toset(keys(google_container_node_pool.zone)) == toset(["dmz", "app", "data"])
    error_message = "one node pool per zone"
  }
  assert {
    condition     = { for z, p in google_container_node_pool.zone : z => [for t in p.node_config[0].taint : "${t.key}=${t.value}:${t.effect}"] } == { dmz = ["zone=dmz:NO_SCHEDULE"], app = [], data = ["zone=data:NO_SCHEDULE"] }
    error_message = "dmz and data are tainted, app is not, as on kind (modules/kind-cluster)"
  }
  assert {
    condition     = alltrue([for z, p in google_container_node_pool.zone : p.node_config[0].labels["zone"] == z])
    error_message = "the label the manifests select nodes by"
  }
  assert {
    condition     = { for z, p in google_container_node_pool.zone : z => p.node_config[0].tags } == { dmz = tolist(["zone-dmz"]), app = tolist(["zone-app"]), data = tolist(["zone-data"]) }
    error_message = "each pool carries its zone's network tag, the firewall rules' target"
  }
  assert {
    condition     = { for z, p in google_container_node_pool.zone : z => p.network_config[0].pod_range } == { dmz = "pods-dmz", app = "pods-app", data = "pods-data" }
    error_message = "each pool's pods have their zone's range, the firewall rules' source"
  }
  assert {
    condition     = google_container_cluster.this.default_snat_status[0].disabled == true
    error_message = "with GKE's SNAT on, a data pod would leave through NAT as its node"
  }
  assert {
    condition     = google_container_cluster.this.datapath_provider == "ADVANCED_DATAPATH"
    error_message = "Dataplane V2 enforces the NetworkPolicies"
  }
}

run "nodes_least_privilege" {
  command = plan
  module {
    source = "./modules/gke-cluster"
  }

  assert {
    condition     = google_project_iam_member.nodes.role == "roles/container.defaultNodeServiceAccount"
    error_message = "the nodes' own service account has the node role only"
  }
  assert {
    condition     = alltrue([for p in google_container_node_pool.zone : p.node_config[0].shielded_instance_config[0].enable_secure_boot && p.node_config[0].kubelet_config[0].insecure_kubelet_readonly_port_enabled == "FALSE"])
    error_message = "secure boot, and no unauthenticated kubelet port"
  }
}

run "regional_cluster_refused" {
  command = plan
  module {
    source = "./modules/gke-cluster"
  }
  variables {
    location = "asia-southeast2"
  }
  expect_failures = [var.location]
}
