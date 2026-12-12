#!/usr/bin/env bash
# Explain one bad session against the Nuri router in a single command.
#
#   NURI_SSH_HOST=<router-host> scripts/nuri-session-forensics.sh \
#       --since 2026-12-12T05:50:00Z --until 2026-12-12T08:00:00Z \
#       --api-key 00000000-0000-0000-0000-000000000000
#
# Prints, for the window and API key: every request with its model, provider and
# durations, the slow ones, upstream timeouts and retries, client aborts, and
# what the client actually saw. Read-only: it runs SELECTs and reads logs.
set -euo pipefail

usage() {
  cat <<'EOF'
usage: nuri-session-forensics.sh --api-key <uuid> [--since <iso>] [--until <iso>]
                                 [--host <ssh-host>] [--request <request-id>]

  --since   window start, ISO-8601 with zone (default: two hours before --until)
  --until   window end, ISO-8601 with zone (default: now, UTC)
  --api-key API key id (uuid) whose requests are explained; never the key itself
  --host    ssh host of the router (default: $NURI_SSH_HOST)
  --request print the attempt chain of one request in full

Environment: NURI_SSH_HOST is required unless --host is given; NURI_SSH_CTL
names an optional ssh control socket to reuse.
EOF
}

API_KEY=""
SINCE=""
UNTIL=""
REQUEST_ID=""
HOST="${NURI_SSH_HOST:-}"
CTL="${NURI_SSH_CTL:-}"

while [ $# -gt 0 ]; do
  case "$1" in
    --api-key) API_KEY="${2:-}"; shift 2 ;;
    --since) SINCE="${2:-}"; shift 2 ;;
    --until) UNTIL="${2:-}"; shift 2 ;;
    --request) REQUEST_ID="${2:-}"; shift 2 ;;
    --host) HOST="${2:-}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[ -n "$API_KEY" ] || { echo "--api-key is required" >&2; usage >&2; exit 2; }
[ -n "$HOST" ] || { echo "--host or NURI_SSH_HOST is required" >&2; usage >&2; exit 2; }
if ! printf '%s' "$API_KEY" | grep -Eq '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'; then
  echo "--api-key must be the API key id (uuid), never the key itself" >&2
  exit 2
fi
if [ -n "$REQUEST_ID" ] && ! printf '%s' "$REQUEST_ID" | grep -Eq '^[0-9a-fA-F-]{36}$'; then
  echo "--request must be a request id (uuid)" >&2
  exit 2
fi
if [ -z "$UNTIL" ]; then
  UNTIL="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
fi
# ssh drops empty arguments, so unset values travel as a placeholder.
[ -n "$SINCE" ] || SINCE="-"
[ -n "$REQUEST_ID" ] || REQUEST_ID="-"

SSH_ARGS=(-o BatchMode=yes -o ConnectTimeout=15)
[ -n "$CTL" ] && SSH_ARGS+=(-S "$CTL")

exec ssh "${SSH_ARGS[@]}" "$HOST" \
  python3 - "$API_KEY" "$SINCE" "$UNTIL" "$REQUEST_ID" <<'PY'
import collections
import datetime
import json
import math
import re
import subprocess
import sys

api_key, since_raw, until_raw, request_id = sys.argv[1:5]
since_raw = "" if since_raw == "-" else since_raw
request_id = "" if request_id == "-" else request_id
PG = ["docker", "exec", "-i", "nuri-router-postgres-1", "psql", "-U", "router", "-d", "router",
      "-X", "-A", "-t", "-P", "pager=off", "-v", "ON_ERROR_STOP=1", "-c"]
ROUTER = "nuri-router-server-1"


def parse_time(raw, fallback):
    if not raw:
        return fallback
    text = raw.strip().replace("Z", "+00:00")
    parsed = datetime.datetime.fromisoformat(text)
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=datetime.timezone.utc)
    return parsed.astimezone(datetime.timezone.utc)


