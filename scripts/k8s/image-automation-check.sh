#!/usr/bin/env bash
# The gitless image automation on a cluster Flux deployed (plan K3.5, TRD
# §13.3, §13.4; platform/clusters/local/image-automation):
#   1. every input provider image-NAME is Ready and exports tag main with the
#      digest GHCR serves for main now (anonymous registry API);
#   2. the Kustomizations migrations and apps-core (and, with money_out
#      enabled, partners and apps-money-out, K3.6) pin each image to that
#      digest, and the workloads run main@digest;
#   3. a rollback pin (PIN=1, the default): with flux-system suspended,
#      pins gets `iam-api: <the newest main-SHA-TIME tag whose digest isn't
#      main's>`, i.e. the previous release, as a pins.yaml PR would; iam-api
#      must roll to that tag, then back to main@digest once the pin is removed
#      (a new digest rolling forward, as after a merge or a git revert). Each
#      hop's time is printed;
#   4. the commit Flux applied has the status local/apps-core = success
#      (with GITHUB_TOKEN set: the Provider github-status posts it), else
#      NOT CHECKED.
# Run after scripts/k8s/flux-order.sh, against .local/kubeconfig (make
# k8s-up with image automation enabled: not APPS_OVERLAY=ci, not
# LOAD_IMAGES=1). Providers held by scripts/k8s/image-automation-hold.sh
# (nightly-local holds them for the other checks) are released for this run
# and held again on exit. Refuses any context but kind-ledger. Logs in
# .local/image-automation/.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
ctx=$(kubectl config current-context 2>/dev/null || true)
[[ "$ctx" == kind-ledger ]] || { echo "FAIL kubectl context is '$ctx', want kind-ledger (make k8s-up; export KUBECONFIG=$PWD/.local/kubeconfig)"; exit 1; }

REPO=dydanz/fintech-ledger-playground
IMAGES=(iam-api ledger-api ledger-worker fraud-engine ledger-console ledger-migrations)
MONEY_OUT_IMAGES=(money-out-middleware payout-adapter bank-middleware-a bank-middleware-b bank-middleware-c bank-middleware-d bank-simulator)
if [ "$(kubectl -n flux-system get configmap flux-runtime-info -o jsonpath='{.data.money_out}' 2>/dev/null)" != disabled ]; then
  IMAGES+=("${MONEY_OUT_IMAGES[@]}")
fi
PIN=${PIN:-1}
dir=.local/image-automation
mkdir -p "$dir"
fail=0
ok() { echo "ok   $*"; }
bad() { echo "FAIL $*"; fail=1; }
now() { date -u +%H:%M:%S; }
ks_of() {
  case "$1" in
    ledger-migrations) echo migrations ;;
    bank-simulator) echo partners ;;
    money-out-middleware|payout-adapter|bank-middleware-?) echo apps-money-out ;;
    *) echo apps-core ;;
  esac
}
# A Kustomization's namespace (K4.4: the zone tenant's), and an image's
# workloads', which is the same.
ns_of_ks() { case "$1" in partners) echo partners ;; apps-money-out) echo money-out ;; *) echo core ;; esac; }
ns_of() { case "$(ks_of "$1")" in partners) echo partners ;; apps-money-out) echo money-out ;; *) echo core ;; esac; }

