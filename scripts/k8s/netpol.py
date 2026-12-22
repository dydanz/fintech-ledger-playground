#!/usr/bin/env python3
"""The zones' allowed flows, from the rendered NetworkPolicies (TRD §11.3,
§11.6; plan task K4.2).

Renders what Flux applies on the kind clusters (the local and the ci set of
overlays, the observability and edge folders), evaluates every
NetworkPolicy the way Kubernetes does, and compares the flows it allows with
scripts/k8s/flows.yaml:

- every flow the policies allow, between two endpoints of which at least
  one is in a zone namespace, must be listed (else: "unexpected flow");
- each side alone: a zone pod's ingress that admits a pod, or its egress
  that reaches one, must be a listed flow even when the other side's policy
  blocks it;
- every zone namespace has a default-deny policy (podSelector {}, Ingress
  and Egress, no rules);
- every listed flow without a wildcard whose endpoints exist in the set
  must be allowed (else: "missing flow"), and so must a flow marked
  `each: true` from every zone pod its source pattern matches (DNS).

Endpoints are the rendered workloads (their pod labels and container ports),
plus what the manifests don't render as pods: the operators' pods (CNPG's
instances, Strimzi's brokers and entity operator, kube-prometheus-stack's
pods), the controllers in the platform namespaces, a probe pod in each zone
(no labels but its name), kube-dns, and four addresses: a kind node
(172.18.0.5: the Gateways and the host's NodePorts arrive from one; its
kubelet listens on 10250), the API server (172.18.0.2:6443), the internet
(1.1.1.1:443), and a bank on the partner network (bank-sim, 172.29.0.11:8090,
K5.3: the egress waypoint reaches it, and it calls the Gateway partner
back).

Strimzi's own NetworkPolicies (it generates them from the Kafka resource)
are modelled from the rendered Kafka: one per listener (its
networkPolicyPeers, or anyone), and the brokers' control, replication and
agent ports.

The mesh (Istio ambient, K5.1): a pod is meshed when its namespace is
labelled istio.io/dataplane-mode: ambient in platform/clusters/local/tenants
(or the pod itself, ambient) and the pod doesn't opt out (none). A meshed
pod, or a Gateway's Envoy pod (GatewayClass istio, modelled from the
rendered Gateways), or a waypoint (GatewayClass istio-waypoint, K5.2: a
caller reaches it on 15008, as it dials), reaches a meshed pod over HBONE:
on the wire that is
the callee's port 15008, whatever the service port, so such a flow is
judged on 15008 and listed under the service's port. A caller outside the
mesh is judged on the port it dials, and a meshed callee's 15008 is one of
the ports it may dial. istio-system (istiod, ztunnel, istio-cni) is checked
like a zone. The meshed namespaces must be flows.yaml's `mesh`.

The negative tests of TRD §11.6 are the same evaluation run the other way:
each row must be denied. The real thing is K4.3's Jobs on a cluster.

Usage: netpol.py [--verbose]
Needs kustomize on PATH (or $KUSTOMIZE) and PyYAML.
"""
import fnmatch
import ipaddress
import os
import re
import subprocess
import sys

import yaml

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
ZONES = {"edge", "core", "money-out", "data", "observability", "istio-system"}
HBONE = 15008
TENANTS = "platform/clusters/local/tenants"
KIND_NODE_CIDR = "172.18.0.0/16"  # what Terraform passes on a runner; any range works
# What Flux substitutes from flux-runtime-info (Terraform, envs/local): the
# kind network, the partner network (K5.3: kind-cluster's partner_network,
# partner-banks' addresses). A variable not here takes its default.
FLUX_VARS = {"kind_node_cidr": KIND_NODE_CIDR, "partner_cidr": "172.29.0.0/24", "partner_dmz_ip": "172.29.0.2",
             "bank_sim_a_ip": "172.29.0.11", "bank_sim_b_ip": "172.29.0.12", "bank_sim_c_ip": "172.29.0.13",
             "bank_sim_d_ip": "172.29.0.14"}
SETS = {
    "local": ["deploy/k8s/overlays/local/core", "deploy/k8s/overlays/local/money-out",
              "deploy/k8s/overlays/local/migrations",
              "deploy/k8s/overlays/local/data", "platform/infrastructure/observability",
              "platform/infrastructure/configs/local", "platform/infrastructure/controllers"],
    "ci": ["deploy/k8s/overlays/ci/core", "deploy/k8s/overlays/ci/money-out",
           "deploy/k8s/overlays/ci/migrations",
           "deploy/k8s/overlays/local/data", "platform/infrastructure/observability",
           "platform/infrastructure/configs/local", "platform/infrastructure/controllers"],
}
ADDRESSES = {"node": ("172.18.0.5", [10250]), "api-server": ("172.18.0.2", [6443]), "internet": ("1.1.1.1", [443]),
             "bank-sim": ("172.29.0.11", [8090])}