now = datetime.datetime.now(datetime.timezone.utc)
until = parse_time(until_raw, now)
since = parse_time(since_raw, until - datetime.timedelta(hours=2))
if since >= until:
    sys.exit("--since must be before --until")
since_s, until_s = since.isoformat(), until.isoformat()


def sql(query):
    done = subprocess.run(PG + [query], text=True, capture_output=True)
    if done.returncode != 0:
        sys.exit("database query failed: " + done.stderr.strip()[:400])
    return json.loads(done.stdout.strip() or "[]")


def pct(values, p):
    if not values:
        return None
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, int((len(ordered) - 1) * p))]


def ms(value):
    return "-" if value is None else f"{value / 1000:.1f}s"


def dist(values):
    if not values:
        return "n=0"
    return (f"n={len(values)} p50={ms(pct(values, .5))} p90={ms(pct(values, .9))} "
            f"p95={ms(pct(values, .95))} p99={ms(pct(values, .99))} max={ms(max(values))} "
            f">30s={sum(v > 30000 for v in values)} >60s={sum(v > 60000 for v in values)}")


requests = sql(f"""
SELECT coalesce(json_agg(t ORDER BY timestamp), '[]'::json)::text FROM (
  SELECT request_id, timestamp, encode(session_key, 'hex') AS session_key, requested_model,
         decision_model, decision_provider, route_latency_ms, upstream_latency_ms, total_latency_ms,
         ttft_ms, upstream_status_code, upstream_finish_reason, error_class, failure_owner,
         failover_used, failover_attempted, turn_type, credential_source
  FROM router.model_router_request_telemetry
  WHERE api_key_id = '{api_key}'::uuid AND timestamp >= '{since_s}' AND timestamp < '{until_s}'
  ORDER BY timestamp) t""")
ids = [r["request_id"] for r in requests]
id_list = ",".join("'" + i + "'" for i in ids) or "NULL"
attempts = sql(f"""
SELECT coalesce(json_agg(t ORDER BY attempt_index), '[]'::json)::text FROM (
  SELECT request_id, attempt_index, model, provider, outcome, failure_reason, upstream_status_code,
         latency_ms, error_class, failure_owner
  FROM router.model_router_inference_attempts
  WHERE created_at >= '{since_s}' AND created_at < '{until_s}' AND request_id IN ({id_list})
  ORDER BY created_at, request_id, attempt_index) t""")
events = sql(f"""
SELECT coalesce(json_agg(t ORDER BY occurred_at), '[]'::json)::text FROM (
  SELECT occurred_at, request_id, ingress, routed_model, provider, error_class, failure_owner,
         upstream_status, client_saw, duration_ms, left(coalesce(message, ''), 160) AS message
  FROM router.nuri_error_events
  WHERE api_key_id = '{api_key}' AND occurred_at >= '{since_s}' AND occurred_at < '{until_s}'
  ORDER BY occurred_at) t""")

by_request = collections.defaultdict(list)
for a in attempts:
    by_request[a["request_id"]].append(a)
events_by_request = collections.defaultdict(list)
for e in events:
    events_by_request[e["request_id"]].append(e)

# Router logs carry what telemetry cannot: the HTTP status the client received,
# requests that never finished, and turns that were kept alive early.
# Container logs die with the container, so they can start later than the
# window; say so instead of pretending the earlier turns left no trace.
log = subprocess.run(["docker", "logs", "--since", since_s, "--timestamps", ROUTER],
                     text=True, capture_output=True)
