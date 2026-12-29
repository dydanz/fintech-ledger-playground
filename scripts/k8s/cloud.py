#!/usr/bin/env python3
"""The cloud clusters against the local one (TRD §3 P3, plan task K6.4).

For platform/clusters/gke-dev and eks-dev, follows the Flux Kustomizations as
the cluster would (money-out too, which is off) and checks:

1. the chain: every path exists; the Kustomizations of a zone's namespace run
   as its deployer; the order is the local cluster's;
2. the images: each ledger image a path deploys has a digest in the
   cluster's images.yaml, and no other image does;
3. the variables: one without a default has a value, from the Kustomization
   itself or from what Terraform puts in flux-runtime-info (runtime_vars of
   the environment's output `flux`); BY_HAND ones are money-out's;
4. the differences: every object is the local cluster's, but for the ones
   DIFFERENCES names, each with its reason. A difference no line covers
   fails, and so does a line that covers nothing;
5. nothing of the local cluster's Postgres, API port or host ports is left;
6. the Gateways: each one's pods are on the dmz nodes, and each load balancer
   takes one address range, `ops` from inside the network only.

It prints the kinds that differ, by reason.

Usage: cloud.py [-v]   (-v: every difference)
Needs kustomize on PATH (or $KUSTOMIZE) and PyYAML.
"""
import collections
import os
import re
import subprocess
import sys

import yaml

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
CLUSTERS = {"gke": ("platform/clusters/gke-dev", "platform/terraform/envs/gcp-dev/outputs.tf"),
            "eks": ("platform/clusters/eks-dev", "platform/terraform/envs/aws-dev/outputs.tf")}
# Each Flux Kustomization's folder on the local cluster (platform/clusters/local).
LOCAL = {"infra-controllers": "platform/infrastructure/controllers",
         "policies": "deploy/k8s/policies/kyverno",
         "infra-configs": "platform/infrastructure/configs/local",
         "observability": "platform/infrastructure/observability",
         "data": "deploy/k8s/overlays/local/data",
         "migrations": "deploy/k8s/overlays/local/migrations",
         "apps-core": "deploy/k8s/overlays/local/core",
         "apps-money-out": "deploy/k8s/overlays/local/money-out"}
ORDER = {"infra-controllers": [], "policies": ["infra-controllers"],
         "infra-configs": ["infra-controllers", "policies"], "observability": ["infra-configs"],
         "data": ["infra-configs"], "migrations": ["data"], "apps-core": ["migrations"],
         "apps-money-out": ["apps-core"]}
TENANTS = {"data", "core", "money-out"}
# Not Terraform's to know: the address of a load balancer the cluster makes.
BY_HAND = {"partner_host"}
LEFTOVERS = ["ledger-pg-", "sslmode=disable", "port: 6443", "nodePort:", "${partner_dmz_ip"]

# TRD §3 P3 lets four things change per environment.
EDGE = "P3: the Gateways' load balancers"
STORE = "P3: the secret store"
DATA = "P3: data endpoints (Postgres is Cloud SQL or RDS)"
ARCHIVE = "P3: data endpoints (the archive is S3)"
# (Workload-identity annotations, the fourth, aren't needed: both clouds bind
# the ServiceAccounts by name, in Terraform.)
# And what is the local cluster's alone, or the cloud's cluster itself.
LAPTOP = "local only: one replica each"
ACCESS = "local only: test clients and host ports"
CLUSTER = "the cluster's own: API server port, CNI, load balancer controller"

