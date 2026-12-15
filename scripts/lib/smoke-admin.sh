# shellcheck shell=bash
# Sourced by the smoke scripts that change access (smoke-iam, smoke-console),
# after scripts/lib/runtime.sh (SMOKE_RUNTIME=compose|k8s).
# smoke_admin BY CHECK sets ADMIN_EMAIL and ADMIN_PASS to an IAM admin:
#   1. IAM_ADMIN_EMAIL and IAM_ADMIN_PASSWORD, if set (an existing super
#      admin or IAM admin, e.g. on your own stack);
#   2. else the throwaway super admin an earlier smoke run bootstrapped on
#      this stack (the compose project, or k8s-<context>), cached in
#      .smoke/admin-<name> (mode 600,
#      git-ignored), if CHECK "$email" "$password" still logs it in;
#   3. else a new one: iam-api bootstrap-superadmin, with a random password
#      piped on stdin (never printed, never a flag or env var of the
#      container), cached as above. That only works while super-admins is
#      empty, i.e. on a fresh stack.
# The cache lets several smoke scripts share one bootstrapped admin, in any
# order. It's a dev stack's throwaway account; delete .smoke/ any time.
smoke_admin() {
  local by=$1 check=$2
  if [[ -n "${IAM_ADMIN_EMAIL:-}" && -n "${IAM_ADMIN_PASSWORD:-}" ]]; then
    ADMIN_EMAIL=$IAM_ADMIN_EMAIL ADMIN_PASS=$IAM_ADMIN_PASSWORD
    echo "ok   admin from IAM_ADMIN_EMAIL"
    return
  fi
  local name cache
  name=$(rt_name) \
    || { echo "FAIL naming the stack (compose: run from the repo, with the stack's COMPOSE_PROJECT_NAME; k8s: a kubectl context)"; exit 1; }
  cache=".smoke/admin-$name"
  if [[ -f "$cache" ]]; then
    { read -r ADMIN_EMAIL; read -r ADMIN_PASS; } <"$cache"
    if "$check" "$ADMIN_EMAIL" "$ADMIN_PASS"; then
      echo "ok   admin from $cache (bootstrapped by an earlier smoke run)"
      return
    fi
  fi
  ADMIN_EMAIL="smoke-admin+$(date +%s)@example.com"
  ADMIN_PASS=$(python3 -c 'import secrets; print(secrets.token_urlsafe(24))')
  printf '%s\n' "$ADMIN_PASS" | rt_run iam-api bootstrap-superadmin \
      --email "$ADMIN_EMAIL" --by "$by" --reason "make $by: a super admin for the smoke tests" >/dev/null \
    || { echo "FAIL bootstrap-superadmin (super-admins already has a member? set IAM_ADMIN_EMAIL and IAM_ADMIN_PASSWORD)"; exit 1; }
  mkdir -p .smoke
  (umask 077 && printf '%s\n%s\n' "$ADMIN_EMAIL" "$ADMIN_PASS" >"$cache")
  echo "ok   super admin bootstrapped (cached in $cache)"
}
