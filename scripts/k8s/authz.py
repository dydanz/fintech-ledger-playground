#!/usr/bin/env python3
"""Who may call what, from the rendered AuthorizationPolicies (TRD §12.3;
plan task K5.2).

Renders what Flux applies on the kind clusters (netpol.py's sets: the local
and the ci overlays, the platform's folders) and checks:

- each namespace with a waypoint (a Gateway of GatewayClass istio-waypoint)
  is labelled istio.io/use-waypoint with its name (platform/clusters/local/
  tenants) and has the policy waypoint-only: no targetRefs (ztunnel's, layer
  4), ALLOW from the waypoint's identity alone;
- every other AuthorizationPolicy is ALLOW, has no selector, and targets
  Services (targetRefs) of a namespace with a waypoint, or ServiceEntries
  bound to a waypoint, which exist: a policy the waypoint doesn't apply
  protects nothing;
- the egress gateway (K5.3): a waypoint its namespace doesn't use (edge's
  `egress`) is there for ServiceEntries: each ServiceEntry is MESH_EXTERNAL
  and labelled istio.io/use-waypoint with a waypoint of its namespace (else
  ztunnel sends the call straight out, past every policy), each such
  waypoint has a ServiceEntry, and each ServiceEntry is the target of a
  policy (else any meshed pod reaches that bank);
- every rule names its callers by principal (cluster.local/ns/<ns>/sa/<sa>),
  no wildcard, of a ServiceAccount that exists (rendered, a Gateway's Envoy
  <gateway>-istio, a waypoint, or a namespace's default), and nothing else
  in `from`: a rule without one allows anyone;
- every Service in a namespace with a waypoint is the target of a policy
  (without one, every caller that reaches the waypoint gets through), not
  counting a test client's (label app.kubernetes.io/component: test-client,
  the local overlay's load client): without the test, the Service would be
  open;
- a Service an Istio Gateway routes to carries istio.io/ingress-use-waypoint
  "true" (else the Gateway goes around the waypoint, and waypoint-only
  refuses it);
- every row of scripts/k8s/authz.yaml gets what it wants. A row `via: pod`
  goes around the waypoint: only the waypoint's identity passes
  waypoint-only. A row's target is a Service, or a ServiceEntry by name. A
  row whose caller or target the set doesn't render is skipped.

Paths as Istio matches them, without the query: exact, a prefix `x*`, a
suffix `*x`, `*`, and templates with {*} (one segment) and {**} (the rest).

Usage: authz.py [--verbose]
Needs kustomize on PATH (or $KUSTOMIZE) and PyYAML.
"""
import os
import re
import sys

import yaml

from netpol import ROOT, SETS, TENANTS, render

PRINCIPAL = re.compile(r"^cluster\.local/ns/([a-z0-9-]+)/sa/([a-z0-9-]+)$")


def path_matches(pattern, path):
    if "{" in pattern:
        rx = re.escape(pattern).replace(re.escape("{**}"), ".+").replace(re.escape("{*}"), "[^/]+")
        return re.fullmatch(rx, path) is not None
    if pattern == "*":
        return True
    if pattern.endswith("*"):
        return path.startswith(pattern[:-1])
    if pattern.startswith("*"):
        return path.endswith(pattern[1:])
    return path == pattern


def operation_matches(op, method, path):
    if op.get("methods") and method not in op["methods"]:
        return False
    if op.get("notMethods") and method in op["notMethods"]:
        return False
    if op.get("paths") and not any(path_matches(p, path) for p in op["paths"]):
        return False
    if op.get("notPaths") and any(path_matches(p, path) for p in op["notPaths"]):
        return False
    return True


def rule_matches(rule, principal, method, path):
    if not any(principal in (f.get("source") or {}).get("principals", []) for f in rule.get("from") or []):
        return False
    tos = rule.get("to") or []
    return not tos or any(operation_matches(t.get("operation") or {}, method, path) for t in tos)


def allowed(policies, principal, method, path):
    """ALLOW policies only (checked): no policy allows all; else any rule."""
    if not policies:
        return True
    return any(rule_matches(r, principal, method, path) for p in policies for r in p["spec"].get("rules") or [])


def targets(pol):
    return [(t.get("kind"), t.get("group", ""), t.get("name")) for t in pol["spec"].get("targetRefs") or []]