# (reason, clouds, change, kind, namespace/name, path), the last three as
# regular expressions for the whole string. change: "-" only on the local
# cluster, "+" only in the cloud, "~" differs at path.
BOTH = ("gke", "eks")
DIFFERENCES = [
    (EDGE, BOTH, "~", "Gateway", "edge/(public|ops)", "/spec/infrastructure/parametersRef/name"),
    (EDGE, BOTH, "+", "ConfigMap", "edge/gateway-(public|ops)", ""),
    (EDGE, BOTH, "~", "ConfigMap", "edge/gateway-partner", "/data/service"),
    (EDGE, ("gke",), "+", "NetworkPolicy", "edge/public-from-clients", ""),
    (EDGE, BOTH, "~", "ConfigMap", "money-out/bank-middleware-c", "/data/BANK_C_CALLBACK_BASE_URL"),
    (STORE, BOTH, "~", "ClusterSecretStore", "/app-secrets", "/spec/provider/(kubernetes|gcpsm|aws)"),
    (DATA, BOTH, "~", "ExternalSecret", "core/(iam-api|ledger-api|ledger-worker)", "/spec/target/template/data/DATABASE_URL"),
    (DATA, BOTH, "~", "ExternalSecret", "core/migrations",
     "/spec/target/template/data/(DATABASE_URL|PAYOUT_DATABASE_URL|MONEY_OUT_DATABASE_URL|PGHOST|PGSSLMODE)"),
    (DATA, BOTH, "~", "ExternalSecret", "money-out/(payout-adapter|money-out-middleware)",
     "/spec/target/template/data/(PAYOUT|MOM)_DATABASE_URL"),
    (DATA, BOTH, "~", "NetworkPolicy", "(core|money-out)/to-postgres", "/spec/egress/0/to/0/(ipBlock|namespaceSelector|podSelector)"),
    (DATA, BOTH, "-", "Cluster", "data/ledger-pg", ""),
    (DATA, BOTH, "-", "Database", "data/money-out", ""),
    (DATA, BOTH, "-", "ObjectStore", "data/ledger-pg-backups", ""),
    (DATA, BOTH, "-", "ScheduledBackup", "data/ledger-pg-daily", ""),
    (DATA, BOTH, "-", "ExternalSecret", "data/postgres-app", ""),
    (DATA, BOTH, "-", "NetworkPolicy", "data/(to-api-server|postgres-ingress)", ""),
    (DATA, ("eks",), "~", "Job", "core/migrate-money-out", "/spec/template/spec/initContainers"),
    (ARCHIVE, ("eks",), "~", "ConfigMap", "core/ledger-worker",
     "/data/ARCHIVE_(BUCKET_URI|S3_ENDPOINT|S3_REGION|S3_SECURE|CREATE_BUCKET|RETENTION_DAYS)"),
    (ARCHIVE, ("eks",), "~", "ExternalSecret", "core/ledger-worker", "/spec/(data|target/template/data/ARCHIVE_S3_(ACCESS|SECRET)_KEY)"),
    (ARCHIVE, ("eks",), "~", "NetworkPolicy", "core/ledger-worker-to-archive-store", "/spec/egress"),
    (ARCHIVE, ("eks",), "-", "StatefulSet|Service|ExternalSecret", "data/archive-store", ""),
    (ARCHIVE, ("eks",), "-", "NetworkPolicy", "data/archive-store-ingress", ""),
    (LAPTOP, BOTH, "~", "Deployment", "(core|money-out)/.*", "/spec/replicas"),
    (LAPTOP, BOTH, "~", "PodDisruptionBudget", "(core|money-out)/.*", "/spec/minAvailable"),
    (ACCESS, BOTH, "-", "AuthorizationPolicy", "(core|money-out)/.*-load-client", ""),
    (ACCESS, BOTH, "-", "ServiceAccount", "money-out/money-out-check", ""),
    (ACCESS, BOTH, "-", "Service", "data/.*-host", ""),
    (ACCESS, BOTH, "-", "NetworkPolicy", "data/host-ports-.*", ""),
    (ACCESS, BOTH, "~", "Kafka", "data/ledger", "/spec/kafka/listeners"),
    (CLUSTER, BOTH, "~", "NetworkPolicy", "(istio-system|observability)/to-api-server|data/strimzi-to-api-server",
     "/spec/egress/0/ports/0/port"),
    (CLUSTER, ("gke",), "~", "HelmRelease", "istio-system/(istiod|istio-cni|ztunnel)", "/spec/values(/global(/platform)?)?"),
    (CLUSTER, ("eks",), "+", "GitRepository|Kustomization", "flux-system/gateway-api", ""),
    (CLUSTER, ("eks",), "+", "HelmRepository|HelmRelease", "kube-system/(eks-charts|aws-load-balancer-controller)", ""),
]

failures = []


def fail(msg):
    failures.append(msg)
    print("FAIL " + msg)


def render(d):
    out = subprocess.run([os.environ.get("KUSTOMIZE", "kustomize"), "build", d], cwd=ROOT, capture_output=True, text=True)
    if out.returncode:
        fail(f"{d}: kustomize build: {out.stderr.strip()}")
        return "", []
    return out.stdout, [x for x in yaml.safe_load_all(out.stdout) if x]


def by_id(objs):
    return {(o["kind"], f'{o["metadata"].get("namespace", "")}/{o["metadata"]["name"]}'): o for o in objs}


