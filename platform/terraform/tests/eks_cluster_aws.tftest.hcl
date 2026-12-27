# Plan task K6.2: the eks-cluster module's plan, with a mock provider (no AWS
# account): kind's shape on EKS (TRD §11.2), and TRD §6.4's assertions.

mock_provider "aws" {
  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::123456789012:role/mock" }
  }
  mock_resource "aws_iam_policy" {
    defaults = { arn = "arn:aws:iam::123456789012:policy/mock" }
  }
  mock_resource "aws_launch_template" {
    defaults = { id = "lt-0123456789abcdef0", latest_version = 1 }
  }
  mock_resource "aws_eks_cluster" {
    defaults = {
      certificate_authority = [{ data = "bW9jaw==" }]
      vpc_config            = { cluster_security_group_id = "sg-cluster" }
    }
  }
  # The load balancer controller's module writes its policies with these.
  mock_data "aws_iam_policy_document" {
    defaults = { json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}" }
  }
  mock_data "aws_partition" {
    defaults = { partition = "aws", dns_suffix = "amazonaws.com" }
  }
}

variables {
  name                     = "ledger-test"
  control_plane_subnet_ids = ["subnet-intra-a", "subnet-intra-b"]
  node_subnet_ids          = { dmz = ["subnet-dmz"], app = ["subnet-app"], data = ["subnet-data"] }
  zone_security_group_ids  = { dmz = "sg-dmz", app = "sg-app", data = "sg-data" }
  admin_principal_arns     = { dandi = "arn:aws:iam::123456789012:role/admin" }
}

run "zones_and_taints" {
  command = plan
  module {
    source = "./modules/eks-cluster"
  }

  assert {
    condition     = { for z, g in aws_eks_node_group.zone : z => g.labels["zone"] } == { dmz = "dmz", app = "app", data = "data" }
    error_message = "one node group per zone, its nodes labelled zone=<zone>"
  }
  assert {
    condition = { for z, g in aws_eks_node_group.zone : z => [for t in g.taint : "${t.key}=${t.value}:${t.effect}"] } == {
      dmz = ["zone=dmz:NO_SCHEDULE"], app = [], data = ["zone=data:NO_SCHEDULE"]
    }
    error_message = "dmz and data are tainted, app isn't, as in kind-cluster"
  }
  assert {
    condition = (
      { for z, g in aws_eks_node_group.zone : z => join(" ", g.subnet_ids) } == { dmz = "subnet-dmz", app = "subnet-app", data = "subnet-data" } &&
      { for z, t in aws_launch_template.zone : z => join(" ", t.vpc_security_group_ids) } == { dmz = "sg-dmz", app = "sg-app", data = "sg-data" }
    )
    error_message = "each zone's nodes in its own subnets, behind its own security group and no other"
  }
  assert {
    condition     = alltrue([for g in aws_eks_node_group.zone : g.capacity_type == "SPOT"])
    error_message = "spot nodes unless told otherwise (TRD §15)"
  }
}

run "no_public_ips" {
  command = plan
  module {
    source = "./modules/eks-cluster"
  }

  assert {
    condition     = alltrue([for t in aws_launch_template.zone : length(t.network_interfaces) == 0])
    error_message = "no node asks for an address of its own beside its subnet's"
  }
  assert {
    condition     = alltrue([for g in aws_eks_node_group.zone : length(g.remote_access) == 0])
    error_message = "nobody opens SSH to a node"
  }
}

run "api_not_open_to_world" {
  command = plan
  module {
    source = "./modules/eks-cluster"
  }

  assert {
    condition     = aws_eks_cluster.this.vpc_config[0].endpoint_private_access && !aws_eks_cluster.this.vpc_config[0].endpoint_public_access
    error_message = "with nobody named, the API has no public endpoint"
  }
}

run "api_open_to_named_ranges" {
  command = plan
  module {
    source = "./modules/eks-cluster"
  }
  variables {
    api_authorized_cidrs = { laptop = "203.0.113.7/32" }
  }

  assert {
    condition = (
      aws_eks_cluster.this.vpc_config[0].endpoint_public_access &&
      toset(aws_eks_cluster.this.vpc_config[0].public_access_cidrs) == toset(["203.0.113.7/32"])
    )
    error_message = "the public endpoint answers the named ranges alone"
  }
}