SOURCES = ("node", "bank-sim")  # the addresses that also open connections


class Pod:
    def __init__(self, ns, name, labels, ports, gateway=False):
        self.ns, self.name, self.labels, self.ports = ns, name, dict(labels), sorted(set(ports))
        self.ip, self.gateway, self.meshed = None, gateway, False

    @property
    def id(self):
        return f"{self.ns}/{self.name}"


class Addr:
    def __init__(self, name, ip, ports):
        self.ns, self.name, self.ip, self.ports, self.labels = None, name, ipaddress.ip_address(ip), ports, {}
        self.gateway, self.meshed = False, False

    @property
    def id(self):
        return self.name


def render(d):
    kustomize = os.environ.get("KUSTOMIZE", "kustomize")
    out = subprocess.run([kustomize, "build", d], cwd=ROOT, capture_output=True, text=True, check=True)
    # What Flux substitutes from flux-runtime-info.
    text = re.sub(r"\$\{([a-z_]+):=([^}]*)\}", lambda m: FLUX_VARS.get(m.group(1), m.group(2)), out.stdout)
    return [x for x in yaml.safe_load_all(text) if x]


def selects(sel, labels):
    if sel is None:
        return False
    for k, v in (sel.get("matchLabels") or {}).items():
        if labels.get(k) != v:
            return False
    for e in sel.get("matchExpressions") or []:
        k, op, vals = e["key"], e["operator"], e.get("values") or []
        if op == "In" and labels.get(k) not in vals:
            return False
        if op == "NotIn" and k in labels and labels[k] in vals:
            return False
        if op == "Exists" and k not in labels:
            return False
        if op == "DoesNotExist" and k in labels:
            return False
    return True


def ns_labels(ns):
    return {"kubernetes.io/metadata.name": ns}


def peer_matches(peer, policy_ns, other):
    if "ipBlock" in peer:
        if isinstance(other, Pod):
            return False  # pod IPs (10.244.0.0/16) are never in the zones' ipBlocks: checked in main()
        b = peer["ipBlock"]
        if other.ip not in ipaddress.ip_network(b["cidr"]):
            return False
        return not any(other.ip in ipaddress.ip_network(x) for x in b.get("except") or [])
    if not isinstance(other, Pod):
        return False
    if "namespaceSelector" in peer:
        if not selects(peer["namespaceSelector"], ns_labels(other.ns)):
            return False
    elif other.ns != policy_ns:
        return False
    if "podSelector" in peer:
        return selects(peer["podSelector"], other.labels)
    return True


def port_matches(ports, port):
    if not ports:
        return True
    for p in ports:
        if p.get("protocol", "TCP") not in ("TCP", "UDP"):
            continue
        if "port" not in p or p["port"] == port or (p.get("endPort") and p["port"] <= port <= p["endPort"]):
            return True
    return False


def types(pol):
    spec = pol["spec"]
    t = spec.get("policyTypes")
    if t:
        return set(t)
    return {"Ingress"} | ({"Egress"} if "egress" in spec else set())


def allowed_side(policies, pod, other, port, direction):
    """direction Ingress: may `other` reach `pod`; Egress: may `pod` reach `other`."""
    sel = [p for p in policies if p["metadata"]["namespace"] == pod.ns and direction in types(p)
           and selects(p["spec"].get("podSelector", {}), pod.labels)]
    if not sel:
        return True  # not isolated in that direction
    key, peers_key = ("ingress", "from") if direction == "Ingress" else ("egress", "to")
    for p in sel:
        for rule in p["spec"].get(key) or []:
            peers = rule.get(peers_key)
            if not port_matches(rule.get("ports"), port):
                continue
            if not peers or any(peer_matches(x, p["metadata"]["namespace"], other) for x in peers):
                return True
    return False


def hbone(src):
    """True when src reaches meshed pods over HBONE (meshed, or a Gateway's Envoy)."""
    return src.meshed or src.gateway


def wire(src, dst, port):
    """The port a connection from src to dst:port has on the wire."""
    return HBONE if hbone(src) and dst.meshed else port


def dst_ports(src, dst):
    """The ports src may dial on dst: its service ports, and HBONE's from outside the mesh."""
    if dst.meshed and not hbone(src):
        return sorted(set(dst.ports) | {HBONE})
    return dst.ports


