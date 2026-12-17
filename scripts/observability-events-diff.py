#!/usr/bin/env python3
"""Compare two event sets from scripts/observability-events.sh (platform task
K3.8, step 2): after the same smokes, compose and kind must log the same
(service, event, level) triples for the services both run. Counts may differ
(retries, timing); the set may not.

usage: observability-events-diff.py COMPOSE.tsv KIND.tsv [SERVICE ...]
(default services: the five both stacks run by default)
Exits 1 on any triple found on one side only.
"""
import csv
import sys

DEFAULT = ["iam-api", "ledger-api", "ledger-worker", "fraud-engine", "ledger-console"]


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
    for k in keys:
        mark = "" if k in compose and k in kind else "   <- one side only"
        print(f"{k[0]:16} {k[1]:28} {k[2]:6} {compose.get(k, '-'):>8} {kind.get(k, '-'):>8}{mark}")
    only = [k for k in keys if (k in compose) != (k in kind)]
    print(f"{len(keys)} (service, event, level) triples over {', '.join(sorted(services))}; "
          f"{len(only)} on one side only")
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