def leaves(a, b, path=""):
    """The paths at which two objects differ."""
    if isinstance(a, dict) and isinstance(b, dict):
        for k in sorted(set(a) | set(b)):
            if k in a and k in b:
                yield from leaves(a[k], b[k], f"{path}/{k}")
            else:
                yield f"{path}/{k}"
    elif isinstance(a, list) and isinstance(b, list) and len(a) == len(b):
        for i, (x, y) in enumerate(zip(a, b)):
            yield from leaves(x, y, f"{path}/{i}")
    elif a != b:
        yield path


def differences(local, cloud):
    a, b = by_id(local), by_id(cloud)
    for kind, name in sorted(set(a) | set(b)):
        if (kind, name) not in b:
            yield "-", kind, name, ""
        elif (kind, name) not in a:
            yield "+", kind, name, ""
        else:
            for p in leaves(a[kind, name], b[kind, name]):
                yield "~", kind, name, p


def images(objs):
    """The ledger images a set of objects runs."""
    found = set()

    def walk(x):
        if isinstance(x, dict):
            if isinstance(x.get("image"), str):
                found.add(x["image"])
            for v in x.values():
                walk(v)
        elif isinstance(x, list):
            for v in x:
                walk(v)
    walk(objs)
    return {re.sub(r"[:@].*$", "", i) for i in found if i.startswith("ghcr.io/dydanz/")}


def unset(text):
    """Names of the ${variables} without a default ($${...} is an escape)."""
    return set(re.findall(r"(?<!\$)\$\{([A-Za-z_][A-Za-z0-9_]*)\}", text))


def runtime_vars(outputs):
    """The keys of runtime_vars in an environment's output `flux`."""
    with open(os.path.join(ROOT, outputs), encoding="utf-8") as f:
        block = re.search(r"\n    runtime_vars = \{\n(.*?)\n    \}\n", f.read(), re.S)
    if not block:
        fail(f"{outputs}: no runtime_vars in output flux")
        return set()
    return set(re.findall(r"^\s*([a-z][a-z0-9_]*)\s*=", block.group(1), re.M))


def gateways(cloud, where, objs):
    """What the Gateways' ConfigMaps make istiod add to their Deployments and Services."""
    configs = {o["metadata"]["name"]: o["data"] for o in objs if o["kind"] == "ConfigMap"}
    ranges = {"public": "${public_client_cidr:=192.0.2.0/24}", "ops": "${kind_node_cidr}",
              "partner": "${partner_cidr:=192.0.2.0/24}", "egress": None}
    for g in (o for o in objs if o["kind"] == "Gateway" and o["metadata"]["namespace"] == "edge"):
        name = g["metadata"]["name"]
        data = configs.get(g["spec"].get("infrastructure", {}).get("parametersRef", {}).get("name"), {})
        pod = (yaml.safe_load(data.get("deployment", "")) or {}).get("spec", {}).get("template", {}).get("spec", {})
        if pod.get("nodeSelector") != {"zone": "dmz"} or "dmz" not in [t.get("value") for t in pod.get("tolerations", [])]:
            fail(f"{where}: Gateway {name}'s pods aren't placed on the dmz nodes")
        service = yaml.safe_load(data.get("service", "")) or {}
        want = [ranges[name]] if ranges[name] else None
        got = service.get("spec", {}).get("loadBalancerSourceRanges")
        if got != want:
            fail(f"{where}: Gateway {name}'s load balancer takes {got}, want {want}")
        notes = service.get("metadata", {}).get("annotations", {})
        internal = (notes.get("networking.gke.io/load-balancer-type") == "Internal" if cloud == "gke"
                    else notes.get("service.beta.kubernetes.io/aws-load-balancer-scheme") != "internet-facing")
        if ranges[name] and internal != (name == "ops"):
            fail(f"{where}: Gateway {name}'s load balancer is {'internal' if internal else 'public'}")