def allowed(policies, src, dst, port):
    port = wire(src, dst, port)
    if isinstance(src, Pod) and not allowed_side(policies, src, dst, port, "Egress"):
        return False
    if isinstance(dst, Pod) and not allowed_side(policies, dst, src, port, "Ingress"):
        return False
    return True


def strimzi_policies(kafka, ns):
    """What Strimzi generates for a Kafka (ingress only), as NetworkPolicies."""
    c = kafka["metadata"]["name"]
    brokers = {"matchLabels": {"strimzi.io/cluster": c, "strimzi.io/kind": "Kafka", "strimzi.io/name": f"{c}-kafka"}}
    any_ns = {"namespaceSelector": {}}
    rules = [
        {"from": [{"podSelector": brokers}], "ports": [{"port": 9090}]},
        {"from": [{"podSelector": brokers},
                  {"podSelector": {"matchLabels": {"strimzi.io/cluster": c, "strimzi.io/name": f"{c}-entity-operator"}}},
                  dict(any_ns, podSelector={"matchLabels": {"strimzi.io/kind": "cluster-operator"}})],
         "ports": [{"port": 9091}]},
        {"from": [dict(any_ns, podSelector={"matchLabels": {"strimzi.io/kind": "cluster-operator"}})],
         "ports": [{"port": 8443}]},
    ]
    for lst in kafka["spec"]["kafka"]["listeners"]:
        rule = {"ports": [{"port": lst["port"]}]}
        if lst.get("networkPolicyPeers"):
            rule["from"] = lst["networkPolicyPeers"]
        rules.append(rule)
    return [{"metadata": {"name": f"{c}-network-policy-kafka", "namespace": ns},
             "spec": {"podSelector": brokers, "policyTypes": ["Ingress"], "ingress": rules}}]


def operator_pods(objs):
    """Pods the operators and charts make, which the manifests don't render."""
    pods = []
    for o in objs:
        k, ns = o["kind"], o["metadata"].get("namespace")
        if k == "Cluster" and o["apiVersion"].startswith("postgresql.cnpg.io"):
            pods.append(Pod(ns, o["metadata"]["name"], {"cnpg.io/cluster": o["metadata"]["name"]}, [5432, 8000, 9187]))
        elif k == "Kafka":
            c = o["metadata"]["name"]
            ports = [9090, 9091, 8443] + [x["port"] for x in o["spec"]["kafka"]["listeners"]]
            pods.append(Pod(ns, f"{c}-kafka", {"strimzi.io/cluster": c, "strimzi.io/kind": "Kafka",
                                               "strimzi.io/name": f"{c}-kafka"}, ports))
            pods.append(Pod(ns, f"{c}-entity-operator", {"strimzi.io/cluster": c, "strimzi.io/kind": "Kafka",
                                                         "strimzi.io/name": f"{c}-entity-operator"}, [8080]))
        elif k == "HelmRelease" and o["metadata"]["name"] == "istiod":
            pods.append(Pod(ns, "istiod", {"app": "istiod", "istio": "pilot", "app.kubernetes.io/name": "istiod"},
                            [8080, 15010, 15012, 15014, 15017]))
        elif k == "HelmRelease" and o["metadata"]["name"] == "ztunnel":
            pods.append(Pod(ns, "ztunnel", {"app": "ztunnel", "app.kubernetes.io/name": "ztunnel"}, [15020, 15021]))
        elif k == "HelmRelease" and o["metadata"]["name"] == "istio-cni":
            pods.append(Pod(ns, "istio-cni-node", {"k8s-app": "istio-cni-node", "app.kubernetes.io/name": "istio-cni"}, []))
        elif k == "Gateway" and o["spec"].get("gatewayClassName") == "istio":
            # istiod's Deployment <name>-istio: the template's labels, and the
            # listeners' ports plus Envoy's health port.
            n = o["metadata"]["name"]
            labels = dict((o["spec"].get("infrastructure") or {}).get("labels") or {})
            labels.update({"gateway.networking.k8s.io/gateway-name": n, "gateway.networking.k8s.io/gateway-class-name": "istio",
                           "gateway.istio.io/managed": "istio.io-gateway-controller"})
            pods.append(Pod(ns, f"{n}-istio", labels, [x["port"] for x in o["spec"]["listeners"]] + [15021], gateway=True))
        elif k == "Gateway" and o["spec"].get("gatewayClassName") == "istio-waypoint":
            # istiod's waypoint Deployment <name> (K5.2): HBONE on 15008 and
            # Envoy's ports, out of ztunnel's capture (dataplane-mode none),
            # a mesh caller of the pods behind it.
            n = o["metadata"]["name"]
            pods.append(Pod(ns, n, {"gateway.networking.k8s.io/gateway-name": n,
                                    "gateway.networking.k8s.io/gateway-class-name": "istio-waypoint",
                                    "gateway.istio.io/managed": "istio.io-mesh-controller",
                                    "istio.io/dataplane-mode": "none"},
                            [HBONE, 15020, 15021, 15090], gateway=True))
        elif k == "HelmRelease" and o["metadata"]["name"] == "kube-prometheus-stack":
            pods.append(Pod(ns, "prometheus", {"app.kubernetes.io/name": "prometheus"}, [9090]))
            pods.append(Pod(ns, "kube-state-metrics", {"app.kubernetes.io/name": "kube-state-metrics"}, [8080]))
            pods.append(Pod(ns, "prometheus-operator", {"app": "kube-prometheus-stack-operator"}, [8080]))
    pods += [
        Pod("kube-system", "kube-dns", {"k8s-app": "kube-dns"}, [53, 9153]),
        Pod("flux-system", "source-controller", {"app": "source-controller"}, [8080]),
        Pod("cnpg-system", "cloudnative-pg", {"app.kubernetes.io/name": "cloudnative-pg"}, [8080, 9443]),
        Pod("strimzi-system", "strimzi-cluster-operator", {"strimzi.io/kind": "cluster-operator"}, [8080]),
    ]
    return pods


