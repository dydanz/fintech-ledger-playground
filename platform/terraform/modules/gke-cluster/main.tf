# A GKE cluster with kind's shape (TRD §6.2, §11.1): Standard, zonal (Q11),
# private nodes, one node pool per zone with the zone's label, taint and
# network tag, Dataplane V2 for the NetworkPolicies, Workload Identity.
#
# Written with the provider's own resources rather than
# terraform-google-modules/kubernetes-engine, which the TRD named: a test can
# read a wrapped module's outputs only, and that module outputs neither the
# nodes' privacy nor the pools' taints and tags, so TRD §6.4's assertions
# could not be made. What we use of it is these three resources.

data "google_project" "this" {
  project_id = var.project_id
}

locals {
  # As kind-cluster's: dmz and data tainted; app takes whatever tolerates
  # neither (the controllers, kube-dns).
  tainted = toset(["dmz", "data"])
}

# The nodes' identity: only what a node needs (write logs and metrics), not
# the Compute Engine default account, which is an editor of the project.
resource "google_service_account" "nodes" {
  account_id   = "${var.name}-nodes"
  display_name = "GKE nodes of ${var.name}"
}

resource "google_project_iam_member" "nodes" {
  project = var.project_id
  role    = "roles/container.defaultNodeServiceAccount"
  member  = "serviceAccount:${google_service_account.nodes.email}"
}

resource "google_container_cluster" "this" {
  name     = var.name
  location = var.location

  # No default pool (GKE 1.36.4 and later make the cluster without one):
  # every node belongs to a zone below.
  min_master_version  = var.kubernetes_version
  deletion_protection = var.deletion_protection

  release_channel {
    channel = "REGULAR"
  }

  network         = var.network_id
  subnetwork      = var.subnetwork_id
  networking_mode = "VPC_NATIVE"
  ip_allocation_policy {
    cluster_secondary_range_name  = var.pod_range_names.app
    services_secondary_range_name = var.service_range_name
  }

  # A pod leaves with its own address, so Cloud NAT and the firewall see its
  # zone (network-gcp: the data zone's range has no NAT).
  default_snat_status {
    disabled = true
  }

  private_cluster_config {
    enable_private_nodes    = true
    enable_private_endpoint = var.private_endpoint_only
  }

  # The API answers these ranges only: not the internet, and not every
  # Google Cloud customer's addresses either. With no range, only the VPC.
  master_authorized_networks_config {
    gcp_public_cidrs_access_enabled = false
    dynamic "cidr_blocks" {
      for_each = var.api_authorized_cidrs
      content {
        display_name = cidr_blocks.key
        cidr_block   = cidr_blocks.value
      }
    }
  }

  # NetworkPolicies are enforced by Dataplane V2 (Cilium), always on.
  datapath_provider = "ADVANCED_DATAPATH"

  workload_identity_config {
    workload_pool = "${var.project_id}.svc.id.goog"
  }

  # Gateway API's CRDs (cloud-provider-kind installs them on kind). The
  # Gateways are Istio's, not GKE's (plan K5.1).
  gateway_api_config {
    channel = "CHANNEL_STANDARD"
  }

  # A certificate or password for the API would outlive any IAM change.
  enable_legacy_abac = false
  master_auth {
    client_certificate_config {
      issue_client_certificate = false
    }
  }

  # The stack brings its own Prometheus (TRD §14).
  monitoring_config {
    enable_components = ["SYSTEM_COMPONENTS"]
    managed_prometheus {
      enabled = false
    }
  }
  logging_config {
    enable_components = ["SYSTEM_COMPONENTS"]
  }

  resource_labels = var.labels
}

resource "google_container_node_pool" "zone" {
  for_each = var.zones

  name       = each.key
  cluster    = google_container_cluster.this.id
  node_count = each.value.nodes

  network_config {
    enable_private_nodes = true
    create_pod_range     = false
    pod_range            = var.pod_range_names[each.key]
  }

  management {
    auto_repair  = true
    auto_upgrade = true
  }

  node_config {
    machine_type    = each.value.machine_type
    disk_size_gb    = each.value.disk_gb
    disk_type       = "pd-balanced"
    image_type      = "COS_CONTAINERD"
    spot            = var.spot
    service_account = google_service_account.nodes.email
    oauth_scopes    = ["https://www.googleapis.com/auth/cloud-platform"] # IAM decides, not scopes

    labels = { zone = each.key }
    tags   = [var.node_tags[each.key]]

    dynamic "taint" {
      for_each = contains(local.tainted, each.key) ? [each.key] : []
      content {
        key    = "zone"
        value  = taint.value
        effect = "NO_SCHEDULE"
      }
    }

    metadata = {
      disable-legacy-endpoints = "true"
    }
    # Pods see Workload Identity's metadata server, never the node's own
    # credentials.
    workload_metadata_config {
      mode = "GKE_METADATA"
    }
    shielded_instance_config {
      enable_secure_boot          = true
      enable_integrity_monitoring = true
    }
    kubelet_config {
      insecure_kubelet_readonly_port_enabled = "FALSE"
    }
  }

  depends_on = [google_project_iam_member.nodes]
}
