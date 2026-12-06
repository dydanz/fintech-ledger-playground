#!/usr/bin/env python3
"""IAM M3.4 load check report (scripts/load/iam-check.sh).

  iam-check-report.py server LOG ROUTE   server-side latency of the measured
                                         requests (User-Agent iam-load/measure)
                                         on ROUTE, from an access log, as JSON
  iam-check-report.py compare OUT        the base/head comparison and the
                                         plan's pass bar, from OUT/{base,head}

The pass bar (Development Plan - IAM, Task M3.4, Step 2), on server-side p99:
  login: head p99 <= base p99 + 10 ms (the audit chain lock)
  ledger read: head p99 - base p99 < 1 ms (the guard)
"""
import json
import math
import os
import sys

LOGIN_BAR_MS = 10.0
READ_BAR_MS = 1.0


def pct(sorted_vals, p):
    """Nearest-rank percentile of an ascending list."""
    if not sorted_vals:
        return None
    k = max(1, math.ceil(p / 100 * len(sorted_vals)))
    return sorted_vals[k - 1]


def server(log, route):
    lat, status, skipped = [], {}, 0
    with open(log, encoding="utf-8", errors="replace") as f:
        for line in f:
            line = line.strip()
            i = line.find("{")
            if i < 0:
                continue
            try:
                r = json.loads(line[i:])
            except ValueError:
                skipped += 1
                continue
            if r.get("message") != "http_request" or r.get("user_agent") != "iam-load/measure":
                continue
            if r.get("route") != route:
                continue
            s = str(r.get("status"))
            status[s] = status.get(s, 0) + 1
            lat.append(float(r["latency_ms"]))
    lat.sort()
    out = {"route": route, "count": len(lat), "status": status, "unparsed_lines": skipped}
    for name, p in (("p50", 50), ("p90", 90), ("p95", 95), ("p99", 99)):
        out[name] = pct(lat, p)
    out["max"] = lat[-1] if lat else None
    out["avg"] = round(sum(lat) / len(lat), 3) if lat else None
    json.dump(out, sys.stdout, indent=2)
    print()


def load(path):
    try:
        with open(path, encoding="utf-8") as f:
            return json.load(f)
    except (OSError, ValueError):
        return None


def k6(summary, name):
    """Client-side figures from a k6 --summary-export file."""
    if not summary:
        return {}
    m = summary.get("metrics", {})
    d = m.get(f"http_req_duration{{name:{name}}}", {})
    failed = m.get(f"http_req_failed{{name:{name}}}", {})
    dropped = m.get("dropped_iterations", {}).get("count", 0)
    iters = m.get("iterations", {})
    return {
        "p50": d.get("med"), "p95": d.get("p(95)"), "p99": d.get("p(99)"), "max": d.get("max"),
        "failed_rate": failed.get("value", failed.get("rate")),
        "iterations": iters.get("count"), "dropped": dropped,
    }


def fmt(v, unit=" ms"):
    if v is None:
        return "n/a"
    if isinstance(v, float):
        return f"{v:.2f}{unit}"
    return f"{v}{unit}"


def compare(out):
    rows = []
    verdicts = []
    checks = (
        ("Login", "login", "server-login.json", "login-summary.json", LOGIN_BAR_MS,
         lambda b, h: h <= b + LOGIN_BAR_MS, f"head p99 <= base p99 + {LOGIN_BAR_MS:g} ms"),
        ("Ledger read", "account", "server-account.json", "read-summary.json", READ_BAR_MS,
         lambda b, h: h - b < READ_BAR_MS, f"head p99 - base p99 < {READ_BAR_MS:g} ms"),
    )
    for label, name, sfile, kfile, _, ok, bar in checks:
        s = {v: load(os.path.join(out, v, sfile)) for v in ("base", "head")}
        c = {v: k6(load(os.path.join(out, v, kfile)), name) for v in ("base", "head")}
        for v in ("base", "head"):
            sv, cv = s[v] or {}, c[v]
            rows.append(
                f"| {label} | {v} | {sv.get('count', 'n/a')} | {fmt(sv.get('p50'))} | {fmt(sv.get('p99'))} | "
                f"{fmt(sv.get('max'))} | {fmt(cv.get('p50'))} | {fmt(cv.get('p99'))} | "
                f"{cv.get('iterations', 'n/a')} | {cv.get('dropped', 'n/a')} | {fmt(cv.get('failed_rate'), '')} |"
            )
        b, h = (s["base"] or {}).get("p99"), (s["head"] or {}).get("p99")
        if b is None or h is None:
            verdicts.append(f"{label}: ⚠️ NOT RUN (missing server-side p99: base {fmt(b)}, head {fmt(h)})")
        else:
            res = "✅ PASS" if ok(b, h) else "❌ FAIL"
            verdicts.append(f"{label}: {res}: server p99 base {fmt(b)}, head {fmt(h)}, "
                            f"delta {h - b:+.2f} ms (bar: {bar})")
    print("| Check | Code | Measured (server) | Server p50 | Server p99 | Server max "
          "| k6 p50 | k6 p99 | Sent (k6) | Dropped | Failed |")
    print("| :--- | :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
    print("\n".join(rows))
    print()
    print("\n".join(verdicts))


def main(argv):
    if len(argv) == 4 and argv[1] == "server":
        server(argv[2], argv[3])
    elif len(argv) == 3 and argv[1] == "compare":
        compare(argv[2])
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main(sys.argv)
