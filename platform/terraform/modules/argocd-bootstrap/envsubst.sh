# shellcheck shell=sh
# The Config Management Plugin kustomize-envsubst (plan task K5.7): what
# Flux's postBuild substitution does, for Argo CD, which has none. Runs in
# the repo-server's sidecar on the Application's path:
#   kustomize build (files outside the path allowed, as Flux allows them),
#   then each ${name:=default} and ${name} replaced by the Application's
#   plugin env `name` (Argo CD passes it as ARGOCD_ENV_name), a
#   ${name:=default} left over by its default, and any ${name} still left
#   (no value, no default) refused, as Flux's strict substitution refuses it.
# An empty value takes the default, as in Flux. $name without braces is left
# alone (Flux leaves it too: shell in container commands).
set -eu
out=$(mktemp)
kustomize build --load-restrictor LoadRestrictionsNone . > "$out"
script=
for v in $(env | sed -n 's/^ARGOCD_ENV_\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p'); do
  val=$(printenv "ARGOCD_ENV_$v" | sed 's/[|&\\]/\\&/g')
  [ -n "$val" ] && script="$script s|\\\$[{]$v:=[^}]*}|$val|g;"
  script="$script s|\\\$[{]$v}|$val|g;"
done
sed -e "$script" -e 's|\$[{][A-Za-z_][A-Za-z0-9_]*:=\([^}]*\)}|\1|g' "$out" > "$out.sub"
if left=$(grep -o '\$[{][A-Za-z_][A-Za-z0-9_]*}' "$out.sub"); then
  echo "kustomize-envsubst: no value for $(echo "$left" | sort -u | tr '\n' ' ')" >&2
  exit 1
fi
cat "$out.sub"
rm -f "$out" "$out.sub"
