#!/usr/bin/env bash
# Secrets through External Secrets on the kind cluster (plan task K3.3):
#   1. the ClusterSecretStore app-secrets is Ready (eso-reader may get the
#      store's Secrets);
#   2. every ExternalSecret is Ready (SecretSynced), at least MIN_SYNCED;
#   3. the keys the keygen Job generated (Secret money-out-keys in
#      local-secrets) are nowhere in Git: not in any object of the
#      repository's history (every commit, branch and tag the clone has, so
#      it needs a full clone: fetch-depth 0), not in the working tree. A
#      known committed string must be found by the same search, so a broken
#      search can't pass.
# Prints the keys' SHA-256 fingerprints and counts, never a key. Needs kubectl
# (context kind-ledger), git, python3. Run after make k8s-up and Flux's order
# (scripts/k8s/flux-order.sh).
#
#   secrets-check.sh --keys-json FILE   only check 3, on a Secret's JSON
#                                       (kubectl get secret -o json) in FILE,
#                                       with no cluster: the search's own test.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1

CLUSTER=ledger
STORE=app-secrets
KEYS_NS=local-secrets
KEYS_SECRET=money-out-keys
# 6 in core, 4 in data; with the money-out component (K3.6) 11 in money-out
# (the bank simulators' 5 left the cluster in K5.3: Terraform passes their
# credentials to their containers, module partner-banks).
MIN_SYNCED="${MIN_SYNCED:-}"
WORK=.local/secrets-check
fail=0

keys_json=
if [ "${1:-}" = --keys-json ]; then
  keys_json="${2:?--keys-json FILE}"
else
  ctx=$(kubectl config current-context)
  [[ "$ctx" == "kind-$CLUSTER" ]] || { echo "FAIL kubectl context is $ctx, want kind-$CLUSTER"; exit 1; }
fi
read_keys() {
  if [ -n "$keys_json" ]; then cat "$keys_json"; else kubectl -n "$KEYS_NS" get secret "$KEYS_SECRET" -o json; fi
}

if [ -z "$keys_json" ]; then
  echo "== ClusterSecretStore $STORE"
  if kubectl wait --for=condition=Ready "clustersecretstore/$STORE" --timeout=120s >/dev/null; then
    echo "ok   $STORE Ready: $(kubectl get clustersecretstore "$STORE" -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}')"
  else
    echo "FAIL $STORE not Ready"; kubectl get clustersecretstore "$STORE" -o yaml | sed -n '/^status:/,$p'; fail=1
  fi

  echo "== ExternalSecrets"
  if [ -z "$MIN_SYNCED" ]; then
    MIN_SYNCED=10
    [ "$(kubectl -n flux-system get configmap flux-runtime-info -o jsonpath='{.data.money_out}' 2>/dev/null)" = disabled ] || MIN_SYNCED=21
  fi
  # NAMESPACE NAME READY REASON
  rows=$(kubectl get externalsecrets -A -o jsonpath='{range .items[*]}{.metadata.namespace}{" "}{.metadata.name}{" "}{.status.conditions[?(@.type=="Ready")].status}{" "}{.status.conditions[?(@.type=="Ready")].reason}{"\n"}{end}')
  synced=0
  while read -r ns name ready reason; do
    [ -n "${ns:-}" ] || continue
    if [ "$ready" = True ] && [ "$reason" = SecretSynced ]; then
      echo "ok   $ns/$name $reason"; synced=$((synced + 1))
    else
      echo "FAIL $ns/$name ready=${ready:-?} reason=${reason:-?}"; fail=1
    fi
  done <<<"$rows"
  if [ "$synced" -lt "$MIN_SYNCED" ]; then
    echo "FAIL $synced ExternalSecrets synced, want at least $MIN_SYNCED"; fail=1
  fi
fi

echo "== generated keys not in Git"
mkdir -p "$WORK"
umask 077
chunks="$WORK/chunks"
control="$WORK/control"
trap 'rm -f "$chunks" "$control"' EXIT
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
  echo "FAIL shallow clone: the history check needs every commit (actions/checkout fetch-depth: 0)"; exit 1
fi
# The search strings: every base64 line of 40+ characters of each key file
# (PEM bodies, MOM's seed, the public key after "mom-1="). Written to a file
# only this user can read, deleted on exit; stdout gets fingerprints.
if ! read_keys | python3 -c '
import base64, hashlib, json, re, sys
data = json.load(sys.stdin)["data"]
out = open(sys.argv[1], "w")
n = 0
for name in sorted(data):
    raw = base64.b64decode(data[name])
    print(f"     {name}: sha256 {hashlib.sha256(raw).hexdigest()[:16]}, {len(raw)} bytes")
    for line in raw.decode().splitlines():
        line = line.split("=", 1)[1] if line.startswith("mom-") else line
        if re.fullmatch(r"[A-Za-z0-9+/=]{40,}", line):
            out.write(line[:64] + "\n"); n += 1
want = {"bank-a-partner.key", "bank-a-partner.pub", "mom-signing.key", "mom-public.keys"}
missing = want - set(data)
if missing:
    sys.exit("missing files: " + ", ".join(sorted(missing)))
print(f"     {n} search strings from {len(data)} files")
' "$chunks"; then
  echo "FAIL $KEYS_NS/$KEYS_SECRET unreadable or incomplete"; exit 1
fi
objects=$(git cat-file --batch-all-objects --batch-check | wc -l | tr -d ' ') # BSD wc pads with spaces
commits=$(git rev-list --all | wc -l | tr -d ' ')
found=$(git cat-file --batch-all-objects --batch | grep -a -c -F -f "$chunks")
tree=$(git grep -c -F -f "$chunks" | wc -l | tr -d ' ')
# Control: a token hash committed in .env.example must be found.
grep -oE '[0-9a-f]{64}' .env.example | head -1 >"$control"
seen=$(git cat-file --batch-all-objects --batch | grep -a -c -F -f "$control")
if [ "$seen" -lt 1 ]; then
  echo "FAIL control: the search didn't find a committed token hash; it proves nothing"; fail=1
else
  echo "ok   control: a committed token hash found in $seen object lines"
fi
if [ "$found" -eq 0 ] && [ "$tree" -eq 0 ]; then
  echo "ok   no generated key in $objects Git objects ($commits commits) or the working tree"
else
  echo "FAIL a generated key is in Git: $found object lines, $tree working-tree files"; fail=1
fi

if [ "$fail" -ne 0 ]; then echo "secrets-check: FAIL"; exit 1; fi
echo "secrets-check: OK"