ACCEPT='application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json'
ghcr_token() { curl -fsS "https://ghcr.io/token?scope=repository:dydanz/$1:pull" | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])'; }
ghcr_digest() { # image tag [token]
  local tok=${3:-$(ghcr_token "$1")}
  curl -fsSI -H "Authorization: Bearer $tok" -H "Accept: $ACCEPT" "https://ghcr.io/v2/dydanz/$1/manifests/$2" |
    tr -d '\r' | awk -F': ' 'tolower($1) == "docker-content-digest" {print $2}'
}
rsip() { kubectl -n flux-system get resourcesetinputprovider "$1" -o jsonpath="$2" 2>/dev/null; }
ready() { kubectl -n flux-system get "$1" "$2" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null; }
# ready_settled KIND NAME: Ready once a reconcile in progress has finished.
# A provider reconciles every reconcileEvery (3m) and reads Ready=Unknown
# for the second or so it takes; a check that lands then isn't a failure
# (seen on #239: image-bank-middleware-a Unknown, its digest already main's).
# Waits at most 30 s, then answers whatever Ready is.
ready_settled() {
  local s _
  for _ in $(seq 30); do
    s=$(ready "$1" "$2")
    [ "$s" = Unknown ] || break
    sleep 1
  done
  echo "$s"
}
force() { # reconcile a provider now
  local t; t=$(python3 -c 'import datetime as d; print(d.datetime.now(d.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ"))')
  kubectl -n flux-system annotate resourcesetinputprovider "$1" --overwrite \
    "reconcile.fluxcd.io/requestedAt=$t" "reconcile.fluxcd.io/forceAt=$t" >/dev/null
}
ks_image() { # kustomization image -> "tag@digest" or "tag" from spec.images
  kubectl -n "$(ns_of_ks "$1")" get kustomization "$1" -o json |
    python3 -c 'import json,sys; n=sys.argv[1]; i=[x for x in json.load(sys.stdin)["spec"].get("images",[]) if x["name"]=="ghcr.io/dydanz/"+n]; print((i[0].get("newTag","")+("@"+i[0]["digest"] if i[0].get("digest") else "")) if i else "")' "$2"
}
workload_image() { # image -> the image of its workload's template (first container using it)
  local n=$1 kind=deployment obj=$1
  [ "$n" = ledger-migrations ] && { kind=job; obj=migrate-core; }
  [ "$n" = bank-simulator ] && obj=bank-sim-a
  kubectl -n "$(ns_of "$n")" get "$kind" "$obj" -o json |
    python3 -c 'import json,sys; s=json.load(sys.stdin)["spec"]["template"]["spec"]; print([c["image"] for c in s.get("initContainers",[])+s["containers"] if c["image"].startswith("ghcr.io/dydanz/"+sys.argv[1]+":") or c["image"].startswith("ghcr.io/dydanz/"+sys.argv[1]+"@")][0])' "$n"
}

was_held=0
if [ "$(scripts/k8s/image-automation-hold.sh status | awk '{print $2}')" != 0 ]; then
  was_held=1
  scripts/k8s/image-automation-hold.sh release | sed 's/^/   /'
fi
rehold() { [ "$was_held" = 1 ] && scripts/k8s/image-automation-hold.sh hold | sed 's/^/   /'; }
trap rehold EXIT

echo "== 1. providers follow main"
if [ "$(ready_settled resourceset apps)" = True ]; then
  ok "ResourceSet apps Ready"
else
  bad "ResourceSet apps not Ready: $(kubectl -n flux-system get resourceset apps -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}' 2>/dev/null)"
fi
# The digest per image: digest_NAME variables (macOS's bash 3.2 has no
# associative arrays).
set_digest() { printf -v "digest_${1//-/_}" '%s' "$2"; }
digest() { local v="digest_${1//-/_}"; echo "${!v:-}"; }
for n in "${IMAGES[@]}"; do
  want=$(ghcr_digest "$n" main)
  got=$(rsip "image-$n" '{.status.exportedInputs[0].digest}')
  if [ -n "$want" ] && [ "$got" != "$want" ]; then  # main moved since the last scan: scan now
    force "image-$n"; sleep 10; got=$(rsip "image-$n" '{.status.exportedInputs[0].digest}')
  fi
  tag=$(rsip "image-$n" '{.status.exportedInputs[0].tag}')
  set_digest "$n" "$got"
  r=$(ready_settled resourcesetinputprovider "image-$n")
  if [ "$r" = True ] && [ "$tag" = main ] && [ -n "$want" ] && [ "$got" = "$want" ]; then
    ok "image-$n: main = ${got:0:19}… (GHCR's main now)"
  else
    bad "image-$n: ready=$r tag=$tag digest=$got, GHCR's main=$want"
  fi
