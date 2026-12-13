#!/usr/bin/env python3
"""Orchestrator O1.5 baseline report: load-results/money-out-<run>/report.md.

Reads only what money-out-baseline.sh saved per scenario (window.json,
sla.json, routes-health.json, k6.txt) and prints Markdown: per scenario and
class, SLI-1 to SLI-5 as GET /sla computed them, the routes each class used,
and the routes' health at the end of the scenario. No number is made up: a
value MOM didn't give is shown as "–".
"""
import json
import os
import re
import sys


def load(path, default=None):
    try:
        with open(path) as f:
            return json.load(f)
    except (OSError, ValueError):
        return default


def ms(v):
    if v is None:
        return "–"
    return f"{v / 1000:.1f} s" if v >= 1000 else f"{v:.0f} ms"


def pct(v):
    return "–" if v is None else f"{v * 100:.1f} %"


def money(v):
    """An amount in IDR minor units (exponent 0: rupiah)."""
    return "–" if v is None else f"{v:,.0f} IDR"


def k6_line(path):
    """The payouts k6 sent and how many were accepted, from its summary's check line."""
    try:
        text = open(path).read()
    except OSError:
        return "–"
    m = re.search(r"checks_succeeded\.*:\s*[\d.]+%\s+(\d+) out of (\d+)", text)
    return f"{m.group(2)} payouts, {m.group(1)} accepted (201)" if m else "– (no k6 summary)"


def main(out):
    env = open(os.path.join(out, "env.txt")).read() if os.path.exists(os.path.join(out, "env.txt")) else ""
    print(f"# Money-out orchestrator baseline: run {os.path.basename(out).removeprefix('money-out-')}\n")
    print("```\n" + env.strip() + "\n```\n")
    scenarios = sorted((d for d in os.listdir(out) if os.path.exists(os.path.join(out, d, "window.json"))),
                       key=lambda d: load(os.path.join(out, d, "window.json"))["from"])
    print("## SLIs per scenario and class (GET /sla)\n")
    print("| Scenario | Class | Transfers | Terminal | Decision p50 / p99 | Final p50 / p95 / p99 | SLI-2 met | SLI-3 success | SLI-4 ambiguity | SLI-5 cost efficiency | Avg cost | Single bank |")
    print("| :--- | :--- | ---: | ---: | :--- | :--- | ---: | ---: | ---: | ---: | ---: | :--- |")
    for s in scenarios:
        sla = load(os.path.join(out, s, "sla.json"), {"classes": []})
        for c in sla.get("classes", []):
            print(f"| {s} | {c['service_class']} | {c['transfers']} | {c['terminal']} | "
                  f"{ms(c.get('decision_p50_ms'))} / {ms(c.get('decision_p99_ms'))} | "
                  f"{ms(c.get('final_p50_ms'))} / {ms(c.get('final_p95_ms'))} / {ms(c.get('final_p99_ms'))} | "
                  f"{pct(c.get('attainment'))} ({c.get('met', 0)}/{c.get('with_target', 0)}) | {pct(c.get('success_ratio'))} | "
                  f"{pct(c.get('ambiguity_ratio'))} ({c.get('reviewed', 0)}) | {pct(c.get('cost_efficiency'))} ({c.get('costed', 0)}) | "
                  f"{money(c.get('avg_cost'))} | {c.get('single_bank_middleware') or '–'} |")
    print("\n## Routes used per scenario and class (attempts, succeeded)\n")
    print("| Scenario | Class | Route | Attempts | Succeeded | Share of the class's attempts |")
    print("| :--- | :--- | :--- | ---: | ---: | ---: |")
    for s in scenarios:
        sla = load(os.path.join(out, s, "sla.json"), {"classes": []})
        for c in sla.get("classes", []):
            total = sum(r["attempts"] for r in c.get("routes", [])) or 1
            for r in c.get("routes", []):
                print(f"| {s} | {c['service_class']} | {r['bank_middleware']} {r['rail']} | {r['attempts']} | {r['succeeded']} | "
                      f"{r['attempts'] / total * 100:.1f} % |")
    print("\n## Route health at the end of each scenario (GET /routes/health, window)\n")
    print("| Scenario | Route | State | Reason | Breaker | Calls | Success | Unknown | First answer p95 |")
    print("| :--- | :--- | :--- | :--- | :--- | ---: | ---: | ---: | :--- |")
    for s in scenarios:
        h = load(os.path.join(out, s, "routes-health.json"), {"routes": []})
        for r in h.get("routes", []):
            w = r.get("window") or {}
            if not w.get("calls"):
                continue
            print(f"| {s} | {r['bank_middleware']} {r['rail']} | {r['state']} | {r.get('state_reason') or '–'} | {r['breaker']} | "
                  f"{w['calls']} | {pct(w.get('success_rate'))} | {pct(w.get('unknown_rate'))} | {ms(w.get('first_answer_p95_ms'))} |")
    print("\n## Load (k6, payout requests)\n")
    print("| Scenario | Window (UTC) | k6 exit | Payouts |")
    print("| :--- | :--- | ---: | :--- |")
    for s in scenarios:
        w = load(os.path.join(out, s, "window.json"))
        print(f"| {s} | {w['from']} to {w['to']} | {w['k6_exit']} | {k6_line(os.path.join(out, s, 'k6.txt'))} |")


if __name__ == "__main__":
    main(sys.argv[1])