def check(cloud, cluster, outputs, used, verbose):
    text, objs = render(cluster)
    mo_text, mo = render(f"{cluster}/money-out")
    if not objs or not mo:
        return
    instance = next(o for o in objs if o["kind"] == "FluxInstance")
    sync = instance["spec"]["sync"]["path"]
    if sync != cluster:
        fail(f"{cluster}: the FluxInstance syncs {sync}")
    fixed = {}
    for p in instance["spec"]["kustomize"]["patches"]:
        if p["target"] == {"kind": "Kustomization", "name": "flux-system"}:
            fixed = yaml.safe_load(p["patch"])[0]["value"].get("substitute", {})
    if fixed != {"cloud": cloud}:
        fail(f"{cluster}: the FluxInstance substitutes {fixed}, want cloud: {cloud}")
    known = runtime_vars(outputs)
    for v in sorted(unset(text + mo_text) - known - set(fixed) - BY_HAND):
        fail(f"{cluster}: ${{{v}}} has no value: {outputs} doesn't pass it")

    flux = {o["metadata"]["name"]: o for o in objs + mo if o["kind"] == "Kustomization"}
    if set(flux) != set(ORDER):
        fail(f"{cluster}: Kustomizations {sorted(flux)}, want {sorted(ORDER)}")
        return
    kinds = collections.defaultdict(set)
    read = set(re.findall(r"\$\{([A-Za-z_][A-Za-z0-9_]*)", text + mo_text))
    for name, k in flux.items():
        spec, ns = k["spec"], k["metadata"]["namespace"]
        where = f"{cluster} {name}"
        if [d["name"] for d in spec.get("dependsOn", [])] != ORDER[name]:
            fail(f"{where}: depends on {spec.get('dependsOn')}, want {ORDER[name]}")
        if (ns in TENANTS) != (spec.get("serviceAccountName") == "deployer"):
            fail(f"{where}: in namespace {ns} it runs as {spec.get('serviceAccountName')}")
        path = spec["path"].replace("${cloud}", cloud).removeprefix("./")
        if not os.path.isfile(os.path.join(ROOT, path, "kustomization.yaml")):
            fail(f"{where}: no folder {path}")
            continue
        rendered, got = render(path)

        build = spec.get("postBuild", {})
        have = set(build.get("substitute", {})) | (known if build.get("substituteFrom") else set())
        read |= set(re.findall(r"\$\{([A-Za-z_][A-Za-z0-9_]*)", rendered))
        # A Kustomization without postBuild substitutes nothing at all.
        if not build and re.search(r"(?<!\$)\$\{[A-Za-z_]", rendered):
            fail(f"{where}: {path} has variables and nothing substitutes them")
        for v in sorted(unset(rendered) - have):
            fail(f"{where}: ${{{v}}} in {path} has no value")

        if name == "infra-configs":
            gateways(cloud, where, got)

        pinned = {i["name"]: i for i in spec.get("images", [])}
        for i in sorted(images(got) - set(pinned)):
            fail(f"{where}: {i} has no digest in images.yaml")
        for i in sorted(set(pinned) - images(got)):
            fail(f"{where}: images.yaml pins {i}, which {path} doesn't run")
        for i, p in pinned.items():
            if not re.fullmatch(r"sha256:[0-9a-f]{64}", p.get("digest", "")) or set(p) != {"name", "digest"}:
                fail(f"{where}: {i} is pinned to {p}, want a digest alone")

        for bad in LEFTOVERS:
            if bad in rendered:
                fail(f"{where}: {path} still has {bad!r}")

        for change, kind, ident, at in differences(render(LOCAL[name])[1], got):
            for n, (reason, clouds, c, k_re, id_re, p_re) in enumerate(DIFFERENCES):
                if (cloud in clouds and c == change and re.fullmatch(k_re, kind)
                        and re.fullmatch(id_re, ident) and re.fullmatch(p_re, at)):
                    used.add((n, cloud))
                    kinds[reason].add(kind)
                    if verbose:
                        print(f"     {change} {kind} {ident} {at}  [{reason}]")
                    break
            else:
                fail(f"{where}: {kind} {ident}{at and ' ' + at} "
                     f"{ {'-': 'is missing', '+': 'is only here', '~': 'differs'}[change]} "
                     f"compared with {LOCAL[name]}: not a difference TRD §3 P3 allows")
    for v in sorted(known - read):
        fail(f"{outputs}: runtime_vars has {v}, which nothing reads")
    for reason in sorted(kinds):
        print(f"     {reason}: {', '.join(sorted(kinds[reason]))}")


def main():
    verbose = "-v" in sys.argv[1:]
    used = set()
    for cloud, (cluster, outputs) in CLUSTERS.items():
        before = len(failures)
        check(cloud, cluster, outputs, used, verbose)
        if len(failures) == before:
            print(f"ok   {cluster}: differs from the local cluster only as listed")
    if not failures:
        for n, d in enumerate(DIFFERENCES):
            for cloud in d[1]:
                if (n, cloud) not in used:
                    fail(f"DIFFERENCES: no {cloud} object is {d[2]!r} {d[3]} {d[4]} {d[5]}: remove the line")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