http_status, started, finished, primed = {}, {}, set(), set()
earliest_log = None
for line in log.stdout.splitlines() + log.stderr.splitlines():
    try:
        stamp, raw = line.split(" ", 1)
        entry = json.loads(raw)
        logged_at = parse_time(stamp[:26] + "+00:00", until)
    except (ValueError, json.JSONDecodeError):
        continue
    if logged_at >= until:
        continue
    earliest_log = logged_at if earliest_log is None else min(earliest_log, logged_at)
    rid, message = entry.get("request_id"), str(entry.get("message", ""))
    if not rid or entry.get("api_key_id") != api_key:
        continue
    if message == "http request":
        http_status[rid] = (entry.get("status"), entry.get("latency_ms"))
    elif message.endswith(" start"):
        started[rid] = entry
    elif message.endswith(" complete"):
        finished.add(rid)
    elif message == "Streaming turn primed with an early keepalive":
        primed.add(rid)

nginx = collections.Counter()
try:
    access = subprocess.run(["cat", "/var/log/nginx/access.log", "/var/log/nginx/access.log.1"],
                            text=True, capture_output=True).stdout
except OSError:
    access = ""
line_re = re.compile(r"\[(\d{2}/[A-Za-z]{3}/\d{4}:\d{2}:\d{2}:\d{2}) [+-]\d{4}\] \"POST (/v1/\S*) HTTP/[^\"]+\" (\d{3})")
for stamp, path, status in line_re.findall(access):
    try:
        when = datetime.datetime.strptime(stamp, "%d/%b/%Y:%H:%M:%S").replace(tzinfo=datetime.timezone.utc)
    except ValueError:
        continue
    if since <= when < until:
        nginx[(path.split("?")[0], status)] += 1

# ---- report ---------------------------------------------------------------
print(f"window   {since_s} .. {until_s}")
print(f"api key  {api_key}")
print(f"requests {len(requests)} telemetry rows, {len(started)} started in logs, "
      f"{len(finished)} finished, {len(primed)} kept alive early")
if earliest_log is not None and earliest_log > since + datetime.timedelta(minutes=1):
    print(f"note     router container logs start at {earliest_log.isoformat()}; turns before that "
          f"have telemetry only (the container was replaced)")
print()
print("durations (all turns)")
print("  total    " + dist([r["total_latency_ms"] for r in requests if r["total_latency_ms"] is not None]))
print("  upstream " + dist([r["upstream_latency_ms"] for r in requests if r["upstream_latency_ms"] is not None]))
print("  first byte " + dist([r["ttft_ms"] for r in requests if r["ttft_ms"] is not None]))
print()
print("models (served turn)")
rows = sorted(requests, key=lambda r: (str(r["decision_provider"]), str(r["decision_model"])))
for (provider, model), group in collections.defaultdict(list, {
        k: list(g) for k, g in __import__("itertools").groupby(
            rows, key=lambda r: (str(r["decision_provider"]), str(r["decision_model"])))}).items():
    total = [r["total_latency_ms"] for r in group if r["total_latency_ms"] is not None]
    ttft = [r["ttft_ms"] for r in group if r["ttft_ms"] is not None]
    print(f"  {provider:<16} {model:<38} n={len(group):<5} errors={sum(bool(r['error_class']) for r in group):<4} "
          f"failover={sum(bool(r['failover_used']) for r in group):<4} total p50={ms(pct(total, .5))} "
          f"p95={ms(pct(total, .95))} max={ms(max(total) if total else None)} first byte p95={ms(pct(ttft, .95))}")
print()
turn_errors = collections.Counter((r["error_class"], r["failure_owner"]) for r in requests if r["error_class"])
attempt_errors = collections.Counter((a["error_class"], a["failure_owner"], a["failure_reason"])
                                    for a in attempts if a["outcome"] != "served")
print("turn errors (what the turn ended with)")
for (cls, owner), n in turn_errors.most_common():
    print(f"  {n:<5} {cls or '-'} owner={owner or '-'}")
print("upstream attempts that did not serve")
for (cls, owner, reason), n in attempt_errors.most_common():
    print(f"  {n:<5} {cls or '-'} owner={owner or '-'} reason={reason or '-'}")
