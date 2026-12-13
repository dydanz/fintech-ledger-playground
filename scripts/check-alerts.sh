#!/usr/bin/env bash
# Checks the ledger observability wiring against a running stack (make up):
#   1. Grafana loaded the provisioned alert rules (ledger, money-out and iam);
#   2. every query in the ledger, money-out, iam-api and iam dashboards parses and runs on Loki;
#   3. every alert is quiet on a healthy stack, then goes Pending/Firing on
#      synthetic log lines pushed to Loki.
# Step 3 leaves those alerts firing for up to 10 minutes, so prefer a
# throwaway stack: docker compose -p alertcheck up -d --wait.
set -euo pipefail

GRAFANA="${GRAFANA_URL:-http://localhost:3000}"
LOKI="${LOKI_URL:-http://localhost:3100}"
AUTH="${GRAFANA_ADMIN_USER:-admin}:${GRAFANA_ADMIN_PASSWORD:-admin}"
DASHBOARDS=("$(dirname "$0")/../deploy/grafana/dashboards/ledger.json" "$(dirname "$0")/../deploy/grafana/dashboards/money-out.json" "$(dirname "$0")/../deploy/grafana/dashboards/iam-api.json" "$(dirname "$0")/../deploy/grafana/dashboards/iam.json")
RULES=(ledger-success-ratio ledger-outbox-lag ledger-stuck-pending ledger-fraud-freeze-failing ledger-reconcile-failure ledger-partitions-running-out ledger-archive-failing
  money-out-late-event money-out-core-mismatch money-out-recon-mismatch money-out-in-flight money-out-pin-unavailable
  money-out-sla-burn money-out-route-degraded money-out-single-route app-panic
  iam-audit-chain-broken iam-login-brute-force iam-login-ip-limited iam-privileged-grant iam-denied-spike)

fail() { echo "FAIL $*"; exit 1; }

rule_states() {
  curl -fsS -u "$AUTH" "$GRAFANA/api/prometheus/grafana/api/v1/rules" | python3 -c '
import sys, json
want = set(sys.argv[1:])
out = {}
for g in json.load(sys.stdin)["data"]["groups"]:
    for r in g["rules"]:
        uid = r.get("uid") or ""
        if uid in want:
            # A rule whose query or expression fails stays "inactive" with health "error": report it as error.
            out[uid] = "error" if r.get("health") == "error" else r.get("state", "?")
missing = "missing"
print(" ".join(f"{k}={out.get(k, missing)}" for k in sorted(want)))
' "${RULES[@]}"
}

# wait_states REGEX SECONDS: until no rule's state matches REGEX.
wait_states() {
  local bad=$1 deadline=$(( $(date +%s) + $2 ))
  while :; do
    states=$(rule_states) || fail "cannot read the rules' states"
    [[ -n "$states" ]] || fail "no rule states read"
    grep -qE "=($bad)( |$)" <<<"$states" || return 0
    (( $(date +%s) < deadline )) || return 1
    sleep 5
  done
}

# 1. Provisioned rules.
healthy=
for i in $(seq 1 30); do curl -fsS -u "$AUTH" "$GRAFANA/api/health" >/dev/null 2>&1 && { healthy=1; break; }; sleep 1; done
[[ -n "$healthy" ]] || fail "Grafana is not reachable at $GRAFANA (is the stack up?)"
# Rules added since Grafana started are only loaded by a reload.
"$(dirname "$0")/grafana-reload.sh" >/dev/null
ready=
for i in $(seq 1 60); do curl -fsS "$LOKI/ready" >/dev/null 2>&1 && { ready=1; break; }; sleep 1; done # Loki waits ~15s after start
[[ -n "$ready" ]] || fail "Loki is not ready at $LOKI"
rules_json=$(curl -fsS -u "$AUTH" "$GRAFANA/api/v1/provisioning/alert-rules") || fail "cannot list alert rules"
uids=$(python3 -c 'import sys,json; print(" ".join(sorted(r["uid"] for r in json.load(sys.stdin))))' <<<"$rules_json")
for uid in "${RULES[@]}"; do
  [[ " $uids " == *" $uid "* ]] || fail "rule $uid not provisioned (have: $uids)"
done
echo "ok   ${#RULES[@]} alert rules provisioned"

