#!/usr/bin/env python3
"""Compose and Kubernetes parity (TRD §16 R13, plan task K1.3).

Every service in docker-compose.yml must have a Kubernetes counterpart in the
rendered overlays, or an entry with a reason in parity-allowlist.yaml. A
counterpart is a workload (Deployment, StatefulSet, Job) or a container of
one (an init container counts), or an operator's resource (a CNPG Cluster or
Database, a Strimzi Kafka or KafkaTopic, K3.2), with the service's name, or
the name RENAMED gives it. An allowlist entry that is no longer needed fails too, so the list
only shrinks as phases land.

Usage: parity.py [OVERLAY ...]   (default: every deploy/k8s/overlays/*/*, and
platform/infrastructure/observability: Loki, Alloy and Grafana, K3.8)
Needs kustomize on PATH (or $KUSTOMIZE) and PyYAML.
"""
import glob
import os
import subprocess
import sys

import yaml

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
WORKLOADS = {"Deployment", "StatefulSet", "Job", "CronJob", "DaemonSet"}
# Operator resources that stand for a compose service (K3.2).
OPERATED = {"Cluster", "Database", "Kafka", "KafkaTopic"}

# Compose service -> the Kubernetes name that stands for it.
RENAMED = {
    "migrate": "migrate-core",       # its init container `migrate` runs `migrate up`
    "migrate-baseline": "baseline",  # migrate-core's init container
    "postgres": "ledger-pg",         # CNPG Cluster
    "money-out-db-init": "money-out",  # CNPG Database money_out
    "kafka": "ledger",               # Strimzi Kafka
    "kafka-init": "ledger.events.v1",  # its KafkaTopic
    "money-out-kafka-init": "money-out.commands.v1",  # the first of its five
}


def pod_spec(obj):
    spec = obj.get("spec", {})
    if obj["kind"] == "CronJob":
        spec = spec.get("jobTemplate", {}).get("spec", {})
    return spec.get("template", {}).get("spec", {})


def rendered_names(overlays):
    kustomize = os.environ.get("KUSTOMIZE", "kustomize")
    names = {}
    for overlay in overlays:
        out = subprocess.run([kustomize, "build", overlay], check=True,
                             capture_output=True, text=True).stdout
        for obj in yaml.safe_load_all(out):
            if not obj or obj.get("kind") not in WORKLOADS | OPERATED:
                continue
            where = f'{os.path.relpath(overlay, ROOT)}: {obj["kind"]}/{obj["metadata"]["name"]}'
            names.setdefault(obj["metadata"]["name"], where)
            if obj["kind"] in OPERATED:
                continue
            spec = pod_spec(obj)
            for c in spec.get("initContainers", []) + spec.get("containers", []):
                names.setdefault(c["name"], f'{where} container {c["name"]}')
    return names


def main(argv):
    overlays = argv or sorted(os.path.dirname(p) for p in
                              glob.glob(os.path.join(ROOT, "deploy/k8s/overlays/*/*/kustomization.yaml"))) + [
        os.path.join(ROOT, "platform/infrastructure/observability")]
    with open(os.path.join(ROOT, "docker-compose.yml")) as f:
        services = sorted(yaml.safe_load(f)["services"])
    with open(os.path.join(ROOT, "scripts/k8s/parity-allowlist.yaml")) as f:
        allow = yaml.safe_load(f) or {}
    names = rendered_names(overlays)

    errors = []
    for svc in services:
        k8s = RENAMED.get(svc, svc)
        if k8s in names:
            if svc in allow:
                errors.append(f"{svc}: allowlisted but now has a counterpart ({names[k8s]}); remove the entry")
            else:
                print(f"ok    {svc:24} {names[k8s]}")
        elif svc in allow:
            print(f"allow {svc:24} {allow[svc]}")
        else:
            errors.append(f"{svc}: compose service with no Kubernetes counterpart and no allowlist entry")
    for name in sorted(set(allow) - set(services)):
        errors.append(f"{name}: allowlisted but not in docker-compose.yml; remove the entry")

    for e in errors:
        print(f"FAIL  {e}")
    print(f"parity: {len(services)} compose services, "
          f"{len(services) - len([s for s in services if s in allow])} mapped, "
          f"{len([s for s in services if s in allow])} allowlisted, {len(errors)} errors")
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
