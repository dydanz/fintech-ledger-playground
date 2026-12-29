# The GCP network of a cloud environment (TRD §6.2, §11.1 layer 1): one VPC,
# one subnet for the nodes with a pod range per zone, Cloud NAT, firewall
# rules between the zones, and the private range Cloud SQL lives in.
#
# A pod range per zone, not one for the cluster: a pod's address is an alias
# IP of its node, and a firewall rule's source tag matches only the node's
# primary address, so "from the dmz zone" can only be written as a source
# range. Each GKE node pool takes its zone's range (module gke-cluster).
#
# These rules are the coarse layer under the NetworkPolicies (TRD §11.3),
# which name the exact flows: they hold when a policy is missing or wrong.
# GKE adds its own rules at priority 1000 (pods and nodes of the cluster may
# reach each other); the denies here are at 900, the exceptions at 800.

locals {
  pod_ranges = { for z, cidr in var.pod_cidrs : z => { name = "${var.name}-pods-${z}", cidr = cidr } }

  # The node pools' network tags, one per zone.
  node_tags = { for z in ["dmz", "app", "data"] : z => "${var.name}-zone-${z}" }
}

resource "google_compute_network" "this" {
  name                    = var.name
  auto_create_subnetworks = false
  routing_mode            = "REGIONAL"
}

resource "google_compute_subnetwork" "nodes" {
  name                     = "${var.name}-nodes"
  region                   = var.region
  network                  = google_compute_network.this.id
  ip_cidr_range            = var.node_cidr
  private_ip_google_access = true # nodes and pods reach Google's APIs without NAT

  dynamic "secondary_ip_range" {
    for_each = local.pod_ranges
    content {
      range_name    = secondary_ip_range.value.name
      ip_cidr_range = secondary_ip_range.value.cidr
    }
  }
  secondary_ip_range {
    range_name    = "${var.name}-services"
    ip_cidr_range = var.service_cidr
  }

  log_config {
    aggregation_interval = "INTERVAL_10_MIN"
    flow_sampling        = 0.1
    metadata             = "EXCLUDE_ALL_METADATA"
  }
}

# --- The way out --------------------------------------------------------------
# No node has a public address. The nodes (image pulls), the dmz pods (the
# egress gateway's calls to the banks) and the app pods (Flux, Kyverno's
# signature checks) go out through Cloud NAT. The data pods' range is not in
# the list: the data zone has no way to the internet (TRD §11.2 "No egress"),
# whatever its NetworkPolicies say. This works because the cluster turns
# GKE's own SNAT off (gke-cluster, disable_default_snat): otherwise a data
# pod would leave as its node, which is in the list.

resource "google_compute_router" "this" {
  name    = var.name
  region  = var.region
  network = google_compute_network.this.id
}

resource "google_compute_router_nat" "this" {
  name                               = var.name
  router                             = google_compute_router.this.name
  region                             = var.region
  nat_ip_allocate_option             = "AUTO_ONLY"
  source_subnetwork_ip_ranges_to_nat = "LIST_OF_SUBNETWORKS"

  subnetwork {
    name                     = google_compute_subnetwork.nodes.id
    source_ip_ranges_to_nat  = ["PRIMARY_IP_RANGE", "LIST_OF_SECONDARY_IP_RANGES"]
    secondary_ip_range_names = [for z in var.nat_pod_zones : local.pod_ranges[z].name]
  }

  log_config {
    enable = true
    filter = "ERRORS_ONLY"
  }
}

# --- Between the zones ----------------------------------------------------------

resource "google_compute_firewall" "app_from_other_zones" {
  name          = "${var.name}-app-from-other-zones"
  description   = "What dmz and data pods need on the app nodes: DNS, Loki (Alloy), Istio's HBONE and istiod."
  network       = google_compute_network.this.id
  direction     = "INGRESS"
  priority      = 800
  source_ranges = [var.pod_cidrs.dmz, var.pod_cidrs.data]
  target_tags   = [local.node_tags.app]

  allow {
    protocol = "tcp"
    ports    = [for p in var.app_zone_ports : tostring(p)]
  }
  allow {
    protocol = "udp"
    ports    = ["53"]
  }
}

resource "google_compute_firewall" "zone_deny" {
  for_each = {
    dmz  = ["data"]        # the data zone starts no connection to the dmz
    app  = ["dmz", "data"] # but for app_from_other_zones above
    data = ["dmz"]         # the dmz never reaches the data zone
  }

  name          = "${var.name}-${each.key}-deny"
  description   = "Pods of ${join(" and ", each.value)} may not reach the ${each.key} nodes."
  network       = google_compute_network.this.id
  direction     = "INGRESS"
  priority      = 900
  source_ranges = [for z in each.value : var.pod_cidrs[z]]
  target_tags   = [local.node_tags[each.key]]

  deny {
    protocol = "all"
  }
  log_config {
    metadata = "INCLUDE_ALL_METADATA"
  }
}

resource "google_compute_firewall" "no_postgres_outside_app" {
  name               = "${var.name}-no-postgres-outside-app"
  description        = "Cloud SQL is for the app zone's services: nothing on the dmz or data nodes reaches its range."
  network            = google_compute_network.this.id
  direction          = "EGRESS"
  priority           = 900
  destination_ranges = [var.private_services_cidr]
  target_tags        = [local.node_tags.dmz, local.node_tags.data]

  deny {
    protocol = "all"
  }
  log_config {
    metadata = "INCLUDE_ALL_METADATA"
  }
}

# --- Private services access: where Cloud SQL's private address comes from --------

resource "google_compute_global_address" "private_services" {
  name          = "${var.name}-private-services"
  purpose       = "VPC_PEERING"
  address_type  = "INTERNAL"
  network       = google_compute_network.this.id
  address       = split("/", var.private_services_cidr)[0]
  prefix_length = tonumber(split("/", var.private_services_cidr)[1])
}

resource "google_service_networking_connection" "private_services" {
  network                 = google_compute_network.this.id
  service                 = "servicenetworking.googleapis.com"
  reserved_peering_ranges = [google_compute_global_address.private_services.name]
}