def workload_pods(objs):
    pods = []
    for o in objs:
        if o["kind"] not in ("Deployment", "StatefulSet", "DaemonSet", "Job"):
            continue
        t = o["spec"]["template"]
        ports = [p["containerPort"] for c in t["spec"]["containers"] for p in c.get("ports") or []]
        pods.append(Pod(o["metadata"]["namespace"], o["metadata"]["name"], t["metadata"].get("labels") or {}, ports))
    return pods


def meshed_namespaces():
    """The namespaces in the mesh: tenants labelled istio.io/dataplane-mode: ambient."""
    return {o["metadata"]["name"] for o in render(TENANTS) if o["kind"] == "Namespace"
            and (o["metadata"].get("labels") or {}).get("istio.io/dataplane-mode") == "ambient"}


def load_expected():
    with open(os.path.join(ROOT, "scripts/k8s/flows.yaml")) as f:
        doc = yaml.safe_load(f)
    out, each = [], []
    for e in doc["allow"]:
        for src in e["from"] if isinstance(e["from"], list) else [e["from"]]:
            for dst in e["to"] if isinstance(e["to"], list) else [e["to"]]:
                for port in e["ports"] if isinstance(e["ports"], list) else [e["ports"]]:
                    out.append((src, dst, port))
                    if e.get("each"):
                        each.append((src, dst, port))
    return out, each, doc["deny"], set(doc.get("mesh") or [])


def match(pattern, ident):
    return fnmatch.fnmatchcase(ident, pattern)


