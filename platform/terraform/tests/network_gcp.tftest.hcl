# Plan task K6.1: the network-gcp module's plan, with a mock provider (no
# Google account). What the mock can't show (that Google accepts it, that a
# packet is dropped) is for the first cloud day (TRD §6.5).

mock_provider "google" {}

variables {
  name   = "ledger-test"
  region = "asia-southeast2"
}

run "nodes_subnet_has_a_pod_range_per_zone" {
  command = plan
  module {
    source = "./modules/network-gcp"
  }

  assert {
    condition     = google_compute_network.this.auto_create_subnetworks == false
    error_message = "no automatic subnets in every region"
  }
  assert {
    condition     = google_compute_subnetwork.nodes.private_ip_google_access == true
    error_message = "nodes without a public address reach Google's APIs through private access"
  }
  assert {
    condition = { for r in google_compute_subnetwork.nodes.secondary_ip_range : r.range_name => r.ip_cidr_range } == {
      ledger-test-pods-dmz  = "10.20.0.0/20"
      ledger-test-pods-app  = "10.20.16.0/20"
      ledger-test-pods-data = "10.20.32.0/20"
      ledger-test-services  = "10.20.48.0/20"
    }
    error_message = "one pod range per zone (a firewall rule can tell zones apart by range only), and one for Services"
  }
  assert {
    condition     = output.pod_range_names == { dmz = "ledger-test-pods-dmz", app = "ledger-test-pods-app", data = "ledger-test-pods-data" }
    error_message = "gke-cluster gets each zone's range by name"
  }
}

run "data_zone_has_no_way_out" {
  command = plan
  module {
    source = "./modules/network-gcp"
  }

  assert {
    condition     = google_compute_router_nat.this.source_subnetwork_ip_ranges_to_nat == "LIST_OF_SUBNETWORKS"
    error_message = "NAT serves the listed ranges only"
  }
  assert {
    condition     = one(google_compute_router_nat.this.subnetwork).source_ip_ranges_to_nat == toset(["PRIMARY_IP_RANGE", "LIST_OF_SECONDARY_IP_RANGES"])
    error_message = "the nodes, and pod ranges by name: never ALL_IP_RANGES, which has the data pods in it"
  }
  assert {
    condition     = one(google_compute_router_nat.this.subnetwork).secondary_ip_range_names == toset(["ledger-test-pods-dmz", "ledger-test-pods-app"])
    error_message = "the data pods have no NAT, so no way to the internet (TRD §11.2)"
  }
}

run "data_zone_refused_as_nat_zone" {
  command = plan
  module {
    source = "./modules/network-gcp"
  }
  variables {
    nat_pod_zones = ["dmz", "app", "data"]
  }
  expect_failures = [var.nat_pod_zones]
}

run "zones_apart" {
  command = plan
  module {
    source = "./modules/network-gcp"
  }

  assert {
    condition = { for z, r in google_compute_firewall.zone_deny : z => {
      from = r.source_ranges, to = r.target_tags, direction = r.direction, protocols = [for d in r.deny : d.protocol]
      } } == {
      dmz  = { from = toset(["10.20.32.0/20"]), to = toset(["ledger-test-zone-dmz"]), direction = "INGRESS", protocols = ["all"] }
      app  = { from = toset(["10.20.0.0/20", "10.20.32.0/20"]), to = toset(["ledger-test-zone-app"]), direction = "INGRESS", protocols = ["all"] }
      data = { from = toset(["10.20.0.0/20"]), to = toset(["ledger-test-zone-data"]), direction = "INGRESS", protocols = ["all"] }
    }
    error_message = "dmz pods can't reach the data nodes, data pods can't reach the dmz, and neither reaches app but for the listed ports"
  }
  assert {
    # GKE allows pod to pod on every port at priority 1000.
    condition = (
      alltrue([for r in values(google_compute_firewall.zone_deny) : r.priority < 1000]) &&
      google_compute_firewall.app_from_other_zones.priority < min([for r in values(google_compute_firewall.zone_deny) : r.priority]...)
    )
    error_message = "the denies come before GKE's own allow rules, and the exceptions before the denies"
  }
  assert {
    condition = (
      google_compute_firewall.app_from_other_zones.target_tags == toset(["ledger-test-zone-app"]) &&
      { for a in google_compute_firewall.app_from_other_zones.allow : a.protocol => a.ports } == { tcp = tolist(["53", "3100", "15008", "15012"]), udp = tolist(["53"]) }
    )
    error_message = "from the other zones the app nodes take DNS, Loki, HBONE and istiod only"
  }
  assert {
    condition = (
      google_compute_firewall.no_postgres_outside_app.direction == "EGRESS" &&
      google_compute_firewall.no_postgres_outside_app.priority < 1000 &&
      google_compute_firewall.no_postgres_outside_app.destination_ranges == toset(["10.30.0.0/20"]) &&
      google_compute_firewall.no_postgres_outside_app.target_tags == toset(["ledger-test-zone-dmz", "ledger-test-zone-data"])
    )
    error_message = "Cloud SQL's range is out of reach of the dmz and data nodes"
  }
}

run "nothing_open_to_the_world" {
  command = plan
  module {
    source = "./modules/network-gcp"
  }

  # Google Cloud refuses inbound traffic by default; GKE opens a load
  # balancer's address when a Gateway asks for one. This module opens nothing.
  assert {
    condition = alltrue([for r in concat([google_compute_firewall.app_from_other_zones], values(google_compute_firewall.zone_deny)) :
    !contains(r.source_ranges, "0.0.0.0/0") && !contains(r.source_ranges, "::/0")])
    error_message = "no firewall rule takes traffic from the internet"
  }
}
