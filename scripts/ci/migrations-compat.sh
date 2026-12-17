#!/usr/bin/env bash
# The previous release against the new migrations (plan K3.4, TRD §7.5,
# §13.6, Review Focus 7). In Kubernetes the migration Jobs finish before the
# new pods start, so for a while the old release serves on the new schema:
# a migration must be "expand" (add, never rename or drop what the old code
# reads; Operations Guide, Migrations: expand, then contract).
#
#   scripts/ci/migrations-compat.sh [BASE]   (default origin/main)
#
#   1. the previous release = the merge base of HEAD and BASE, checked out in
#      a git worktree (.local/migrations-compat/base);
#   2. upgrade: a fresh database migrated with the previous release's
#      migrations (core, payout, money_out, with golang-migrate as in the
#      ledger-migrations image), then with this checkout's: every new
#      migration must apply on top;
#   3. compatibility: the previous release's `make test-integration`, with its
#      migrations/ replaced by this checkout's SQL (internal/testutil/pgtest
#      applies migrations/ to each test's database), so its code runs on the
#      new schema. Its migrations/*_test.go are left out: they test the old
#      migration files, not the release's code. A failure prints the names of
#      the failing tests.
#
# Uses its own compose project `compat` (Postgres, Redis, Kafka on compose's
# ports 5432, 6379, 9094: stop another stack first) and removes it at the end.
# Needs docker, go and a clone with BASE's history (CI: fetch-depth 0).
# Logs in .local/migrations-compat/.
set -euo pipefail
cd "$(dirname "$0")/../.."

base_ref=${1:-origin/main}
project=compat
dir=.local/migrations-compat
wt=$dir/base
migrate_image=migrate/migrate:v4.20.1@sha256:76cc2074cb6642631f34a898ced71e6aeaa6b1a4d78c4daa743275a22e0c5be7
pg_url=postgres://auth:auth_dev_password@127.0.0.1:5432

base=$(git merge-base HEAD "$base_ref") || { echo "FAIL no merge base of HEAD and $base_ref (a shallow clone?)"; exit 1; }
echo "== previous release: $(git log -1 --format='%h %s' "$base") (merge base of HEAD and $base_ref)"
echo "   migrations changed since:"
git diff --stat "$base" HEAD -- migrations | sed 's/^/   /'

for port in 5432 6379 9094; do
  if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
    echo "FAIL something already listens on 127.0.0.1:$port (another compose stack? stop it with docker compose -p <name> down)"; exit 1
  fi
done

cleanup() {
  docker compose -p "$project" down -v --remove-orphans >/dev/null 2>&1 || true
  git worktree remove --force "$wt" >/dev/null 2>&1 || true
}
trap cleanup EXIT

mkdir -p "$dir"
git worktree remove --force "$wt" >/dev/null 2>&1 || true
git worktree add --detach "$wt" "$base" >/dev/null

echo "== compose -p $project: postgres, redis, kafka"
docker compose -p "$project" up -d --wait postgres redis kafka

psql() { docker compose -p "$project" exec -T postgres psql -v ON_ERROR_STOP=1 -U auth -d auth -qc "$1"; }
migrate() { # tree (a migrations dir), subdir, database, extra query
  docker run --rm --network host -v "$PWD/$1:/m:ro" "$migrate_image" \
    -path "/m/$2" -database "$pg_url/$3?sslmode=disable$4" up
}
fail=0
echo "== upgrade: the previous release's migrations, then this checkout's"
psql "CREATE DATABASE compat_core" && psql "CREATE DATABASE compat_money_out"
for tree in "$wt/migrations" migrations; do
  echo "-- $tree"
  if ! { migrate "$tree" "" compat_core "" &&
    migrate "$tree" payout compat_core "&x-migrations-table=payout_schema_migrations" &&
    migrate "$tree" money_out compat_money_out ""; }; then
    echo "FAIL migrating with $tree"; break
  fi
done 2>&1 | tee "$dir/upgrade.log"
if grep -q '^FAIL' "$dir/upgrade.log"; then fail=1; else
  echo "ok   every migration applies on top of the previous release's schema"
fi

echo "== the previous release's integration suite on this checkout's migrations"
find "$wt/migrations" -name '*.sql' -delete
find "$wt/migrations" -maxdepth 1 -name '*_test.go' -delete
(cd migrations && find . -name '*.sql' -print0) | while IFS= read -r -d '' f; do
  mkdir -p "$wt/migrations/$(dirname "$f")"
  cp "migrations/$f" "$wt/migrations/$f"
done
echo "   $(find "$wt/migrations" -name '*.up.sql' | wc -l) up migrations in place"
SECONDS=0
rc=0
make -C "$wt" test-integration >"$dir/test-integration.log" 2>&1 || rc=$?
grep -E '^(ok|FAIL)\s' "$dir/test-integration.log" || true
if [ "$rc" -ne 0 ]; then
  fail=1
  echo "== failing tests of the previous release"
  grep -E '^\s*--- FAIL: ' "$dir/test-integration.log" | sed 's/^\s*//' || true
  echo "== their messages (first 60 lines)"
  grep -E '^\s+\S+_test\.go:[0-9]+:|^panic:' "$dir/test-integration.log" | head -60 || true
fi
echo "test-integration (previous release): exit $rc, ${SECONDS}s (log: $dir/test-integration.log)"

if [ "$fail" -ne 0 ]; then
  echo "migrations-compat: FAIL (the previous release can't run on this schema, or a migration doesn't apply; Operations Guide: expand, then contract)"
  exit 1
fi
echo "migrations-compat: OK"
