#!/usr/bin/env bash
# End-to-end smoke test of the web console's API against a running stack
# (make up): register -> login -> open account -> top up -> balance ->
# refusals -> four top-ups freeze the account (the real fraud rule) ->
# a spend on a frozen account is refused -> the ops screens (D§9): refused
# without the operations group; with it, the top-up is on the Monitor, labelled
# normal, and the freezing top-up's timeline shows the fraud decision ->
# removed from the group, refused again.
# Everything goes through ledger-console, the way the browser does, the IAM
# changes included (IAM M4.6): a super admin creates a group, adds the user
# to operations and removes them again through /console/api/iam/*, with
# reasons, and the audit log has them. The user's own token works for the
# ops screens on the very next request; nobody logs in again.
# The admin comes from scripts/lib/smoke-admin.sh (IAM_ADMIN_EMAIL and
# IAM_ADMIN_PASSWORD, or a throwaway super admin bootstrapped on a fresh
# stack and shared with smoke-iam). Run it from the repo, with the stack's
# COMPOSE_PROJECT_NAME; SMOKE_RUNTIME=k8s runs it against the current kubectl
# context instead (make k8s-smoke).
set -euo pipefail

BASE="${CONSOLE_URL:-http://localhost:8090}/console/api"
EMAIL="console-smoke+$(date +%s)@example.com"
PASS="console-smoke-123"
BODY=$(mktemp)
trap 'rm -f "$BODY"' EXIT

req() { curl -sS -o "$BODY" -w '%{http_code}' "$@"; }
field() { # $1 a dotted path into the last JSON body, e.g. account.ledgers.0.balance
  python3 -c 'import json, sys
d = json.load(open(sys.argv[1]))
for k in sys.argv[2].split("."):
    d = d[int(k)] if k.isdigit() else d[k]
print(d)' "$BODY" "$1"
}
expect() {
  local want=$1 got=$2 step=$3
  if [[ "$got" != "$want" ]]; then
    echo "FAIL $step: want $want got $got"; cat "$BODY"; echo; exit 1
  fi
  echo "ok   $step ($got)"
}
key() { python3 -c 'import uuid; print(uuid.uuid4())'; }
money() { # $1 credit|debit, $2 amount
  local body='{"amount":'"$2"'}'
  req -X POST "$BASE/me/$1" -H "Authorization: Bearer $TOKEN" -H "Idempotency-Key: $(key)" \
    -H 'Content-Type: application/json' -d "$body"
}

# Bodies go in variables: inside "$( )" bash would brace-expand {a,b}.
CREDS='{"email":"'"$EMAIL"'","password":"'"$PASS"'"}'
code=$(req -X POST "$BASE/auth/register" -H 'Content-Type: application/json' -d "$CREDS"); expect 201 "$code" register
code=$(req -X POST "$BASE/auth/login" -H 'Content-Type: application/json' -d "$CREDS"); expect 200 "$code" login
TOKEN=$(field access_token)

expect 404 "$(req "$BASE/me/account" -H "Authorization: Bearer $TOKEN")" "no account yet"
expect 201 "$(req -X POST "$BASE/me/open" -H "Authorization: Bearer $TOKEN")" "open account"
ACCOUNT=$(field account.id)
# The same key per user: ledger-api replays the first answer (same 201, same account).
expect 201 "$(req -X POST "$BASE/me/open" -H "Authorization: Bearer $TOKEN")" "open again (idempotent replay)"
[[ "$(field account.id)" == "$ACCOUNT" ]] || { echo "FAIL open again: a different account"; exit 1; }
echo "ok   open again returns the same account"

expect 201 "$(money credit 50000)" "top up 50,000"
TOPUP=$(field transaction.id)
expect 200 "$(req "$BASE/me/account" -H "Authorization: Bearer $TOKEN")" "read account"
bal=$(field account.ledgers.0.balance)
[[ "$bal" == 50000 ]] || { echo "FAIL balance: want 50000 got $bal"; exit 1; }
echo "ok   balance is 50,000"