done

echo "== 2. Kustomizations and workloads on main@digest"
# When main moved while the providers were held (a merge during the run), step
# 1's scan gives a new digest; the ResourceSet then writes it into the
# Kustomization at once, but kustomize-controller applies it a little later
# (seen on #272: three workloads still on the old digest 1 s after their
# Kustomization pinned the new one). So wait, at most 5 min per image, for the
# Kustomization and its workload to both carry main's digest.
for n in "${IMAGES[@]}"; do
  k=$(ks_of "$n"); waited=0
  while :; do
    ref=$(ks_image "$k" "$n"); img=$(workload_image "$n")
    if [ "$ref" = "main@$(digest "$n")" ] && [ "$img" = "ghcr.io/dydanz/$n:main@$(digest "$n")" ]; then break; fi
    [ "$waited" -lt 300 ] || break
    sleep 5; waited=$((waited + 5))
  done
  if [ "$ref" = "main@$(digest "$n")" ] && [ "$img" = "ghcr.io/dydanz/$n:main@$(digest "$n")" ]; then
    ok "$k pins $n; its workload runs $n:main@$(digest "$n" | cut -c1-19)…$([ "$waited" -eq 0 ] || echo " (applied after ${waited} s)")"
  else
    bad "$n: $k has '$ref', workload runs '$img', want main@$(digest "$n")"
  fi
done
for n in "${IMAGES[@]}"; do
  case "$n" in
    ledger-migrations) continue ;;
    bank-simulator) ds=(bank-sim-a bank-sim-b bank-sim-c bank-sim-d) ;;
    *) ds=("$n") ;;
  esac
  for d in "${ds[@]}"; do
    kubectl -n "$(ns_of "$n")" rollout status "deployment/$d" --timeout=3m >/dev/null 2>&1 || bad "deployment $(ns_of "$n")/$d not rolled out"
  done
done
kubectl get kustomization -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{" "}{.spec.images}{"\n"}{end}' >"$dir/kustomization-images.txt" 2>&1 || true

