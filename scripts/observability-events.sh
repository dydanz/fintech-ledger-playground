#!/usr/bin/env bash
# The set of log events a stack produced (platform task K3.8, step 2): every
# (service, event, level) with its count since SINCE (Unix seconds), from
# Loki at LOKI_URL, as TSV sorted by service, event and level. Run after the
# same smokes on compose and on kind, then compare the two files with
# scripts/observability-events-diff.py: the counts may differ (retries,
# timing), the set may not.
#   usage: LOKI_URL=http://127.0.0.1:3100 SINCE=<unix seconds> scripts/observability-events.sh > events.tsv
set -euo pipefail
LOKI="${LOKI_URL:-http://localhost:3100}"
: "${SINCE:?SINCE (Unix seconds) is required}"
range=$(( $(date +%s) - SINCE + 60 ))
curl -fsS -G "$LOKI/loki/api/v1/query" \
  --data-urlencode "query=sum by (service, event, level) (count_over_time({service=~\".+\"} | json | event=~\".+\" [${range}s]))" |
  python3 -c 'import json, sys
body = json.load(sys.stdin)
if body.get("status") != "success":
    sys.exit("loki: " + json.dumps(body)[:500])
rows = sorted((r["metric"].get("service", ""), r["metric"].get("event", ""), r["metric"].get("level", ""), r["value"][1])
              for r in body["data"]["result"])
print("service\tevent\tlevel\tcount")
for r in rows:
    print("\t".join(r))'