# 2. Dashboard queries run on Loki.
python3 - "$LOKI" "${DASHBOARDS[@]}" <<'PY'
import json, sys, time, urllib.parse, urllib.request
loki, dashes = sys.argv[1], sys.argv[2:]
n = 0
for p in [p for d in dashes for p in json.load(open(d))["panels"]]:
    for t in p.get("targets", []):
        q = urllib.parse.urlencode({"query": t["expr"], "start": int((time.time() - 3600) * 1e9),
                                    "end": int(time.time() * 1e9), "step": "60"})
        try:
            body = json.load(urllib.request.urlopen(f"{loki}/loki/api/v1/query_range?{q}", timeout=30))
        except urllib.error.HTTPError as e:
            sys.exit(f"FAIL panel {p['id']} ({p['title']}): {e.read().decode()[:300]}")
        if body.get("status") != "success":
            sys.exit(f"FAIL panel {p['id']} ({p['title']}): {body}")
        n += 1
print(f"ok   {n} dashboard queries run on Loki ({len(dashes)} dashboards)")
PY

# Baseline: on a healthy stack every rule settles to inactive (the outbox.lag
# heartbeat needs the relay up ~30 s). A rule that fires regardless would fail here.
wait_states "pending|firing|missing|nodata|error" 120 || fail "alerts not quiet on a healthy stack: $states (use a fresh stack)"
echo "ok   baseline: $states"

# 3. Synthetic lines that must trip each rule.
python3 - "$LOKI" <<'PY'
import json, sys, time, urllib.request
loki = sys.argv[1]
def line(**f):
    return json.dumps(dict({"timestamp": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "synthetic": True}, **f))
now = time.time_ns()
api, worker = [], []
for i in range(9):  # 1 of 10 valid writes is a 5xx: ratio 0.9 < 0.9999
    api.append(line(level="info", service="ledger-api", message="http_request", method="POST",
                    route="/internal/v1/accounts/:account_id/credits", status=201, latency_ms=3))
api.append(line(level="error", service="ledger-api", message="http_request", method="POST",
                route="/internal/v1/accounts/:account_id/credits", status=503, latency_ms=3))
worker.append(line(level="warn", service="ledger-worker", message="outbox lagging", event="outbox.lag",
                   outcome="success", pending=42, lag_ms=9000))
worker.append(line(level="warn", service="ledger-worker", message="stuck transaction recovered", event="ledger.recover",
                   outcome="success", reason="processing_timeout", status="FAILED"))
worker.append(line(level="error", service="ledger-worker", message="reconcile mismatch", event="ledger.reconcile",
                   outcome="failure", reason="balance_mismatch", mode="incremental", check=1, field="balance",
                   expected=100, actual=107, ledger_id="00000000-0000-0000-0000-000000000000"))
worker.append(line(level="error", service="ledger-worker", message="ledger partitions running out", event="ledger.partition",
                   outcome="failure", reason="insufficient_future_partitions", table="journal_entries", future_months=1))
worker.append(line(level="error", service="ledger-worker", message="archive step failed; partition kept", event="ledger.archive",
                   outcome="failure", reason="verify_failed", step="verify", table="journal_entries", month="2019-03"))
fraud = [line(level="error", service="fraud-engine", message="fraud freeze still failing, retrying", event="fraud.decision",
              outcome="failure", reason="freeze_call_failed", rule="topup_velocity")]
# Money-out, shaped like the code's own lines (service/dispatch.go, payout/results.go, payout/service.go, service/recon.go).
mom = [line(level="error", service="money-out-middleware", message="bank reports money moving on an attempt MOM had given up on",
            event="transfer.late_event", outcome="failure", reason="possible_double_payment", transfer_id="00000000-0000-0000-0000-000000000001",
            bank_middleware="bank-middleware-a", status="SUCCEEDED", parked=True),
       line(level="error", service="money-out-middleware", message="reconciliation exception", event="transfer.recon",
            outcome="failure", reason="bank_status_mismatch", check=1, transfer_id="00000000-0000-0000-0000-000000000002"),
       line(level="warn", service="money-out-middleware", message="deferred transfer reached its deadline; failed",
            event="transfer.defer", outcome="failure", reason="deadline", result_reason="RAIL_UNAVAILABLE", client_id="payments",
            service_class="instant", transfer_id="00000000-0000-0000-0000-000000000007"),
       # Orchestrator O6.1: a route's last change was to degraded (health.writeChange), and a class down to one route
       # (health.noteCoverage); both alerts go Pending at once (for: 15m, 5m).
       line(level="warn", service="money-out-middleware", message="route health changed", event="transfer.route_health",
            outcome="failure", reason="high_latency", bank_middleware="bank-middleware-a", rail="BIFAST", from_state="healthy",
            to_state="degraded", drained=False, p95_ms=9000),
       line(level="warn", service="money-out-middleware", message="service class has one route or none up in its hours",
            event="transfer.class_routes", outcome="failure", reason="single_route", service_class="instant", routes_up=1,
            routes_open=4, bank_middleware="bank-middleware-d", rail="BIFAST")]