print()
slow = [a for a in attempts if a["error_class"] == "timeout" or (a["latency_ms"] or 0) > 30000]
print(f"slow or timed-out upstream attempts: {len(slow)}")
for (provider, model), group in collections.defaultdict(list, {
        k: list(g) for k, g in __import__("itertools").groupby(
            sorted(slow, key=lambda a: (str(a["provider"]), str(a["model"]))),
            key=lambda a: (str(a["provider"]), str(a["model"])))}).items():
    lat = [a["latency_ms"] for a in group if a["latency_ms"] is not None]
    print(f"  {provider:<16} {model:<38} n={len(group):<4} timed_out={sum(a['error_class'] == 'timeout' for a in group):<4} "
          f"latency p50={ms(pct(lat, .5))} max={ms(max(lat) if lat else None)}")
print()
aborted = [r for r in requests if r["error_class"] == "client_canceled"]
print(f"client aborts (client gave up before any response): {len(aborted)}")
if aborted:
    print("  durations " + dist([r["total_latency_ms"] for r in aborted if r["total_latency_ms"] is not None]))
print()


def outcome(r):
    rid = r["request_id"]
    status = http_status.get(rid, (None, None))[0]
    seen = [e for e in events_by_request.get(rid, [])]
    parts = []
    if r["error_class"] == "client_canceled":
        parts.append("client aborted, no response")
    elif r["error_class"]:
        parts.append(f"{r['error_class']} ({r['failure_owner'] or 'unknown'} issue)")
        if seen:
            parts.append("client saw it" if seen[-1]["client_saw"] else "client did not see it")
    elif r["upstream_status_code"] and 200 <= r["upstream_status_code"] < 300:
        parts.append("served")
    if status is not None:
        parts.append(f"HTTP {status}")
    if rid in primed:
        parts.append("kept alive early")
    if rid in started and rid not in finished:
        parts.append("never finished in router logs")
    if r["failover_used"]:
        parts.append("after failover")
    return ", ".join(parts) or "no outcome recorded"


print("worst turns (slowest first)")
for r in sorted(requests, key=lambda r: r["total_latency_ms"] or 0, reverse=True)[:15]:
    print(f"  {r['timestamp']} {r['request_id']} {r['decision_provider']}/{r['decision_model']} "
          f"total={ms(r['total_latency_ms'])} first_byte={ms(r['ttft_ms'])} -> {outcome(r)}")
print()
print("client-visible outcome")
outcomes = collections.Counter(outcome(r) for r in requests)
for text, n in outcomes.most_common():
    print(f"  {n:<5} {text}")
unfinished = [rid for rid in started if rid not in finished]
if unfinished:
    print(f"  started but never finished: {len(unfinished)}")
    for rid in unfinished[:10]:
        entry = started[rid]
        print(f"    {entry.get('time')} {rid} {entry.get('path')} stream={entry.get('stream')} "
              f"input_tokens={entry.get('total_input_tokens')}")
if nginx:
    print("nginx POST status counts in the window (all clients)")
    for (path, status), n in sorted(nginx.items()):
        print(f"  {n:<5} {status} {path}")
if events:
    print("router error journal")
    for e in events[:20]:
        print(f"  {e['occurred_at']} {e['request_id']} {e['error_class']} status={e['upstream_status']} "
              f"client_saw={e['client_saw']} {e['message']!r}")
if request_id:
    print()
    print(f"request {request_id}")
    for r in requests:
        if r["request_id"] == request_id:
            print("  turn   " + json.dumps(r, default=str))
    for a in by_request.get(request_id, []):
        print(f"  attempt {a['attempt_index']} {a['provider']}/{a['model']} {a['outcome']} "
              f"{a['error_class'] or '-'} {a['failure_reason'] or '-'} status={a['upstream_status_code']} "
              f"latency={ms(a['latency_ms'])}")
    for e in events_by_request.get(request_id, []):
        print("  event  " + json.dumps(e, default=str))
    if request_id in http_status:
        print(f"  http   status={http_status[request_id][0]} latency={ms(http_status[request_id][1])}")
PY
