#!/usr/bin/env python3
"""Secrets and configuration kept apart (TRD §8.3, plan task K3.3).

TRD §8.3: anything in .env.example that is a token, a hash of a token, a
password or a key is a secret; everything else is configuration. In the
rendered overlays (default: every deploy/k8s/overlays/*/*, and
platform/infrastructure/observability, K3.8):

1. No Secret object: every Secret comes from an ExternalSecret.
2. Every ExternalSecret reads the ClusterSecretStore app-secrets, and every
   key it reads is one the local store serves (the `keys` list of
   platform/terraform/envs/local/seed-secrets.tf, each with a dev value). The
   clouds' secret managers serve the same keys (modules/app-env, K6.3).
3. Every .env.example key is in a ConfigMap (configuration, under its own
   name) or read by an ExternalSecret (secret), never both and never neither;
   or listed in LATER with the task that brings its service.
4. A secret key is never in a ConfigMap: no ConfigMap entry has a secret's
   name, a secret-like name (…PASSWORD, …TOKEN, …SECRET, …_KEY), a secret's
   dev value, a token hash (64 hex digits) or a URL with a password.
5. A configuration key is never read from the store, except the parts of a
   connection string (CONNECTION_PARTS), which travel with its password.

Usage: secret-classes.py [OVERLAY ...]
Needs kustomize on PATH (or $KUSTOMIZE) and PyYAML.
"""
import glob
import os
import re
import subprocess
import sys

import yaml

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
STORE = "app-secrets"
SEED = "platform/terraform/envs/local/seed-secrets.tf"
# The Argo CD cluster's store (K5.7) serves the same keys.
SEED_ARGO = "platform/terraform/envs/local-argo/seed-secrets.tf"
# The clouds' secret managers (K6.3): every value random, the same keys, and
# the operator's token, which no service reads.
CLOUD = ["platform/terraform/modules/app-env/main.tf", "platform/terraform/modules/app-env/outputs.tf"]
CLOUD_ONLY = {"OPS_TOKEN"}
# The keys generated in the cluster (bank-simulator keygen, K3.3): the remote
# Secret money-out-keys and the files in it, read as files (K3.6).
GENERATED = ("money-out-keys", {"bank-a-partner.key", "bank-a-partner.pub", "mom-signing.key", "mom-public.keys"})

# Keys whose service isn't on Kubernetes yet: in neither place until then.
LATER = {}
# Configuration that an ExternalSecret may read, because it travels with a
# password: assembled into DATABASE_URL (and CNPG's basic-auth Secret), and
# Grafana's admin login (K3.8).
CONNECTION_PARTS = {"POSTGRES_USER", "POSTGRES_DB", "GRAFANA_ADMIN_USER"}

SECRET_NAME = re.compile(r"(PASSWORD|TOKEN|SECRET|_KEY)$")
TOKEN_HASH = re.compile(r"\b[0-9a-f]{64}\b")
URL_PASSWORD = re.compile(r"://[^/@\s:]+:[^/@\s]+@")


def dotenv(path):
    out = {}
    for line in open(path):
        m = re.match(r"^([A-Z][A-Z0-9_]*)=(.*)$", line.strip())
        if m:
            out[m.group(1)] = m.group(2)
    return out


def is_secret(key, value):
    return bool(SECRET_NAME.search(key) or TOKEN_HASH.search(value or ""))


def seeded_keys(seed=SEED):
    text = open(os.path.join(ROOT, seed)).read()
    m = re.search(r"\bkeys\s*=\s*\[(.*?)\]", text, re.S)
    if not m:
        sys.exit(f"secret-classes: no keys list in {seed}")
    return set(re.findall(r'"([A-Z][A-Z0-9_]*)"', m.group(1)))


def cloud_keys():
    main, outputs = (open(os.path.join(ROOT, p)).read() for p in CLOUD)
    m = re.search(r"\bpasswords\s*=\s*toset\(\[(.*?)\]\)", main, re.S)
    if not m:
        sys.exit(f"secret-classes: no passwords list in {CLOUD[0]}")
    return set(re.findall(r'"([A-Z][A-Z0-9_]*)"', m.group(1))) | set(re.findall(r"^\s+([A-Z][A-Z0-9_]*)\s*=", outputs, re.M))


def rendered(overlays):
    kustomize = os.environ.get("KUSTOMIZE", "kustomize")
    for overlay in overlays:
        out = subprocess.run([kustomize, "build", overlay], check=True,
                             capture_output=True, text=True).stdout
        for obj in yaml.safe_load_all(out):
            if obj:
                yield os.path.relpath(overlay, ROOT), obj


