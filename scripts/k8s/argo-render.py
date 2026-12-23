#!/usr/bin/env python3
"""The Argo CD cluster's manifests, rendered offline (plan task K5.7), in
make k8s-lint:

  1. platform/clusters/local-argo/controllers.yaml is what
     scripts/k8s/argo-apps.py makes of Flux's HelmReleases;
  2. the root (platform/clusters/local-argo) renders through the plugin
     kustomize-envsubst (module argocd-bootstrap, envsubst.sh) with a
     cluster's runtime values, and every child Application that uses the
     plugin renders its own path with the env the root gave it: nothing
     left unsubstituted, every object valid (kubeconform -strict);
  3. the Applications are Flux's: every Flux Kustomization of the chain up
     to apps-core has an Application on the same path, in a later wave than
     the ones it depends on (the HelmReleases are step 1's);
  4. the zone tenants: an Application of project data or core writes only
     to that namespace (the project's destination), and every object it
     renders is namespaced and in it;
  5. the plugin itself: a ${name:=default} takes the value, then the
     default; an empty value takes the default; $name is left alone; a
     ${name} with no value fails.

Needs kustomize, kubeconform and PyYAML on PATH, and sh and sed.
"""
import os
import re
import subprocess
import sys
import tempfile

import yaml

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
PLUGIN = os.path.join(ROOT, "platform/terraform/modules/argocd-bootstrap/envsubst.sh")
ARGO = "platform/clusters/local-argo"
SCHEMAS = os.environ.get("CRD_SCHEMAS", "https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json")
K8S_VERSION = os.environ.get("K8S_VERSION", "1.37.0")
# A cluster's runtime values, as envs/local-argo gives them to the root (CI's).
RUNTIME = {"sync_ref": "refs/heads/main", "apps_overlay": "ci", "image_verification": "Audit", "kind_node_cidr": "172.18.0.0/16"}
# Flux's Kustomizations the Argo cluster mirrors, by name -> path (platform/clusters/local).
FLUX_CHAIN = {
    "policies": "deploy/k8s/policies/kyverno",
    "infra-configs": "platform/infrastructure/configs/local",
    "data": "deploy/k8s/overlays/local/data",
    "migrations": "deploy/k8s/overlays/${apps_overlay:=local}/migrations",
    "apps-core": "deploy/k8s/overlays/${apps_overlay:=local}/core",
}
FLUX_DEPENDS = {"policies": ["infra-controllers"], "infra-configs": ["infra-controllers", "policies"],
                "data": ["infra-configs"], "migrations": ["data"], "apps-core": ["migrations"]}

fail = False


def bad(msg):
    global fail
    fail = True
    print(f"FAIL {msg}")


def plugin(path, env):
    e = {k: v for k, v in os.environ.items() if not k.startswith("ARGOCD_ENV_")}
    e.update({f"ARGOCD_ENV_{k}": v for k, v in env.items()})
    return subprocess.run(["sh", PLUGIN], cwd=os.path.join(ROOT, path), env=e, capture_output=True, text=True)


def kubeconform(text, what):
    r = subprocess.run(["kubeconform", "-strict", "-summary", "-kubernetes-version", K8S_VERSION,
                        "-schema-location", "default", "-schema-location", SCHEMAS],
                       input=text, capture_output=True, text=True)
    if r.returncode != 0:
        print(r.stdout + r.stderr)
        bad(f"{what}: kubeconform")
        return False
    return True


def test_plugin():
    with tempfile.TemporaryDirectory() as d:
        with open(os.path.join(d, "kustomization.yaml"), "w") as f:
            f.write("resources: [cm.yaml]\n")
        cm = {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "t"},
              "data": {"a": "${a:=da}", "b": "${b:=db}", "c": "${c}", "d": "$d stays", "e": "${e:=de}"}}
        with open(os.path.join(d, "cm.yaml"), "w") as f:
            yaml.safe_dump(cm, f)
        r = plugin(d, {"a": "x|y&z/w", "c": "cv", "e": ""})
        got = next(yaml.safe_load_all(r.stdout))["data"] if r.returncode == 0 else None
        want = {"a": "x|y&z/w", "b": "db", "c": "cv", "d": "$d stays", "e": "de"}
        if got != want:
            bad(f"plugin: {got} {r.stderr.strip()}, want {want}")
        r = plugin(d, {})
        if r.returncode == 0 or "${c}" not in r.stderr:
            bad(f"plugin: ${{c}} with no value must fail, got exit {r.returncode} {r.stderr.strip()}")
        else:
            print("ok   plugin kustomize-envsubst: value, default, empty takes the default, $name left alone, ${name} with no value refused")