def check(name, dirs, rows, ns_labels, verbose):
    objs = [o for d in dirs for o in render(d)]
    errors = []
    services = {(o["metadata"]["namespace"], o["metadata"]["name"]): o for o in objs if o["kind"] == "Service"}
    accounts = {(o["metadata"]["namespace"], o["metadata"]["name"]) for o in objs if o["kind"] == "ServiceAccount"}
    entries = {(o["metadata"]["namespace"], o["metadata"]["name"]): o for o in objs if o["kind"] == "ServiceEntry"}
    waypoints, gateways, egress = {}, {}, set()
    for o in objs:
        if o["kind"] != "Gateway":
            continue
        ns, n, cls = o["metadata"]["namespace"], o["metadata"]["name"], o["spec"].get("gatewayClassName")
        if cls == "istio-waypoint":
            accounts.add((ns, n))
            # A waypoint for ServiceEntries (the egress gateway, K5.3), or
            # its namespace's (K5.2).
            if any(ens == ns and (e["metadata"].get("labels") or {}).get("istio.io/use-waypoint") == n
                   for (ens, _), e in entries.items()):
                egress.add((ns, n))
            else:
                waypoints[ns] = n
        elif cls == "istio":
            gateways[(ns, n)] = o
            accounts.add((ns, f"{n}-istio"))
    namespaces = {o["metadata"]["namespace"] for o in objs if o["metadata"].get("namespace")}
    accounts |= {(ns, "default") for ns in namespaces}
    policies = [o for o in objs if o["kind"] == "AuthorizationPolicy"]

    for ns, wp in sorted(waypoints.items()):
        got = (ns_labels.get(ns) or {}).get("istio.io/use-waypoint")
        if got != wp:
            errors.append(f"namespace {ns}: label istio.io/use-waypoint is {got!r}, want {wp!r} (its waypoint)")
        l4 = [p for p in policies if p["metadata"]["namespace"] == ns and not targets(p) and not p["spec"].get("selector")]
        want = [{"from": [{"source": {"principals": [f"cluster.local/ns/{ns}/sa/{wp}"]}}]}]
        if len(l4) != 1 or l4[0]["spec"].get("action", "ALLOW") != "ALLOW" or l4[0]["spec"].get("rules") != want:
            errors.append(f"namespace {ns}: want one policy without targetRefs, ALLOW from its waypoint "
                          f"{ns}/{wp} only (waypoint-only); found {[p['metadata']['name'] for p in l4]}")

    for (ns, en), e in sorted(entries.items()):
        wp = (e["metadata"].get("labels") or {}).get("istio.io/use-waypoint")
        if e["spec"].get("location") != "MESH_EXTERNAL":
            errors.append(f"ServiceEntry {ns}/{en}: location {e['spec'].get('location')}, want MESH_EXTERNAL")
        if (ns, wp) not in egress:
            errors.append(f"ServiceEntry {ns}/{en}: istio.io/use-waypoint {wp!r} isn't a waypoint of {ns}, so "
                          f"ztunnel sends its calls straight out, past every policy")

    by_service, covered = {}, set()
    for p in policies:
        ns, pn = p["metadata"]["namespace"], p["metadata"]["name"]
        spec = p["spec"]
        where = f"AuthorizationPolicy {ns}/{pn}"
        if spec.get("action", "ALLOW") != "ALLOW":
            errors.append(f"{where}: action {spec['action']}, only ALLOW is used")
        if spec.get("selector"):
            errors.append(f"{where}: a selector (the waypoint applies targetRefs only)")
        refs = targets(p)
        if not refs and ns not in waypoints:
            errors.append(f"{where}: no targetRefs, in a namespace without a waypoint")
        for kind, group, tn in refs:
            if kind == "ServiceEntry" and group == "networking.istio.io":
                e = entries.get((ns, tn))
                if e is None:
                    errors.append(f"{where}: targets ServiceEntry {ns}/{tn}, which isn't rendered")
                elif (ns, (e["metadata"].get("labels") or {}).get("istio.io/use-waypoint")) not in egress:
                    errors.append(f"{where}: targets ServiceEntry {ns}/{tn}, which no waypoint applies it to")
                else:
                    by_service.setdefault((ns, tn), []).append(p)
                    covered.add((ns, tn))
            elif kind != "Service" or group != "":
                errors.append(f"{where}: targets {kind}.{group}/{tn}, want Services or ServiceEntries")
            elif (ns, tn) not in services:
                errors.append(f"{where}: targets Service {ns}/{tn}, which isn't rendered")
            elif ns not in waypoints:
                errors.append(f"{where}: targets Service {ns}/{tn}, whose namespace has no waypoint to apply it")
            else:
                by_service.setdefault((ns, tn), []).append(p)
                if (p["metadata"].get("labels") or {}).get("app.kubernetes.io/component") != "test-client":
                    covered.add((ns, tn))
        for i, r in enumerate(spec.get("rules") or []):
            froms = r.get("from") or []
            if not froms:
                errors.append(f"{where}: rule {i} has no `from`: it allows any caller")
            for f in froms:
                src = f.get("source") or {}
                if set(src) != {"principals"} or not src["principals"]:
                    errors.append(f"{where}: rule {i}: callers by principals only, got {sorted(src)}")
                for pr in src.get("principals") or []:
                    m = PRINCIPAL.match(pr)
                    if not m:
                        errors.append(f"{where}: rule {i}: principal {pr!r} isn't cluster.local/ns/<ns>/sa/<sa>")
                    elif (m.group(1), m.group(2)) not in accounts:
                        errors.append(f"{where}: rule {i}: no ServiceAccount {m.group(1)}/{m.group(2)}")
            if r.get("when"):
                errors.append(f"{where}: rule {i}: `when` isn't checked here; add it to authz.py first")

    for (ns, en) in sorted(entries):
        if (ns, en) not in covered:
            errors.append(f"ServiceEntry {ns}/{en}: no AuthorizationPolicy targets it, so any meshed pod "
                          f"reaches it through the waypoint")
    for (ns, wp) in sorted(egress):
        if not any(k[0] == ns for k in covered if k in entries):
            errors.append(f"waypoint {ns}/{wp}: no policy on its ServiceEntries")
    for (ns, sn) in sorted(services):
        if ns in waypoints and (ns, sn) not in covered:
            errors.append(f"Service {ns}/{sn}: no AuthorizationPolicy but a test client's targets it, so every "
                          f"caller that reaches the waypoint gets through")
    for o in objs:
        if o["kind"] != "HTTPRoute":
            continue
        rns = o["metadata"]["namespace"]
        if not any((pr.get("namespace", rns), pr["name"]) in gateways for pr in o["spec"].get("parentRefs") or []):
            continue
        for rule in o["spec"].get("rules") or []:
            for b in rule.get("backendRefs") or []:
                key = (b.get("namespace", rns), b["name"])
                svc = services.get(key)
                if svc and key[0] in waypoints and \
                        (svc["metadata"].get("labels") or {}).get("istio.io/ingress-use-waypoint") != "true":
                    errors.append(f"Service {key[0]}/{key[1]}: an Istio Gateway routes to it (HTTPRoute "
                                  f"{rns}/{o['metadata']['name']}) without istio.io/ingress-use-waypoint \"true\"")

    done = skipped = 0
    lines = []
    for row in rows:
        cns, csa = row["as"].split("/")
        sns, rest = row["to"].split("/")
        sname = rest.split(":")[0]
        if (cns, csa) not in accounts or ((sns, sname) not in services and (sns, sname) not in entries):
            skipped += 1
            lines.append(f"     skip {row['as']} -> {row['to']}: not in this set")
            continue
        principal = f"cluster.local/ns/{cns}/sa/{csa}"
        if row.get("via", "service") == "pod":
            ok = principal == f"cluster.local/ns/{sns}/sa/{waypoints.get(sns)}"
        else:
            ok = allowed(by_service.get((sns, sname), []), principal, row["method"], row["path"])
        got = "allow" if ok else "deny"
        done += 1
        desc = f"{row['as']} -> {row['to']}{' (pod)' if row.get('via') == 'pod' else ''} {row['method']} {row['path']}"
        if got != row["want"]:
            errors.append(f"{desc}: {got}, want {row['want']}")
        lines.append(f"     {got:5} {desc}")
    for e in errors:
        print(f"FAIL {name}: {e}")
    print(f"{'ok  ' if not errors else 'FAIL'} {name}: {len(policies)} AuthorizationPolicies, waypoints in "
          f"{', '.join(sorted(waypoints)) or 'none'}, egress {', '.join(f'{a}/{b}' for a, b in sorted(egress)) or 'none'}, "
          f"{len(covered)} Services and ServiceEntries covered, "
          f"{done} calls as authz.yaml wants them ({skipped} skipped)")
    if verbose:
        print("\n".join(lines))
    return not errors


def main():
    verbose = "--verbose" in sys.argv[1:]
    with open(os.path.join(ROOT, "scripts/k8s/authz.yaml")) as f:
        rows = yaml.safe_load(f)["rows"]
    ns_labels = {o["metadata"]["name"]: o["metadata"].get("labels") or {}
                 for o in render(TENANTS) if o["kind"] == "Namespace"}
    ok = all([check(n, d, rows, ns_labels, verbose) for n, d in SETS.items()])
    print("authz: OK" if ok else "authz: FAIL")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
