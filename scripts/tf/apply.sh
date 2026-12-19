#!/usr/bin/env bash
# terraform apply (or apply -destroy) that prints what happens, never the
# resources' attribute values.
#
#   scripts/tf/apply.sh DIR [terraform apply args...]    e.g. -destroy -var flux=false
#
# A text plan shows every attribute of each resource it changes, deletes or
# replaces, and tehcyx/kind's kind_cluster doesn't mark client_key sensitive:
# `terraform destroy` printed the cluster's admin private key, in CI logs
# too (found at the end-of-K3 gate). Terraform's JSON UI stream (-json) names
# the resources and actions but carries no attribute values; this prints its
# messages ("module.kind…: Destroying...", "Apply complete! Resources: …"),
# and diagnostics with their detail. Exit code: terraform's.
set -uo pipefail
[ $# -ge 1 ] || { echo "usage: $0 DIR [terraform apply args...]" >&2; exit 2; }
dir=$1
shift
terraform -chdir="$dir" apply -auto-approve -input=false -json "$@" | python3 -u -c '
import json, sys
for line in sys.stdin:
    try:
        e = json.loads(line)
    except ValueError:
        print("(a line that is not JSON, not shown)")
        continue
    if e.get("type") == "diagnostic":
        d = e.get("diagnostic", {})
        print("%s: %s" % (d.get("severity", "error").capitalize(), d.get("summary", "")))
        if d.get("address"):
            print("  with " + d["address"])
        for l in (d.get("detail") or "").splitlines():
            print("  " + l)
    else:
        print(e.get("@message", ""))
'
exit "${PIPESTATUS[0]}"
