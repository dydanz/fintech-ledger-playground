#!/usr/bin/env bash
# End-to-end smoke test of iam-api's admin API (IAM M3.2) against a running
# stack (make up), straight to iam-api:
#   an admin -> a new group with the auditor role -> a throwaway user is
#   refused GET /iam/users -> added to the group, the next request passes ->
#   removed, the next request is refused -> /iam/audit shows the changes
#   with their reasons.
#
# The admin: IAM_ADMIN_EMAIL and IAM_ADMIN_PASSWORD, if set (an existing
# super admin or IAM admin). Otherwise the script bootstraps a super admin
# with iam-api bootstrap-superadmin and a random password piped on stdin
# (never printed, never a flag or env var of the container). That only
# works while super-admins is empty, i.e. on a fresh stack. Run it from the
# repo, with the stack's COMPOSE_PROJECT_NAME.
set -euo pipefail

BASE="${IAM_URL:-http://localhost:8080}/api/v1"
TS=$(date +%s)
BODY=$(mktemp)
trap 'rm -f "$BODY"' EXIT

req() { curl -sS -o "$BODY" -w '%{http_code}' "$@"; }
field() { # $1 a dotted path into the last JSON body, e.g. rows.0.reason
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
login() { # $1 email, $2 password; prints the token
  local creds
  creds=$(python3 -c 'import json, sys; print(json.dumps({"email": sys.argv[1], "password": sys.argv[2]}))' "$1" "$2")
  local code
  code=$(req -X POST "$BASE/auth/login" -H 'Content-Type: application/json' -d "$creds")
  [[ "$code" == 200 ]] || { echo "FAIL login $1: $code" >&2; cat "$BODY" >&2; exit 1; }
  field access_token
}
as() { # $1 token, then curl args
  local tok=$1; shift
  req -H "Authorization: Bearer $tok" -H 'Content-Type: application/json' "$@"
}

if [[ -n "${IAM_ADMIN_EMAIL:-}" && -n "${IAM_ADMIN_PASSWORD:-}" ]]; then
  ADMIN_EMAIL=$IAM_ADMIN_EMAIL ADMIN_PASS=$IAM_ADMIN_PASSWORD
  echo "ok   admin from IAM_ADMIN_EMAIL"
else
  ADMIN_EMAIL="iam-smoke+$TS@example.com"
  ADMIN_PASS=$(python3 -c 'import secrets; print(secrets.token_urlsafe(24))')
  printf '%s\n' "$ADMIN_PASS" | docker compose run --rm -T iam-api bootstrap-superadmin \
      --email "$ADMIN_EMAIL" --by smoke-iam --reason "make smoke-iam: a super admin for the smoke test" >/dev/null \
    || { echo "FAIL bootstrap-superadmin (super-admins already has a member? set IAM_ADMIN_EMAIL and IAM_ADMIN_PASSWORD)"; exit 1; }
  echo "ok   super admin bootstrapped"
fi
ADMIN=$(login "$ADMIN_EMAIL" "$ADMIN_PASS")
expect 200 "$(as "$ADMIN" "$BASE/iam/me")" "admin's /iam/me"
ADMIN_ID=$(field user.id)

# A throwaway user, refused the admin API.
USER_EMAIL="iam-smoke-user+$TS@example.com" USER_PASS="iam-smoke-user-123"
CREDS='{"email":"'"$USER_EMAIL"'","password":"'"$USER_PASS"'"}'
expect 201 "$(req -X POST "$BASE/auth/register" -H 'Content-Type: application/json' -d "$CREDS")" "register user"
USER_ID=$(field id)
USER=$(login "$USER_EMAIL" "$USER_PASS")
expect 403 "$(as "$USER" "$BASE/iam/users")" "user refused GET /iam/users"

# A group with the auditor role (read-only IAM).
GROUP_CODE="smoke-iam-$TS"
expect 201 "$(as "$ADMIN" -X POST "$BASE/iam/groups" \
  -d '{"code":"'"$GROUP_CODE"'","name":"IAM smoke '"$TS"'","reason":"smoke-iam: create the test group"}')" "create group"
GROUP_ID=$(field id)
expect 200 "$(as "$ADMIN" "$BASE/iam/roles")" "list roles"
AUDITOR_ID=$(python3 -c 'import json, sys
print(next(r["id"] for r in json.load(open(sys.argv[1]))["roles"] if r["code"] == "auditor"))' "$BODY")
expect 200 "$(as "$ADMIN" -X PUT "$BASE/iam/groups/$GROUP_ID/roles/$AUDITOR_ID" -d '{"reason":"smoke-iam: the group reads IAM"}')" "give the group auditor"

# Added: the user's very next request passes.
expect 400 "$(as "$ADMIN" -X PUT "$BASE/iam/groups/$GROUP_ID/members/$USER_ID" -d '{"reason":"too short"}')" "a short reason refused"
expect reason_required "$(field error.code)" "  ...as reason_required"
expect 200 "$(as "$ADMIN" -X PUT "$BASE/iam/groups/$GROUP_ID/members/$USER_ID" -d '{"reason":"smoke-iam: add the user"}')" "add user to the group"
expect fresh "$(field cache)" "  ...access set rebuilt"
expect 200 "$(as "$USER" "$BASE/iam/users")" "user passes GET /iam/users on the next request"
expect 403 "$(as "$USER" -X PUT "$BASE/iam/groups/$GROUP_ID/members/$ADMIN_ID" -d '{"reason":"smoke-iam: auditors cannot change"}')" "an auditor can't change"

# Removed: the next request is refused.
expect 204 "$(as "$ADMIN" -X DELETE "$BASE/iam/groups/$GROUP_ID/members/$USER_ID" -d '{"reason":"smoke-iam: remove the user"}')" "remove user from the group"
expect 403 "$(as "$USER" "$BASE/iam/users")" "user refused again on the next request"

# The audit log has the changes, newest first, with their reasons.
expect 200 "$(as "$ADMIN" "$BASE/iam/audit?actor=$ADMIN_ID")" "read /iam/audit"
got=$(python3 -c 'import json, sys
rows = json.load(open(sys.argv[1]))["rows"]
print(";".join(r["action"] + "=" + (r["reason"] or "") for r in rows[:4]))' "$BODY")
want="group.member_removed=smoke-iam: remove the user;group.member_added=smoke-iam: add the user;group.role_added=smoke-iam: the group reads IAM;group.created=smoke-iam: create the test group"
[[ "$got" == "$want" ]] || { echo "FAIL audit: want $want"; echo "got  $got"; exit 1; }
echo "ok   audit shows the 4 changes with their reasons"
echo "smoke-iam passed"