expect 400 "$(money debit 1000001)" "spend above the demo cap refused"
expect 422 "$(money debit 60000)" "overdraw refused"
[[ "$(field error.code)" == insufficient_funds ]] && echo "ok   refusal is insufficient_funds"

# The fraud rule freezes after more than 3 top-ups in 5 minutes (the default
# FRAUD_TOPUP_MAX=3; make load-up raises it, so run this on make up).
for i in 2 3 4; do expect 201 "$(money credit 1000)" "top up $i"; done
FREEZER=$(field transaction.id) # the 4th: over the limit
status=
for _ in $(seq 1 20); do
  req "$BASE/me/account" -H "Authorization: Bearer $TOKEN" >/dev/null
  status=$(field account.status)
  [[ "$status" == FROZEN ]] && break
  sleep 0.5
done
[[ "$status" == FROZEN ]] || { echo "FAIL account not frozen within 10 s (status $status)"; exit 1; }
echo "ok   account frozen by the fraud engine after 4 top-ups"
expect 422 "$(money debit 100)" "spend on a frozen account refused"
[[ "$(field error.code)" == account_frozen ]] && echo "ok   refusal is account_frozen"

expect 200 "$(req "$BASE/me/transactions?limit=10" -H "Authorization: Bearer $TOKEN")" "history"
n=$(python3 -c 'import json,sys; print(len(json.load(open(sys.argv[1]))["transactions"]))' "$BODY")
echo "ok   history has $n transactions"

# The ops screens need the ops access (group operations).
expect 403 "$(req "$BASE/ops/monitor" -H "Authorization: Bearer $TOKEN")" "Monitor without ops access refused"
[[ "$(field error.code)" == forbidden ]] && echo "ok   refusal is forbidden"

