#!/usr/bin/env python3
"""Compare two event sets from scripts/observability-events.sh (platform task
K3.8, step 2): after the same smokes, compose and kind must log the same
(service, event, level) triples for the services both run. Counts may differ
(retries, timing); the set may not.

usage: observability-events-diff.py COMPOSE.tsv KIND.tsv [SERVICE ...]
(default services: the five both stacks run by default)
Exits 1 on any triple found on one side only, except those in ONE_SIDE,
which a check that runs on one stack alone causes, and which must then be
found on that side, and those in MAY_ONE_SIDE, which may be found on their
side alone.
"""
import csv
import sys

DEFAULT = ["iam-api", "ledger-api", "ledger-worker", "fraud-engine", "ledger-console"]

# (service, event, level) -> (the side it is logged on alone, why)
ONE_SIDE = {
    ("ledger-console", "console.access", "warn"): (
        "kind", "scripts/k8s/smoke.sh checks the console refuses the ops Gateway's host"),
}

# (service, event, level) -> (the side it may be logged on alone, why): like
# ONE_SIDE, but its absence is fine too (it depends on timing).
MAY_ONE_SIDE = {
    ("ledger-worker", "outbox.publish", "warn"): (
        "kind", "leader-once force-deletes the relay's leader, and in the mesh istio-cni takes the pod "
                "out of ztunnel on the delete, before its process is killed: the relay may log its "
                "Postgres connection reset and DNS failing (K5.1)"),
    ("ledger-worker", "app.leader", "warn"): (
        "kind", "the same force-delete: the killed leader may log connection_lost for its job locks' "
                "Postgres connections, reset within ~0.1 s of the delete, before its process is killed"),
}


def load(path, services):
    with open(path) as f:
        return {(r["service"], r["event"], r["level"]): int(r["count"])
                for r in csv.DictReader(f, delimiter="\t") if r["service"] in services}


def main(argv):
    if len(argv) < 2:
        sys.exit(__doc__)
    services = set(argv[2:] or DEFAULT)
    compose, kind = load(argv[0], services), load(argv[1], services)
    keys = sorted(set(compose) | set(kind))
    print(f"{'SERVICE':16} {'EVENT':28} {'LEVEL':6} {'COMPOSE':>8} {'KIND':>8}")
    sides = {"compose": compose, "kind": kind}
    only = []
    for k in keys:
        mark = ""
        if (k in compose) != (k in kind):
            side = "compose" if k in compose else "kind"
            expected = ONE_SIDE.get(k) or MAY_ONE_SIDE.get(k)
            if expected and expected[0] == side:
                mark = f"   (on {side} only, {'expected' if k in ONE_SIDE else 'allowed'}: {expected[1]})"
            else:
                mark = "   <- one side only"
                only.append(k)
        print(f"{k[0]:16} {k[1]:28} {k[2]:6} {compose.get(k, '-'):>8} {kind.get(k, '-'):>8}{mark}")
    for k, (side, why) in sorted(ONE_SIDE.items()):
        if k[0] in services and k not in sides[side]:
            print(f"   <- {' '.join(k)} missing on {side}, where {why}")
            only.append(k)
    print(f"{len(keys)} (service, event, level) triples over {', '.join(sorted(services))}; "
          f"{len(only)} unexpected on one side only")
    if not compose or not kind:
        print("events-diff: FAIL (an empty set)")
        return 1
    if only:
        print("events-diff: FAIL")
        return 1
    print("events-diff: OK")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
