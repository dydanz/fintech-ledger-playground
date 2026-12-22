"""Zone tenants (TRD §7.4, plan task K4.4), checked offline from
scripts/k8s/render-apps.py, which passes every Flux Kustomization of
platform/clusters/local: the static ones and the ResourceSet's renderings.

  1. platform/clusters/local/tenants: each zone namespace (TENANTS) has a
     ServiceAccount deployer, a Role deployer and a RoleBinding deployer that
     binds that Role to that account in that namespace; the Role grants
     nothing on RBAC, Secrets, namespaces, quotas or limits and no wildcard;
     nothing in platform/ binds a deployer with a ClusterRoleBinding, or binds
     one zone's deployer in another namespace;
  2. a Kustomization of an app overlay (./deploy/k8s/overlays/...) lives in
     its zone's namespace, runs as deployer, names the namespace of its
     source and of each dependency, and carries the label the commit-status
     Alert selects zone Kustomizations by; the platform's (./platform/...) live in
     flux-system and run as Flux itself;
  3. what each zone Kustomization deploys (its overlay, local and ci) is all
     in its namespace, nothing cluster-wide, and only kinds its Role allows.

On a cluster: scripts/k8s/tenant-confined.sh.
"""
import os
import subprocess

import yaml

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
TENANTS = ("data", "core", "money-out")
FORBIDDEN = {  # (apiGroup, resource) a deployer must never get
    ("rbac.authorization.k8s.io", "*"), ("", "secrets"), ("", "namespaces"),
    ("", "resourcequotas"), ("", "limitranges"),
}
# kind -> plural, for the kinds the overlays deploy (anything else fails, so
# a new kind gets a deliberate entry here and a rule in its zone's Role).
PLURAL = {
    "ConfigMap": "configmaps", "Service": "services", "ServiceAccount": "serviceaccounts",
    "Secret": "secrets", "Deployment": "deployments", "StatefulSet": "statefulsets", "Job": "jobs",
    "PodDisruptionBudget": "poddisruptionbudgets", "NetworkPolicy": "networkpolicies",
    "ExternalSecret": "externalsecrets", "HTTPRoute": "httproutes", "Cluster": "clusters",
    "Database": "databases", "Kafka": "kafkas", "KafkaNodePool": "kafkanodepools",
    "KafkaTopic": "kafkatopics", "Role": "roles", "RoleBinding": "rolebindings",
    "AuthorizationPolicy": "authorizationpolicies", "ObjectStore": "objectstores",
    "ScheduledBackup": "scheduledbackups",
}
CLUSTER_KINDS = {"Namespace", "ClusterRole", "ClusterRoleBinding", "CustomResourceDefinition",
                 "PriorityClass", "StorageClass", "ValidatingWebhookConfiguration",
                 "MutatingWebhookConfiguration", "GatewayClass", "ClusterSecretStore"}


def kustomize(path):
    r = subprocess.run(["kustomize", "build", os.path.join(ROOT, path)], capture_output=True, text=True)
    if r.returncode:
        raise RuntimeError(f"kustomize build {path}: {r.stderr.strip()}")
    return [d for d in yaml.safe_load_all(r.stdout) if d]


def group_of(api_version):
    return api_version.split("/")[0] if "/" in api_version else ""


def allows(rules, group, resource, verb="create"):
    for r in rules:
        if (group in r.get("apiGroups", []) or "*" in r.get("apiGroups", [])) and \
           (resource in r.get("resources", []) or "*" in r.get("resources", [])) and \
           (verb in r.get("verbs", []) or "*" in r.get("verbs", [])):
            return True
    return False


