#!/usr/bin/env python3
"""Zones in the rendered manifests (TRD §5.2, §11.2, §12.5; plan task K4.1).

Over every overlay of deploy/k8s/overlays/*/* and the platform folders that
hold zone namespaces (platform/infrastructure/observability, configs/*, and
from K4.4 platform/clusters/local/tenants, which owns the app zones'):

1. Each zone namespace (edge, core, money-out, data, observability; the
   bank simulators left the cluster for the partner network in K5.3) is declared by
   the platform folders, and every declaration enforces, warns and audits Pod
   Security restricted.
2. Every pod template (Deployment, StatefulSet, Job) in an app-zone
   namespace (core, money-out, observability) selects the nodes
   labelled zone=app and tolerates no zone taint; in data it selects
   zone=data and tolerates the data taint. DaemonSets (Alloy) are left out:
   they run on every node.
3. The data zone's custom resources do the same: CloudNativePG's Cluster
   (spec.affinity) and Strimzi's Kafka and KafkaNodePool (their pod
   templates).
4. kube-prometheus-stack's HelmRelease puts the operator, Prometheus and
   kube-state-metrics on zone=app.

The pods' own securityContext against restricted is `kyverno apply` of
deploy/k8s/policies/pod-security-restricted.yaml in scripts/k8s/lint.sh.

Usage: zones.py [DIR ...]
Needs kustomize on PATH (or $KUSTOMIZE) and PyYAML.
"""
import glob
import os
import subprocess
import sys

import yaml

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
APP = {"core", "money-out", "observability"}
DATA = {"data"}
ZONES = {"edge"} | APP | DATA
PSA = {f"pod-security.kubernetes.io/{m}": "restricted" for m in ("enforce", "warn", "audit")}
PLATFORM = ["platform/infrastructure/observability", "platform/infrastructure/configs/local",
            "platform/infrastructure/configs/gke", "platform/infrastructure/configs/eks",
            "platform/clusters/local/tenants"]
KPS = {  # value path in the kube-prometheus-stack HelmRelease -> what it places
    ("prometheusOperator", "nodeSelector"): "the operator",
    ("prometheus", "prometheusSpec", "nodeSelector"): "Prometheus",
    ("kube-state-metrics", "nodeSelector"): "kube-state-metrics",
}

failures = []


def fail(msg):
    failures.append(msg)
    print("FAIL " + msg)


def render(d):
    kustomize = os.environ.get("KUSTOMIZE", "kustomize")
    out = subprocess.run([kustomize, "build", d], cwd=ROOT, capture_output=True, text=True)
    if out.returncode:
        fail(f"{d}: kustomize build: {out.stderr.strip()}")
        return []
    return [x for x in yaml.safe_load_all(out.stdout) if x]


def selects(spec, zone):
    """True when a pod spec can only land on nodes labelled zone=<zone>."""
    if (spec.get("nodeSelector") or {}).get("zone") == zone:
        return True
    req = (((spec.get("affinity") or {}).get("nodeAffinity") or {})
           .get("requiredDuringSchedulingIgnoredDuringExecution") or {})
    terms = req.get("nodeSelectorTerms") or []
    return bool(terms) and all(
        any(e.get("key") == "zone" and e.get("operator") == "In" and e.get("values") == [zone]
            for e in t.get("matchExpressions") or [])
        for t in terms)


def tolerated(tolerations):
    """The zones whose taint these tolerations accept."""
    out = set()
    for t in tolerations or []:
        if t.get("operator") == "Exists" and not t.get("key"):
            out |= {"dmz", "data"}
        elif t.get("key") == "zone":
            out |= {"dmz", "data"} if t.get("operator") == "Exists" else {t.get("value")}
    return out


def check_pod(where, spec, ns):
    tol = tolerated(spec.get("tolerations"))
    if ns in APP:
        if not selects(spec, "app"):
            fail(f"{where}: doesn't select the zone=app nodes")
        if tol:
            fail(f"{where}: tolerates the {'/'.join(sorted(tol))} taint, outside its zone")
    elif ns in DATA:
        if not selects(spec, "data"):
            fail(f"{where}: doesn't select the zone=data nodes")
        if "data" not in tol:
            fail(f"{where}: doesn't tolerate the data node's taint")
        if "dmz" in tol:
            fail(f"{where}: tolerates the dmz taint")


def dig(d, path):
    for k in path:
        if not isinstance(d, dict):
            return None
        d = d.get(k)
    return d


def main(argv):
    dirs = argv or sorted(os.path.relpath(p, ROOT) for p in glob.glob(os.path.join(ROOT, "deploy/k8s/overlays/*/*"))) + PLATFORM
    declared = set()
    workloads = 0
    for d in dirs:
        for o in render(d):
            kind, meta = o.get("kind"), o.get("metadata") or {}
            name, ns = meta.get("name"), meta.get("namespace")
            where = f"{d}: {kind} {ns}/{name}"
            if kind == "Namespace" and name in ZONES:
                if d.startswith("platform/"):
                    declared.add(name)
                else:
                    fail(f"{d}: declares Namespace {name}: zone namespaces are the platform's (platform/clusters/local/tenants, K4.4)")
                labels = meta.get("labels") or {}
                bad = {k: labels.get(k) for k, v in PSA.items() if labels.get(k) != v}
                if bad:
                    fail(f"{d}: Namespace {name} has {bad}, want restricted")
            elif kind in ("Deployment", "StatefulSet", "Job") and ns in ZONES:
                workloads += 1
                check_pod(where, o["spec"]["template"]["spec"], ns)
            elif kind == "Cluster" and o.get("apiVersion", "").startswith("postgresql.cnpg.io/"):
                aff = o["spec"].get("affinity") or {}
                if (aff.get("nodeSelector") or {}).get("zone") != "data" or "data" not in tolerated(aff.get("tolerations")):
                    fail(f"{where}: spec.affinity doesn't select and tolerate zone=data")
            elif kind in ("Kafka", "KafkaNodePool") and o.get("apiVersion", "").startswith("kafka.strimzi.io/"):
                pods = [("pod template", dig(o, ("spec", "template", "pod")))]
                if kind == "Kafka":
                    pods = [("entity operator", dig(o, ("spec", "entityOperator", "template", "pod")))]
                for what, pod in pods:
                    if not pod or not selects(pod, "data") or "data" not in tolerated(pod.get("tolerations")):
                        fail(f"{where}: {what} doesn't select and tolerate zone=data")
            elif kind == "HelmRelease" and name == "kube-prometheus-stack":
                for path, what in KPS.items():
                    if (dig(o["spec"].get("values") or {}, path) or {}).get("zone") != "app":
                        fail(f"{where}: values {'.'.join(path)} doesn't put {what} on zone=app")
    if not argv:
        for z in sorted(ZONES - declared):
            fail(f"zone namespace {z} isn't declared by any platform folder")
    if failures:
        print(f"zones: FAIL ({len(failures)})")
        return 1
    print(f"zones: OK ({len(dirs)} trees, {workloads} pod templates in zone namespaces, {len(declared)} zone namespaces restricted)")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