def main():
    if subprocess.run([sys.executable, os.path.join(ROOT, "scripts/k8s/argo-apps.py"), "--check"]).returncode != 0:
        bad("controllers.yaml")
    test_plugin()

    r = plugin(ARGO, RUNTIME)
    if r.returncode != 0:
        bad(f"root {ARGO}: {r.stderr.strip()}")
        return
    if "${" in r.stdout:
        bad("root: ${ left after substitution")
    kubeconform(r.stdout, f"root {ARGO}")
    docs = [d for d in yaml.safe_load_all(r.stdout) if d]
    apps = {d["metadata"]["name"]: d for d in docs if d["kind"] == "Application"}
    projects = {d["metadata"]["name"]: d for d in docs if d["kind"] == "AppProject"}
    wave = {n: int(a["metadata"].get("annotations", {}).get("argocd.argoproj.io/sync-wave", "0")) for n, a in apps.items()}
    print(f"ok   root renders {len(apps)} Applications and {len(projects)} AppProjects (runtime {RUNTIME})")

    for name, a in sorted(apps.items(), key=lambda x: (wave[x[0]], x[0])):
        src = a["spec"]["source"]
        if src.get("targetRevision") != RUNTIME["sync_ref"] and "chart" not in src:
            bad(f"{name}: targetRevision {src.get('targetRevision')}, want the root's sync_ref")
        if "plugin" not in src:
            continue
        env = {e["name"]: e["value"] for e in src["plugin"].get("env", [])}
        out = plugin(src["path"], env)
        if out.returncode != 0:
            bad(f"{name} ({src['path']}): {out.stderr.strip()}")
            continue
        if not kubeconform(out.stdout, f"{name} ({src['path']})"):
            continue
        objs = [d for d in yaml.safe_load_all(out.stdout) if d]
        proj = a["spec"]["project"]
        if proj != "platform":
            p = projects.get(proj)
            dest = a["spec"]["destination"].get("namespace")
            pdest = [d["namespace"] for d in (p or {}).get("spec", {}).get("destinations", [])]
            sa = [d["defaultServiceAccount"] for d in (p or {}).get("spec", {}).get("destinationServiceAccounts", [])]
            if pdest != [proj] or dest != proj or sa != ["deployer"] or (p or {}).get("spec", {}).get("clusterResourceWhitelist"):
                bad(f"{name}: project {proj} must write only to namespace {proj}, as its deployer (destinations {pdest}, app's {dest}, accounts {sa})")
            outside = [f"{o['kind']}/{o['metadata'].get('namespace', '-')}/{o['metadata']['name']}" for o in objs
                       if o["metadata"].get("namespace", proj) != proj or o["kind"] == "Namespace"]
            if outside:
                bad(f"{name}: renders objects outside namespace {proj}: {outside}")
        print(f"ok   {name} (wave {wave[name]}, project {proj}): {src['path']} renders {len(objs)} objects")

    # Flux's chain, kept: same paths, dependencies in earlier waves.
    for k, path in FLUX_CHAIN.items():
        a = apps.get(k)
        p = a["spec"]["source"]["path"] if a else None
        flux_path = path.replace("${apps_overlay:=local}", RUNTIME["apps_overlay"])
        if p != flux_path and not (k == "policies" and p == f"{ARGO}/policies"):
            bad(f"Flux's {k} ({flux_path}) has no Application on its path (got {p})")
            continue
        for dep in FLUX_DEPENDS[k]:
            deps = [n for n in apps if n == dep] or ([n for n, x in apps.items() if "chart" in x["spec"]["source"]] if dep == "infra-controllers" else [])
            late = [n for n in deps if wave[n] >= wave[k]]
            if not deps or late:
                bad(f"{k} (wave {wave[k]}) must come after {dep} ({deps}, late: {late})")
    if not fail:
        print("ok   every Kustomization of Flux's chain up to apps-core has an Application on its path, after what it depends on")


if __name__ == "__main__":
    main()
    sys.exit(1 if fail else 0)