def main(argv):
    overlays = argv or sorted(glob.glob(os.path.join(ROOT, "deploy/k8s/overlays/*/*"))) + [
        os.path.join(ROOT, "platform/infrastructure/observability")]
    env = dotenv(os.path.join(ROOT, ".env.example"))
    seeded = seeded_keys()
    # The dev values of every secret, .env.example's and compose's defaults
    # (the dev tokens .env.example doesn't list).
    compose = open(os.path.join(ROOT, "docker-compose.yml")).read()
    defaults = dict(re.findall(r"\$\{([A-Z][A-Z0-9_]*):-([^}]*)\}", compose))
    secret_values = {v: k for k, v in {**defaults, **env}.items() if is_secret(k, v) and len(v) >= 6}
    problems = [f"{SEED}: {k} has no dev value in .env.example or docker-compose.yml (rule 2)"
                for k in sorted(seeded) if k not in env and k not in defaults]
    argo = seeded_keys(SEED_ARGO)
    if argo != seeded:
        problems.append(f"{SEED_ARGO}: its keys differ from {SEED}'s: missing {sorted(seeded - argo)}, extra {sorted(argo - seeded)}")

    cloud = cloud_keys() - CLOUD_ONLY
    if cloud != seeded:
        problems.append(f"{CLOUD[0]}: its keys differ from {SEED}'s: missing {sorted(seeded - cloud)}, extra {sorted(cloud - seeded)}")

    in_configmap = {}  # key -> where
    in_store = {}      # .env.example key -> where
    for where, obj in rendered(overlays):
        kind, name = obj.get("kind"), obj.get("metadata", {}).get("name")
        here = f"{where}: {kind}/{name}"
        if kind == "Secret":
            problems.append(f"{here}: a Secret in the manifests; it must come from an ExternalSecret (rule 1)")
        elif kind == "ExternalSecret":
            spec = obj.get("spec", {})
            ref = spec.get("secretStoreRef", {})
            if ref.get("kind") != "ClusterSecretStore" or ref.get("name") != STORE:
                problems.append(f"{here}: reads {ref.get('kind')}/{ref.get('name')}, not ClusterSecretStore/{STORE} (rule 2)")
            if spec.get("dataFrom"):
                problems.append(f"{here}: dataFrom reads keys nobody listed; name each key in data (rule 2)")
            for d in spec.get("data", []):
                prop = d.get("remoteRef", {}).get("property")
                if not prop:
                    problems.append(f"{here}: {d.get('secretKey')} reads a whole remote Secret; name its property (rule 2)")
                    continue
                if d.get("remoteRef", {}).get("key") == GENERATED[0]:
                    if prop not in GENERATED[1]:
                        problems.append(f"{here}: reads {prop} from {GENERATED[0]}, which holds only {sorted(GENERATED[1])} (rule 2)")
                    continue
                if prop not in seeded:
                    problems.append(f"{here}: reads {prop}, which {SEED} doesn't seed (rule 2)")
                in_store.setdefault(prop, here)
        elif kind == "ConfigMap":
            for key, value in (obj.get("data") or {}).items():
                value = str(value)
                in_configmap.setdefault(key, here)
                why = []
                if key in env and is_secret(key, env[key]):
                    why.append(f"{key} is a secret in .env.example")
                elif SECRET_NAME.search(key):
                    why.append("a secret-like name")
                if TOKEN_HASH.search(value):
                    why.append("a token hash in its value")
                if URL_PASSWORD.search(value):
                    why.append("a URL with a password")
                for sv, sk in secret_values.items():
                    if sv in value:
                        why.append(f"the value of {sk}")
                if why:
                    problems.append(f"{here}: {key} holds a secret ({'; '.join(why)}) (rule 4)")

    for key, value in sorted(env.items()):
        cm, st = key in in_configmap, key in in_store
        if key in LATER:
            if cm or st:
                problems.append(f"{key}: listed in LATER ({LATER[key]}) but already in "
                                f"{in_configmap.get(key) or in_store.get(key)}; drop it from LATER (rule 3)")
            continue
        if cm and st:
            problems.append(f"{key}: in both {in_configmap[key]} and {in_store[key]} (rule 3)")
        elif not cm and not st:
            problems.append(f"{key}: in no ConfigMap and no ExternalSecret (rule 3)")
        elif st and not is_secret(key, value) and key not in CONNECTION_PARTS:
            problems.append(f"{key}: configuration read from the secret store by {in_store[key]} (rule 5)")
        elif cm and is_secret(key, value):
            pass  # reported by rule 4 above
    for key in LATER:
        if key not in env:
            problems.append(f"{key}: in LATER but not in .env.example; drop it (rule 3)")

    secrets = sorted(k for k in in_store if k in env)
    configs = sorted(k for k in in_configmap if k in env)
    if problems:
        for p in problems:
            print("FAIL", p)
        print(f"secret-classes: FAIL ({len(problems)} problems)")
        return 1
    later = f" ({', '.join(sorted(set(LATER.values())))})" if LATER else ""
    print(f"ok   {len(secrets)} .env.example keys from the store, {len(configs)} in ConfigMaps, "
          f"{len(LATER)} later{later}; no Secret in the manifests")
    print("secret-classes: OK")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
