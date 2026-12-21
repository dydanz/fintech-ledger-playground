#!/usr/bin/env bash
# The set of log events a stack produced (platform task K3.8, step 2): every
# (service, event, level) with its count since SINCE (Unix seconds), from
# Loki at LOKI_URL, as TSV sorted by service, event and level. Run after the
# same smokes on compose and on kind, then compare the two files with
# scripts/observability-events-diff.py: the counts may differ (retries,
# timing), the set may not.
#   usage: LOKI_URL=http://127.0.0.1:3100 SINCE=<unix seconds> scripts/observability-events.sh > events.tsv
# With --warnings it prints instead every warn and error event line of the
# five services both stacks run (time, service, event, level, reason, error),
# oldest first: what a triple found on one side only was about.
set -euo pipefail
LOKI="${LOKI_URL:-http://localhost:3100}"
: "${SINCE:?SINCE (Unix seconds) is required}"
range=$(( $(date +%s) - SINCE + 60 ))
if [ "${1:-}" = --warnings ]; then
  curl -fsS -G "$LOKI/loki/api/v1/query_range" --data-urlencode "start=${SINCE}000000000" --data-urlencode limit=500 \
    --data-urlencode direction=forward \
    --data-urlencode 'query={service=~"iam-api|ledger-api|ledger-worker|fraud-engine|ledger-console", level=~"warn|error"} | json | event=~".+"' |
    python3 -c 'import json, sys, datetime
body = json.load(sys.stdin)
if body.get("status") != "success":
    sys.exit("loki: " + json.dumps(body)[:500])
lines = []
for stream in body["data"]["result"]:
    for ts, line in stream["values"]:
        try:
            r = json.loads(line)
        except ValueError:
            continue
        t = datetime.datetime.fromtimestamp(int(ts) / 1e9, datetime.timezone.utc).strftime("%H:%M:%S.%f")[:-3]
        lines.append((ts, t, stream["stream"].get("service", ""), r.get("event", ""), r.get("level", "").lower(),
                      r.get("reason", "-"), str(r.get("error", "-"))[:200]))
for l in sorted(lines):
    print("\t".join(l[1:]))
print(f"{len(lines)} warn and error event lines")'
  exit
fi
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