if [ "$PIN" = 1 ]; then
  echo "== 3. rollback pin, then forward to main"
  tok=$(ghcr_token iam-api)
  prev=""
  for t in $(curl -fsS -H "Authorization: Bearer $tok" "https://ghcr.io/v2/dydanz/iam-api/tags/list?n=10000" |
      python3 -c 'import json,re,sys; t=[x for x in json.load(sys.stdin).get("tags",[]) if re.fullmatch(r"main-[0-9a-f]{7}-[0-9]+",x)]; print("\n".join(sorted(t,key=lambda x:int(x.rsplit("-",1)[1]),reverse=True)[:20]))'); do
    if [ "$(ghcr_digest iam-api "$t" "$tok")" != "$(digest iam-api)" ]; then prev=$t; break; fi
  done
  if [ -z "$prev" ]; then
    bad "no earlier iam-api main-SHA-TIME tag with another digest on GHCR"
  else
    echo "   previous release: iam-api:$prev"
    # JSON patches: a merge patch can't remove the pin; the map keeps about,
    # as pins.yaml does.
    restore() {
      kubectl -n flux-system patch resourcesetinputprovider pins --type json -p '[{"op":"replace","path":"/spec/defaultValues","value":{"about":"rollback pins, see the comment above"}}]' >/dev/null 2>&1 || true
      flux resume kustomization flux-system --timeout=5m >/dev/null 2>&1 || true
    }
    trap 'restore; rehold' EXIT
    flux suspend kustomization flux-system >/dev/null
    t0=$(now); SECONDS=0
    kubectl -n flux-system patch resourcesetinputprovider pins --type json -p "[{\"op\":\"add\",\"path\":\"/spec/defaultValues/iam-api\",\"value\":\"$prev\"}]" >/dev/null
    echo "   $t0 pins: iam-api: $prev"
    until [ "$(workload_image iam-api)" = "ghcr.io/dydanz/iam-api:$prev" ] || [ "$SECONDS" -gt 300 ]; do sleep 3; done
    t1=$(now)
    if [ "$(workload_image iam-api)" = "ghcr.io/dydanz/iam-api:$prev" ] && kubectl -n core rollout status deployment/iam-api --timeout=5m >/dev/null; then
      ok "rolled back: iam-api on :$prev (template changed $t1, rolled out $(now); $SECONDS s after the pin)"
    else
      bad "iam-api didn't roll back to :$prev within 5 min (runs $(workload_image iam-api))"
    fi
    SECONDS=0
    kubectl -n flux-system patch resourcesetinputprovider pins --type json -p '[{"op":"replace","path":"/spec/defaultValues","value":{"about":"rollback pins, see the comment above"}}]' >/dev/null
    echo "   $(now) pins: none"
    until [ "$(workload_image iam-api)" = "ghcr.io/dydanz/iam-api:main@$(digest iam-api)" ] || [ "$SECONDS" -gt 300 ]; do sleep 3; done
    if [ "$(workload_image iam-api)" = "ghcr.io/dydanz/iam-api:main@$(digest iam-api)" ] && kubectl -n core rollout status deployment/iam-api --timeout=5m >/dev/null; then
      ok "forward again: iam-api on main@$(digest iam-api | cut -c1-19)… (rolled out $(now); $SECONDS s after the unpin)"
    else
      bad "iam-api didn't come back to main@digest within 5 min (runs $(workload_image iam-api))"
    fi
    trap rehold EXIT
    restore
    flux reconcile kustomization flux-system --timeout=5m >/dev/null 2>&1 || true
    if kubectl -n flux-system wait --for=condition=Ready kustomization/flux-system --timeout=5m >/dev/null 2>&1 &&
       kubectl -n core wait --for=condition=Ready kustomization/apps-core --timeout=5m >/dev/null 2>&1; then
      ok "flux-system resumed and Ready (pins.yaml applied again), apps-core Ready"
    else
      bad "flux-system or apps-core not Ready after the pin test: $(kubectl -n flux-system get kustomization flux-system -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}')"
    fi
  fi
fi

echo "== 4. rollout status on GitHub"
rev=$(kubectl -n core get kustomization apps-core -o jsonpath='{.status.lastAppliedRevision}')
sha=${rev##*sha1:}
if [ -z "${GITHUB_TOKEN:-}" ]; then
  echo "NOT CHECKED commit status local/apps-core on ${sha:0:12}: no GITHUB_TOKEN here"
elif [ "$(kubectl -n flux-system get secret github-status -o name 2>/dev/null)" = "" ]; then
  bad "GITHUB_TOKEN set but no Secret flux-system/github-status (make k8s-up STATUS_TOKEN_FILE=...)"
else
  state=""
  for _ in $(seq 1 24); do
    state=$(curl -fsS -H "Authorization: Bearer $GITHUB_TOKEN" -H "Accept: application/vnd.github+json" \
      "https://api.github.com/repos/$REPO/commits/$sha/statuses?per_page=100" |
      python3 -c 'import json,sys; s=[x for x in json.load(sys.stdin) if x["context"]=="local/apps-core"]; print(s[0]["state"]+" "+s[0]["created_at"]+" "+s[0]["description"][:80] if s else "")')
    [[ "$state" == success* ]] && break
    sleep 5
  done
  if [[ "$state" == success* ]]; then ok "commit ${sha:0:12} has local/apps-core = $state"; else bad "commit ${sha:0:12}: local/apps-core is '$state'"; fi
fi

trap - EXIT
if [ "$was_held" = 1 ]; then
  if out=$(scripts/k8s/image-automation-hold.sh hold); then ok "${out#image-automation-hold: }, as before this check"; else echo "$out"; bad "providers not held again"; fi
fi

if [ "$fail" -ne 0 ]; then echo "image-automation-check: FAIL"; exit 1; fi
echo "image-automation-check: OK"
