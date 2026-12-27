#!/usr/bin/env bash
# What Terraform would do to a cloud environment, without its values: the
# repository is public and so are its workflows' logs, and a plan's text has
# the project's or account's id, addresses and who may reach the API.
#
#   scripts/tf/cloud-plan.sh DIR PLANFILE [terraform plan args...]
#
# Writes the plan to PLANFILE and prints one line per change, "<action>
# <address>". With GITHUB_OUTPUT set, also the outputs `changes` (true or
# false) and `digest`, the hash of those lines: the apply job plans again and
# goes on only with the same digest as the plan that was approved.
# Exit code: 0 with or without changes, 1 when the plan failed.
set -euo pipefail
[ $# -ge 2 ] || { echo "usage: $0 DIR PLANFILE [terraform plan args...]" >&2; exit 2; }
dir=$1
plan=$2
shift 2
case $plan in /*) ;; *) plan=$PWD/$plan ;; esac

# Diagnostics only: no attribute values (scripts/tf/apply.sh has the reason).
rc=0
terraform -chdir="$dir" plan -input=false -json -out="$plan" "$@" >"$plan.log" || rc=$?
jq -rR 'fromjson? | select(.type == "diagnostic") | .diagnostic | "\(.severity): \(.summary)\(if .address then " (\(.address))" else "" end)\n  \(.detail // "" | gsub("\n"; "\n  "))"' "$plan.log" >&2
rm -f "$plan.log"
[ "$rc" -eq 0 ] || exit 1

lines=$(terraform -chdir="$dir" show -json "$plan" | jq -r '
  (.resource_changes // [] | map(select(.mode == "managed" and .change.actions != ["no-op"]))
    | map("\(.change.actions | join("+")) \(.address)")),
  (.output_changes // {} | to_entries | map(select(.value.actions != ["no-op"]))
    | map("\(.value.actions | join("+")) output.\(.key)"))
  | .[]' | sort)
if [ -n "$lines" ]; then
  changes=true
  printf '%s\n' "$lines"
  echo "$(basename "$dir"): $(grep -c . <<<"$lines") changes"
else
  changes=false
  echo "$(basename "$dir"): no changes"
fi
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  echo "changes=$changes" >>"$GITHUB_OUTPUT"
  echo "digest=$(sha256sum <<<"$lines" | cut -d' ' -f1)" >>"$GITHUB_OUTPUT"
fi
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  # shellcheck disable=SC2016 # Markdown's backticks
  printf '### %s: %s\n\n```\n%s\n```\n' "$(basename "$dir")" "$([ "$changes" = true ] && echo plan || echo 'no changes')" "${lines:--}" >>"$GITHUB_STEP_SUMMARY"
fi