def check(name, dirs, expected, each, denials, mesh, verbose):
    objs = [o for d in dirs for o in render(d)]
    policies = [o for o in objs if o["kind"] == "NetworkPolicy"]
    for o in objs:
        if o["kind"] == "Kafka":
            policies += strimzi_policies(o, o["metadata"]["namespace"])
    pods = workload_pods(objs) + operator_pods(objs)
    pods += [Pod(z, "probe", {"app.kubernetes.io/name": "probe"}, [8080]) for z in sorted(ZONES)]
    # scripts/lib/runtime.sh rt_run: iam-api's one-off commands.
    pods.append(Pod("core", "iam-api-cli", {"app.kubernetes.io/name": "iam-api-cli"}, []))
    if "money-out" in {p.ns for p in pods}:
        pods.append(Pod("money-out", "money-out-check-load", {"app.kubernetes.io/name": "money-out-check-load"}, []))
    for p in pods:
        mode = p.labels.get("istio.io/dataplane-mode")
        p.meshed = not p.gateway and mode != "none" and (p.ns in mesh or mode == "ambient")
    pod_net = ipaddress.ip_network("10.244.0.0/16")
    errors = []
    for p in policies:  # the ipBlock shortcut in peer_matches
        for key, pk in (("ingress", "from"), ("egress", "to")):
            for r in p["spec"].get(key) or []:
                for peer in r.get(pk) or []:
                    if "ipBlock" in peer and ipaddress.ip_network(peer["ipBlock"]["cidr"]).overlaps(pod_net):
                        errors.append(f"{p['metadata']['namespace']}/{p['metadata']['name']}: ipBlock overlaps the pod network")
    addrs = [Addr(n, ip, ports) for n, (ip, ports) in ADDRESSES.items()]
    srcs, dsts = pods + [a for a in addrs if a.name in SOURCES], pods + [a for a in addrs if a.ports]
    flows = set()
    for s in srcs:
        for d in dsts:
            if s is d or not (s.ns in ZONES or d.ns in ZONES):
                continue
            for port in dst_ports(s, d):
                if allowed(policies, s, d, port):
                    flows.add((s.id, d.id, port))
    def listed(f):
        return any(match(a, f[0]) and match(b, f[1]) and (p == "*" or p == f[2]) for a, b, p in expected)

    for f in sorted(flows):
        if not listed(f):
            errors.append(f"unexpected flow {f[0]} -> {f[1]}:{f[2]}")
    # Each side on its own: a zone's ingress (or egress) that admits a flow
    # only the other side's policy blocks is one edit away from open, so it
    # must be a listed flow too.
    for s in srcs:
        for d in dsts:
            if s is d or not (s.ns in ZONES or d.ns in ZONES):
                continue
            for port in dst_ports(s, d):
                f = (s.id, d.id, port)
                if f in flows or listed(f):
                    continue
                w = wire(s, d, port)
                via = f" (HBONE {w})" if w != port else ""
                if isinstance(d, Pod) and d.ns in ZONES and isinstance(s, Pod) \
                        and allowed_side(policies, d, s, w, "Ingress"):
                    errors.append(f"{d.id} admits {s.id} on {port}{via} (only {s.id}'s egress blocks it)")
                if isinstance(s, Pod) and s.ns in ZONES and isinstance(d, Pod) \
                        and allowed_side(policies, s, d, w, "Egress"):
                    errors.append(f"{s.id} may reach {d.id}:{port}{via} (only {d.id}'s ingress blocks it)")
    # Every zone namespace denies by default (TRD §11.3), whatever else
    # selects its pods: the policy that keeps a namespace closed when another
    # one is deleted or narrowed.
    for z in sorted(ZONES & {x.ns for x in pods}):
        if not any(p["metadata"]["namespace"] == z and p["spec"].get("podSelector") in ({}, None)
                   and {"Ingress", "Egress"} <= set(p["spec"].get("policyTypes") or [])
                   and not p["spec"].get("ingress") and not p["spec"].get("egress")
                   for p in policies):
            errors.append(f"namespace {z}: no default-deny NetworkPolicy (podSelector {{}}, Ingress and Egress, no rules)")
    ids = {x.id for x in pods + addrs}
    for a, b, p in expected:
        if any(c in a + b for c in "*?[") or p == "*":
            continue
        if a in ids and b in ids and (a, b, p) not in flows:
            errors.append(f"missing flow {a} -> {b}:{p}")
    for a, b, p in each:  # a wildcard source that must hold for every zone pod it matches
        for x in pods:
            if x.ns in ZONES and match(a, x.id) and (x.id, b, p) not in flows:
                errors.append(f"missing flow {x.id} -> {b}:{p}")
    by_id = {x.id: x for x in pods + addrs}
    for row in denials:
        for a in row["from"]:
            for b in row["to"]:
                if a not in by_id or b not in by_id:
                    errors.append(f"negative test {a} -> {b}: no such endpoint")
                    continue
                for port in dst_ports(by_id[a], by_id[b]):
                    if allowed(policies, by_id[a], by_id[b], port):
                        errors.append(f"negative test ({row['row']}): {a} -> {b}:{port} is allowed")
    for e in errors:
        print(f"FAIL {name}: {e}")
    print(f"{'ok  ' if not errors else 'FAIL'} {name}: {len(policies)} NetworkPolicies, {len(pods)} pods "
          f"({sum(p.meshed for p in pods)} meshed, {sum(p.gateway for p in pods)} Gateways), "
          f"{len(flows)} flows allowed, {len(denials)} negative rows")
    if verbose:
        for f in sorted(flows):
            print(f"     {f[0]} -> {f[1]}:{f[2]}")
    return not errors


def main():
    verbose = "--verbose" in sys.argv[1:]
    expected, each, denials, want_mesh = load_expected()
    mesh = meshed_namespaces()
    ok = mesh == want_mesh
    print(f"{'ok  ' if ok else 'FAIL'} meshed namespaces: {', '.join(sorted(mesh)) or 'none'}"
          f"{'' if ok else ', want ' + (', '.join(sorted(want_mesh)) or 'none') + ' (flows.yaml mesh)'}")
    ok = all([check(n, d, expected, each, denials, mesh, verbose) for n, d in SETS.items()]) and ok
    print("netpol: OK" if ok else "netpol: FAIL")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
