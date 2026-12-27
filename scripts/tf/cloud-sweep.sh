#!/usr/bin/env bash
# What a cloud cluster's controllers made at the cloud: load balancers for
# the Gateways, volumes for the data stores. Terraform doesn't know them and
# they cost money after the cluster is gone.
#
#   scripts/tf/cloud-sweep.sh gcp-dev|aws-dev delete|check
#
# delete: only after the cluster is gone (cloud-destroy.sh), or its
# controllers make them again. check: lists them, and fails if there are any.
# Only names and tags those controllers give: Google's (k8s…, or a<uid> for
# the older kind, disks pvc-…), the AWS Load Balancer Controller's and the
# EBS CSI driver's tags. The project or account is the environment's alone.
set -euo pipefail
env=${1:-}
mode=${2:-}
case $mode in delete | check) ;; *) echo "usage: $0 gcp-dev|aws-dev delete|check" >&2; exit 2 ;; esac
cluster=ledger-dev
left=0

# each KIND LIST-COMMAND... -- DELETE-COMMAND...: the list prints one thing
# per line, whose words become the delete command's last arguments.
each() {
  local kind=$1 list=() item out args
  shift
  while [ "$1" != -- ]; do list+=("$1"); shift; done
  shift
  out=$("${list[@]}") # a list that fails stops the script: not the same as none
  while IFS= read -r item; do
    [ -n "$item" ] || continue
    read -ra args <<<"$item"
    if [ "$mode" = delete ]; then
      echo "deleting $kind ${args[0]}"
      "$@" "${args[@]}" >/dev/null
    else
      echo "left: $kind ${args[0]}" >&2
      left=1
    fi
  done <<<"$out"
}

gcp() {
  local region=asia-southeast2 zone=asia-southeast2-a
  local made='name~"^(k8s|a[0-9a-f]{31})"' g=(gcloud --quiet "--project=${TF_VAR_project_id:?}" compute)
  # In the order they use each other.
  each "forwarding rule" "${g[@]}" forwarding-rules list "--filter=$made AND region:$region" '--format=value(name)' \
    -- "${g[@]}" forwarding-rules delete "--region=$region"
  each "target pool" "${g[@]}" target-pools list "--filter=$made AND region:$region" '--format=value(name)' \
    -- "${g[@]}" target-pools delete "--region=$region"
  each "backend service" "${g[@]}" backend-services list "--filter=$made AND region:$region" '--format=value(name)' \
    -- "${g[@]}" backend-services delete "--region=$region"
  each "regional health check" "${g[@]}" health-checks list "--regions=$region" "--filter=$made" '--format=value(name)' \
    -- "${g[@]}" health-checks delete "--region=$region"
  each "health check" "${g[@]}" health-checks list --global "--filter=$made" '--format=value(name)' \
    -- "${g[@]}" health-checks delete --global
  each "http health check" "${g[@]}" http-health-checks list "--filter=$made" '--format=value(name)' \
    -- "${g[@]}" http-health-checks delete
  each "endpoint group" "${g[@]}" network-endpoint-groups list "--filter=$made AND zone:$zone" '--format=value(name)' \
    -- "${g[@]}" network-endpoint-groups delete "--zone=$zone"
  each "instance group" "${g[@]}" instance-groups unmanaged list "--filter=$made AND zone:$zone" '--format=value(name)' \
    -- "${g[@]}" instance-groups unmanaged delete "--zone=$zone"
  each "firewall rule" "${g[@]}" firewall-rules list "--filter=$made AND network~/$cluster\$" '--format=value(name)' \
    -- "${g[@]}" firewall-rules delete
  each disk "${g[@]}" disks list "--filter=name~^pvc- AND zone:$zone" '--format=value(name)' \
    -- "${g[@]}" disks delete "--zone=$zone"
}

aws_() { aws --region ap-southeast-3 --output text "$@"; }
rows() { aws_ "$@" | tr '\t' '\n' | sed '/^None$/d'; } # one id per line

# The controller's shared group is named in rules of the nodes' groups, and
# can't be deleted before those rules.
drop_group() {
  local rule
  while read -r rule; do
    # shellcheck disable=SC2086 # a rule's id and its group's
    set -- "$1" $rule
    [ $# -eq 3 ] || continue
    aws_ ec2 revoke-security-group-ingress --group-id "$3" --security-group-rule-ids "$2"
  done < <(aws_ ec2 describe-security-group-rules --query "SecurityGroupRules[?ReferencedGroupInfo.GroupId=='$1' && !IsEgress].[SecurityGroupRuleId,GroupId]")
  aws_ ec2 delete-security-group --group-id "$1"
}

drop_balancer() {
  aws_ elbv2 delete-load-balancer --load-balancer-arn "$1"
  aws_ elbv2 wait load-balancers-deleted --load-balancer-arns "$1"
}

amazon() {
  local vpc
  vpc=$(rows ec2 describe-vpcs --filters "Name=tag:Name,Values=$cluster" --query 'Vpcs[].VpcId')
  if [ -n "$vpc" ]; then
    each "load balancer" rows elbv2 describe-load-balancers --query "LoadBalancers[?VpcId=='$vpc'].LoadBalancerArn" -- drop_balancer
    each "target group" rows elbv2 describe-target-groups --query "TargetGroups[?VpcId=='$vpc'].TargetGroupArn" \
      -- aws_ elbv2 delete-target-group --target-group-arn
    each "security group" rows ec2 describe-security-groups --filters "Name=vpc-id,Values=$vpc" "Name=tag:elbv2.k8s.aws/cluster,Values=$cluster" \
      --query 'SecurityGroups[].GroupId' -- drop_group
  fi
  each volume rows ec2 describe-volumes --filters Name=tag:ebs.csi.aws.com/cluster,Values=true --query 'Volumes[].VolumeId' \
    -- aws_ ec2 delete-volume --volume-id
}

case $env in
gcp-dev) gcp ;;
aws-dev) amazon ;;
*) echo "usage: $0 gcp-dev|aws-dev delete|check" >&2; exit 2 ;;
esac
[ "$left" -eq 0 ] || exit 1
[ "$mode" = delete ] || echo "$env: no load balancer, no volume"