run "open_api_refused" {
  command = plan
  module {
    source = "./modules/eks-cluster"
  }
  variables {
    api_authorized_cidrs = { everyone = "0.0.0.0/0" }
  }
  expect_failures = [var.api_authorized_cidrs]
}

run "admins_are_named" {
  command = plan
  module {
    source = "./modules/eks-cluster"
  }

  assert {
    condition     = aws_eks_cluster.this.access_config[0].authentication_mode == "API" && !aws_eks_cluster.this.access_config[0].bootstrap_cluster_creator_admin_permissions
    error_message = "whoever creates the cluster doesn't become its admin (TRD §13.1)"
  }
  assert {
    condition     = [for a in aws_eks_access_policy_association.admin : "${a.principal_arn} ${a.policy_arn}"] == ["arn:aws:iam::123456789012:role/admin arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"]
    error_message = "the named principals are"
  }
}

run "no_admin_refused" {
  command = plan
  module {
    source = "./modules/eks-cluster"
  }
  variables {
    admin_principal_arns = {}
  }
  expect_failures = [var.admin_principal_arns]
}

run "policies_and_identity" {
  command = plan
  module {
    source = "./modules/eks-cluster"
  }

  assert {
    condition     = jsondecode(aws_eks_addon.before_nodes["vpc-cni"].configuration_values)["enableNetworkPolicy"] == "true"
    error_message = "the VPC CNI enforces NetworkPolicies"
  }
  assert {
    condition     = contains(keys(aws_eks_addon.before_nodes), "eks-pod-identity-agent")
    error_message = "pods get their roles from EKS Pod Identity"
  }
  assert {
    condition     = alltrue([for t in aws_launch_template.zone : t.metadata_options[0].http_tokens == "required" && t.metadata_options[0].http_put_response_hop_limit == 1])
    error_message = "a pod can't take its node's role from the metadata service"
  }
  assert {
    condition     = toset([for a in aws_iam_role_policy_attachment.nodes : a.policy_arn]) == toset(["arn:aws:iam::aws:policy/AmazonEKSWorkerNodePolicy", "arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryPullOnly"])
    error_message = "a node may join and pull images, nothing else"
  }
  assert {
    condition     = jsondecode(aws_eks_addon.after_nodes["aws-ebs-csi-driver"].configuration_values)["defaultStorageClass"]["enabled"] == true
    error_message = "a default StorageClass, for the volumes that name none"
  }
}

run "control_plane_and_nodes_meet" {
  command = apply # against the mock provider, for the cluster's security group
  module {
    source = "./modules/eks-cluster"
  }

  assert {
    condition     = toset([for r in aws_vpc_security_group_ingress_rule.control_plane_from_nodes : "${r.referenced_security_group_id} ${r.from_port}-${r.to_port}"]) == toset(["sg-dmz 443-443", "sg-app 443-443", "sg-data 443-443"])
    error_message = "every zone's nodes reach the API, on 443"
  }
  assert {
    condition = (
      toset([for r in aws_vpc_security_group_ingress_rule.nodes_from_control_plane : r.security_group_id]) == toset(["sg-dmz", "sg-app", "sg-data"]) &&
      toset([for r in aws_vpc_security_group_ingress_rule.nodes_from_control_plane : r.referenced_security_group_id]) == toset(["sg-cluster"]) &&
      min([for r in aws_vpc_security_group_ingress_rule.nodes_from_control_plane : r.from_port]...) == 443
    )
    error_message = "the control plane, and nobody else, reaches webhooks and kubelets"
  }
}

run "deletion_protection_on" {
  command = plan
  module {
    source = "./modules/eks-cluster"
  }

  assert {
    condition     = aws_eks_cluster.this.deletion_protection
    error_message = "EKS doesn't delete the cluster unless told otherwise"
  }
  assert {
    condition     = aws_eks_cluster.this.upgrade_policy[0].support_type == "STANDARD"
    error_message = "no extended support, which costs six times as much"
  }
}

run "missing_zone_refused" {
  command = plan
  module {
    source = "./modules/eks-cluster"
  }
  variables {
    zones = { app = { instance_types = ["t3.xlarge"], nodes = 1 } }
  }
  expect_failures = [var.zones]
}