for i in range(12):  # 12 instant transfers final in the last 5 min, every one later than target_p95: burn > 14x both windows
    mom.append(line(level="info", service="money-out-middleware", message="transfer state changed", event="transfer.state_change",
                    outcome="success", transfer_id=f"00000000-0000-0000-0001-{i:012d}", from_state="ACCEPTED", to_state="SUCCEEDED",
                    version=5, age_ms=180000, service_class="instant", sla_met=False))
payout = [line(level="error", service="payout-adapter", message="payout void refused by the core, retrying",
               event="payout.result_applied", outcome="failure", reason="void_refused", transfer_id="00000000-0000-0000-0000-000000000003"),
          line(level="error", service="payout-adapter", message="money in flight too long", event="payout.in_flight",
               outcome="failure", reason="too_old", currency="IDR", open=3, open_amount=6000000, oldest_age_s=18000, max_age="2h0m0s",
               count=2, amount=5000000, transfer_id="00000000-0000-0000-0000-000000000004")]
# Shaped like api.Recovery's line (any Gin service; iam-api here).
panic = [line(level="error", service="iam-api", message="panic recovered", event="app.panic", outcome="failure",
              panic="synthetic", stack="synthetic")]
# IAM, shaped like jobs.Verifier, service.AuthService.Login, admin.Service and guard.Guard's lines.
iam = [line(level="error", service="iam-api", message="audit chain broken", event="iam.audit_verify", outcome="failure",
            reason="chain_broken", id=42, **{"break": "hash_mismatch"}, from_id=0, last_id=41),
       line(level="info", service="iam-api", message="access changed", event="iam.change", outcome="success",
            action="group.member_added", target_type="user", target_id="00000000-0000-0000-0000-000000000005",
            actor="00000000-0000-0000-0000-000000000006", privileged=True)]
for i in range(51):  # > 50 bad-credential logins in 5 min
    iam.append(line(level="warn", service="iam-api", message="login failed", event="auth.login", outcome="denied",
                    reason="bad_password" if i % 2 else "unknown_email"))
for i in range(21):  # > 20 logins refused by the per-address limit in 5 min
    iam.append(line(level="warn", service="iam-api", message="login failed", event="auth.login", outcome="denied",
                    reason="ip_limited", failures=20))
guard = [line(level="warn", service="ledger-api", message="request refused", event="iam.authz", outcome="denied",
              reason="not_granted", access="ledger.account.read") for _ in range(101)]  # > 100 denials in 5 min
streams = []
for svc, lines in (("ledger-api", api), ("ledger-worker", worker), ("fraud-engine", fraud), ("money-out-middleware", mom), ("payout-adapter", payout), ("iam-api", panic + iam), ("ledger-api", guard)):
    for i, l in enumerate(lines):
        streams.append({"stream": {"service": svc, "level": json.loads(l)["level"], "synthetic": "true"},
                        "values": [[str(now + i), l]]})
req = urllib.request.Request(f"{loki}/loki/api/v1/push", json.dumps({"streams": streams}).encode(),
                             {"Content-Type": "application/json"})
urllib.request.urlopen(req, timeout=10)
print(f"ok   pushed {len(api) + len(worker) + len(fraud) + len(mom) + len(payout) + len(panic) + len(iam) + len(guard)} synthetic lines")
PY

wait_states "inactive|normal|missing|nodata|error" 150 || fail "alerts did not trip within 150s: $states"
echo "ok   alerts tripped: $states"
echo "all alert checks passed"
