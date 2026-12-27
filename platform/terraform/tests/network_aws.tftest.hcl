# Plan task K6.2: the network-aws module's plan, with a mock provider (no AWS
# account): the zones' coarse isolation (TRD §11.1 layer 1).

mock_provider "aws" {}

variables {
  name               = "ledger-test"
  region             = "ap-southeast-3"
  availability_zones = ["ap-southeast-3a", "ap-southeast-3b"]
}

run "a_subnet_per_zone" {
  command = plan
  module {
    source = "./modules/network-aws"
  }

  assert {
    condition = { for k, s in aws_subnet.zone : k => s.cidr_block } == {
      app-ap-southeast-3a  = "10.40.0.0/20"
      dmz-ap-southeast-3a  = "10.40.32.0/22"
      data-ap-southeast-3a = "10.40.48.0/22"
    }
    error_message = "one private subnet per zone, app's the largest, in the first availability zone"
  }
  assert {
    condition = (
      toset([for s in aws_subnet.public : s.cidr_block]) == toset(["10.40.64.0/24", "10.40.65.0/24"]) &&
      toset([for s in aws_subnet.intra : s.cidr_block]) == toset(["10.40.68.0/24", "10.40.69.0/24"])
    )
    error_message = "public and intra subnets in both availability zones, overlapping nothing"
  }
  assert {
    condition     = alltrue([for s in concat(values(aws_subnet.zone), values(aws_subnet.public), values(aws_subnet.intra)) : s.map_public_ip_on_launch == false])
    error_message = "no subnet gives an instance a public address"
  }
}

run "nodes_in_two_availability_zones" {
  command = plan
  module {
    source = "./modules/network-aws"
  }
  variables {
    node_availability_zones = 2
  }

  assert {
    condition = (
      length(aws_subnet.zone) == 6 &&
      length(distinct([for s in concat(values(aws_subnet.zone), values(aws_subnet.public), values(aws_subnet.intra)) : s.cidr_block])) == 10
    )
    error_message = "every zone in both, each subnet with its own addresses"
  }
}

run "who_has_a_way_out" {
  command = apply # against the mock provider, for the ids: nothing is created
  module {
    source = "./modules/network-aws"
  }

  assert {
    condition = (
      aws_route.public.gateway_id == aws_internet_gateway.this.id &&
      aws_route.public.route_table_id == aws_route_table.this["public"].id &&
      toset([for a in aws_route_table_association.public : a.subnet_id]) == toset([for s in aws_subnet.public : s.id]) &&
      alltrue([for a in aws_route_table_association.public : a.route_table_id == aws_route_table.this["public"].id])
    )
    error_message = "only the public subnets are routed to the internet gateway"
  }
  assert {
    condition = (
      aws_route.nodes.nat_gateway_id == aws_nat_gateway.this.id &&
      aws_route.nodes.gateway_id == null &&
      toset([for a in aws_route_table_association.zone : a.subnet_id]) == toset([for s in aws_subnet.zone : s.id]) &&
      alltrue([for a in aws_route_table_association.zone : a.route_table_id == aws_route_table.this["nodes"].id])
    )
    error_message = "the nodes leave through the NAT gateway, and nothing comes in"
  }
  assert {
    condition = (
      toset([for a in aws_route_table_association.intra : a.subnet_id]) == toset([for s in aws_subnet.intra : s.id]) &&
      alltrue([for a in aws_route_table_association.intra : a.route_table_id == aws_route_table.this["intra"].id]) &&
      !contains([aws_route.public.route_table_id, aws_route.nodes.route_table_id], aws_route_table.this["intra"].id)
    )
    error_message = "the control plane's and RDS' subnets have no route out"
  }
  assert {
    condition     = toset(output.intra_subnet_ids) == toset([for s in aws_subnet.intra : s.id]) && length(output.node_subnet_ids["data"]) == 1
    error_message = "the outputs name these subnets"
  }
}

run "zones_deny_by_default" {
  command = apply # against the mock provider, for the ids: nothing is created
  module {
    source = "./modules/network-aws"
  }

  assert {
    condition = toset([for r in aws_vpc_security_group_ingress_rule.zone :
      join(" ", [
        one([for z, g in aws_security_group.zone : z if g.id == r.security_group_id]), "<-",
        one([for z, g in aws_security_group.zone : z if g.id == r.referenced_security_group_id]),
        r.ip_protocol == "-1" ? "all" : "${r.ip_protocol}/${r.from_port}-${r.to_port}",
      ])]) == toset([
      "dmz <- dmz all", "app <- app all", "data <- data all",
      "dmz <- app all", "data <- app all",
      "app <- dmz tcp/53-53", "app <- dmz udp/53-53", "app <- dmz tcp/3100-3100", "app <- dmz tcp/15008-15008", "app <- dmz tcp/15012-15012",
      "app <- data tcp/53-53", "app <- data udp/53-53", "app <- data tcp/3100-3100", "app <- data tcp/15008-15008", "app <- data tcp/15012-15012",
    ])
    error_message = "a security group lets in what is named and no more: dmz and data never reach each other, and reach app on its shared services' ports only"
  }
  assert {
    condition     = alltrue([for r in aws_vpc_security_group_ingress_rule.zone : r.cidr_ipv4 == null && r.cidr_ipv6 == null])
    error_message = "no zone opens to an address range"
  }
}

run "only_https_leaves_the_vpc" {
  command = plan
  module {
    source = "./modules/network-aws"
  }

  assert {
    condition = toset([for r in aws_vpc_security_group_egress_rule.zone : "${r.cidr_ipv4} ${r.ip_protocol} ${coalesce(r.from_port, 0)}"]) == toset([
      "10.40.0.0/16 -1 0", "0.0.0.0/0 tcp 443",
    ])
    error_message = "beyond the VPC a zone speaks HTTPS, nothing else"
  }
  assert {
    condition     = length(aws_default_security_group.this.ingress) == 0 && length(aws_default_security_group.this.egress) == 0
    error_message = "the VPC's default security group lets nothing through"
  }
}

run "one_availability_zone_refused" {
  command = plan
  module {
    source = "./modules/network-aws"
  }
  variables {
    availability_zones = ["ap-southeast-3a", "ap-southeast-3a"]
  }
  expect_failures = [var.availability_zones]
}