# A super admin, through the console's IAM relay.
can_login() { # $1 email, $2 password: does it log in?
  local creds
  creds=$(python3 -c 'import json, sys; print(json.dumps({"email": sys.argv[1], "password": sys.argv[2]}))' "$1" "$2")
  [[ "$(req -X POST "$BASE/auth/login" -H 'Content-Type: application/json' -d "$creds")" == 200 ]]
}
# shellcheck source=lib/runtime.sh
source "$(dirname "$0")/lib/runtime.sh"
# shellcheck source=lib/smoke-admin.sh
source "$(dirname "$0")/lib/smoke-admin.sh"
smoke_admin smoke-console can_login
can_login "$ADMIN_EMAIL" "$ADMIN_PASS" || { echo "FAIL admin login"; exit 1; }
ADMIN=$(field access_token)
iam() { # $1 method, $2 path under /iam, $3 JSON body (optional)
  if [[ -n "${3:-}" ]]; then
    req -X "$1" "$BASE/iam$2" -H "Authorization: Bearer $ADMIN" -H 'Content-Type: application/json' -d "$3"
  else
    req -X "$1" "$BASE/iam$2" -H "Authorization: Bearer $ADMIN"
  fi
}
TS=$(date +%s)
expect 201 "$(iam POST /groups '{"code":"smoke-console-'"$TS"'","name":"Console smoke '"$TS"'","reason":"smoke-console: a group made through the console"}')" "create a group through the console"
NEW_GROUP=$(field id)
expect 200 "$(iam GET /groups)" "list groups through the console"
OPS_GROUP=$(python3 -c 'import json, sys
print(next(g["id"] for g in json.load(open(sys.argv[1]))["groups"] if g["code"] == "operations"))' "$BODY")
expect 200 "$(iam GET "/users?q=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1]))' "$EMAIL")")" "find the user through the console"
USER_ID=$(field users.0.id)
expect 400 "$(iam PUT "/groups/$OPS_GROUP/members/$USER_ID" '{"reason":"too short"}')" "a short reason refused"
expect reason_required "$(field error.code)" "  ...as reason_required"
expect 200 "$(iam PUT "/groups/$OPS_GROUP/members/$USER_ID" '{"reason":"smoke-console: ops access for the console smoke test"}')" "add the user to operations"
expect fresh "$(field cache)" "  ...access set rebuilt"
expect 200 "$(req "$BASE/ops/monitor" -H "Authorization: Bearer $TOKEN")" "Monitor with ops access, same token"
label=$(python3 -c 'import json, sys
feed = json.load(open(sys.argv[1]))["feed"]
print(next((f["label"] for f in feed if f["transaction"]["id"] == sys.argv[2]), "missing"))' "$BODY" "$TOPUP")
[[ "$label" == normal ]] || { echo "FAIL the top-up on the Monitor feed: label $label, want normal"; exit 1; }
echo "ok   the top-up is on the Monitor, labelled normal"

# The fraud decision reaches Loki through Alloy, usually within seconds. Right
# after make up recreates fraud-engine, Alloy finds the new container on its
# next Docker discovery (every minute) and ships its lines then: allow 90 s.
# A stack without Loki (a cluster without its observability Kustomization)
# answers signals.available false: the log-backed step can't be there, so it
# is reported as skipped, never passed. Compose has Loki, and so does a
# cluster with observability (K3.8): scripts/k8s/smoke.sh then sets
# SIGNALS_REQUIRED=1, and false fails.
step=
expect 200 "$(req "$BASE/ops/transactions/$FREEZER" -H "Authorization: Bearer $TOKEN")" "the freezing top-up's timeline"
signals=$(python3 -c 'import json, sys; print(str(json.load(open(sys.argv[1]))["signals"]["available"]).lower())' "$BODY")
if [[ "$signals" == false && "${SIGNALS_REQUIRED:-0}" == 1 ]]; then
  echo "FAIL activity signals unavailable (signals.available=false), but this stack has Loki"; cat "$BODY"; echo; exit 1
elif [[ "$signals" == false ]]; then
  echo "ok   fraud step on the timeline NOT CHECKED: activity signals unavailable (no Loki on this stack, signals.available=false)"
else
  for _ in $(seq 1 90); do
    req "$BASE/ops/transactions/$FREEZER" -H "Authorization: Bearer $TOKEN" >/dev/null
    step=$(python3 -c 'import json, sys
for s in json.load(open(sys.argv[1]))["timeline"]:
    if s["title"].startswith("Fraud engine"):
        print(s["actor"] + ": " + s["detail"])' "$BODY")
    [[ -n "$step" ]] && break
    sleep 1
  done
  [[ -n "$step" ]] || { echo "FAIL no fraud step on the freezing top-up's timeline within 90 s"; cat "$BODY"; echo; exit 1; }
  echo "ok   the freezing top-up's timeline shows the fraud decision ($step)"
fi

# Removed again, with the reason in the DELETE body (Review Focus 3): the
# next request is refused, and the audit log has both changes.
expect 204 "$(iam DELETE "/groups/$OPS_GROUP/members/$USER_ID" '{"reason":"smoke-console: done with the ops screens"}')" "remove the user from operations"
expect 403 "$(req "$BASE/ops/monitor" -H "Authorization: Bearer $TOKEN")" "Monitor refused again on the next request"
expect 200 "$(iam GET "/audit?target=$USER_ID")" "read the user's audit rows through the console"
got=$(python3 -c 'import json, sys
rows = json.load(open(sys.argv[1]))["rows"]
print(";".join(r["action"] + "=" + (r["reason"] or "") for r in rows[:2]))' "$BODY")
want="group.member_removed=smoke-console: done with the ops screens;group.member_added=smoke-console: ops access for the console smoke test"
[[ "$got" == "$want" ]] || { echo "FAIL audit: want $want"; echo "got  $got"; exit 1; }
echo "ok   audit shows both membership changes with their reasons"
expect 200 "$(iam GET "/audit?target=$NEW_GROUP&action=group.created")" "read the group's audit row"
[[ "$(field rows.0.reason)" == "smoke-console: a group made through the console" ]] || { echo "FAIL group.created row"; cat "$BODY"; exit 1; }
echo "ok   audit shows the group's creation with its reason"
echo "all console smoke checks passed"