def check(kustomizations, ok, bad):
    """kustomizations: Flux Kustomization objects, as Flux would apply them."""
    n_bad = [0]

    def fail(msg):
        n_bad[0] += 1
        bad(msg)

    # 1. the tenants
    objs = kustomize("platform/clusters/local/tenants")
    roles = {}
    for ns in TENANTS:
        def get(kind, name):
            return next((o for o in objs if o["kind"] == kind and o["metadata"]["name"] == name
                         and o["metadata"].get("namespace", "") == ("" if kind == "Namespace" else ns)), None)
        if not get("Namespace", ns):
            fail(f"tenants: no Namespace {ns}")
        if not get("ServiceAccount", "deployer"):
            fail(f"tenants: no ServiceAccount {ns}/deployer")
        role, rb = get("Role", "deployer"), get("RoleBinding", "deployer")
        if not role:
            fail(f"tenants: no Role {ns}/deployer")
            continue
        roles[ns] = role.get("rules", [])
        for r in roles[ns]:
            for g in r.get("apiGroups", []):
                for res in r.get("resources", []):
                    if "*" in (g, res) or "*" in r.get("verbs", []):
                        fail(f"tenants: Role {ns}/deployer has a wildcard ({g or 'core'}/{res}: {r.get('verbs')})")
                    if (g, res) in FORBIDDEN or (g, "*") in FORBIDDEN:
                        fail(f"tenants: Role {ns}/deployer grants {g or 'core'}/{res}")
        sub = (rb or {}).get("subjects", [])
        if not rb or rb["roleRef"] != {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "deployer"} or \
           sub != [{"kind": "ServiceAccount", "name": "deployer", "namespace": ns}]:
            fail(f"tenants: RoleBinding {ns}/deployer must bind Role deployer to ServiceAccount {ns}/deployer only, got {rb and (rb['roleRef'], sub)}")
    # Bindings of a deployer anywhere in the platform's trees.
    for tree in ("platform/clusters/local/tenants", "platform/infrastructure/configs/local",
                 "platform/infrastructure/controllers", "platform/infrastructure/observability"):
        for o in kustomize(tree):
            if o["kind"] not in ("RoleBinding", "ClusterRoleBinding"):
                continue
            for s in o.get("subjects", []) or []:
                if s.get("kind") == "ServiceAccount" and s.get("name") == "deployer":
                    where = o["metadata"].get("namespace")
                    if o["kind"] == "ClusterRoleBinding":
                        fail(f"{tree}: ClusterRoleBinding {o['metadata']['name']} binds {s.get('namespace')}/deployer cluster-wide")
                    elif s.get("namespace") != where:
                        fail(f"{tree}: RoleBinding {where}/{o['metadata']['name']} binds {s.get('namespace')}/deployer outside its namespace")
    if not n_bad[0]:
        ok(f"tenants: {', '.join(TENANTS)} each with a deployer bound to a Role in its namespace only (no RBAC, Secrets, namespaces or wildcards)")

    # 2. who runs each Kustomization
    before = n_bad[0]
    zones = {}
    for k in kustomizations:
        name, ns, spec = k["metadata"]["name"], k["metadata"].get("namespace"), k["spec"]
        path = spec.get("path", "")
        if path.startswith("./deploy/k8s/overlays/"):
            if ns not in TENANTS:
                fail(f"Kustomization {ns}/{name} deploys {path} but isn't in a zone namespace ({', '.join(TENANTS)})")
                continue
            if spec.get("serviceAccountName") != "deployer":
                fail(f"Kustomization {ns}/{name} runs as {spec.get('serviceAccountName') or 'Flux itself'}, want deployer")
            if spec.get("sourceRef", {}).get("namespace") != "flux-system":
                fail(f"Kustomization {ns}/{name}: sourceRef must name namespace flux-system")
            for d in spec.get("dependsOn", []):
                if not d.get("namespace"):
                    fail(f"Kustomization {ns}/{name}: dependsOn {d['name']} names no namespace (it would look in {ns})")
            if (k["metadata"].get("labels") or {}).get("notifications.ledger/commit-status") != "enabled":
                fail(f"Kustomization {ns}/{name}: label notifications.ledger/commit-status: enabled missing (the rollout-status Alert selects zone Kustomizations by it)")
            if spec.get("postBuild", {}).get("substituteFrom"):
                fail(f"Kustomization {ns}/{name}: substituteFrom reads {ns}'s ConfigMaps; pass the variables inline")
            zones.setdefault(ns, []).append((name, path))
        else:
            if ns != "flux-system" or spec.get("serviceAccountName"):
                fail(f"platform Kustomization {ns}/{name} ({path}) must be in flux-system and run as Flux")
    if n_bad[0] == before:
        ok("Kustomizations: " + "; ".join(f"{ns}: {', '.join(n for n, _ in v)} as deployer" for ns, v in sorted(zones.items()))
           + "; the platform's in flux-system as Flux")

    # 3. what each zone deploys
    before = n_bad[0]
    count = 0
    for ns, entries in sorted(zones.items()):
        for name, path in entries:
            for overlay in sorted({path, path.replace("/overlays/local/", "/overlays/ci/")}):
                if not os.path.isfile(os.path.join(ROOT, overlay, "kustomization.yaml")):
                    continue
                for o in kustomize(overlay):
                    count += 1
                    kind, meta = o["kind"], o["metadata"]
                    what = f"{overlay}: {kind} {meta.get('namespace', '')}/{meta['name']}"
                    if kind in CLUSTER_KINDS or not meta.get("namespace"):
                        fail(f"{what}: cluster-wide, outside tenant {ns} (the platform owns those)")
                    elif meta["namespace"] != ns:
                        fail(f"{what}: outside tenant {ns}")
                    elif kind not in PLURAL:
                        fail(f"{what}: kind {kind} unknown to scripts/k8s/tenants.py (add it, and to the Role if the zone may deploy it)")
                    elif not allows(roles.get(ns, []), group_of(o["apiVersion"]), PLURAL[kind]):
                        fail(f"{what}: Role {ns}/deployer doesn't allow {group_of(o['apiVersion']) or 'core'}/{PLURAL[kind]}")
    if n_bad[0] == before:
        ok(f"zone overlays (local and ci): {count} objects, each in its tenant's namespace and allowed by its Role")
    return n_bad[0] == 0
