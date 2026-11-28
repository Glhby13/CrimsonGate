#!/usr/bin/env bash
# CrimsonGate soak & smoke sampler.
# Collects plugin process RSS, Go/goroutine metrics (Grafana /metrics),
# live Oracle query latency (/api/ds/query), and container error log counts.
# Writes JSONL + CSV under ~/.cache/crimsongate/soak/<run-id>/ without logging secrets.

set -euo pipefail

INTERVAL_SEC=60
DURATION_SEC=259200 # 72h default
ONCE=0
GRAFANA_URL="${GRAFANA_URL:-http://127.0.0.1:3000}"
GRAFANA_CONTAINER="${GRAFANA_CONTAINER:-crimsongate-datasource}"
DATASOURCE_UID="${DATASOURCE_UID:-}"
WEBHOOK_URL="${WEBHOOK_URL:-http://127.0.0.1:8088/alerts}"
RUN_ID="${RUN_ID:-$(date -u +%Y%m%dT%H%M%SZ)}"
OUT_ROOT="${SOAK_OUT_DIR:-${HOME}/.cache/crimsongate/soak}"

usage() {
  cat <<'EOF'
Usage: sample-soak.sh [options]

Options:
  --interval <seconds>    Sampling interval in seconds (default: 60)
  --duration <duration>   Total duration: Ns, Nm, Nh, or plain seconds (default: 72h)
  --once                  Capture a single sample and exit immediately
  --grafana-url <url>     Grafana base URL (default: http://127.0.0.1:3000)
  --container <name>      Grafana Docker container name (default: crimsongate-datasource)
  --datasource-uid <uid>  Explicit CrimsonGate datasource UID (auto-detected if omitted)
  --webhook-url <url>     Optional alert-webhook URL (default: http://127.0.0.1:8088/alerts)
  --run-id <id>           Custom run identifier (default: UTC timestamp)
  --out-dir <path>        Base output directory (default: ~/.cache/crimsongate/soak)
  -h, --help              Show this help text

Authentication (optional when anonymous auth is disabled):
  Export GRAFANA_SERVICE_TOKEN or GRAFANA_USER + GRAFANA_PASSWORD in the environment.
  Credentials are passed via stdin curl config and are never echoed or written to disk.
EOF
}

parse_duration() {
  local raw="$1"
  if [[ "$raw" =~ ^([0-9]+)s?$ ]]; then
    echo "${BASH_REMATCH[1]}"
  elif [[ "$raw" =~ ^([0-9]+)m$ ]]; then
    echo "$(( BASH_REMATCH[1] * 60 ))"
  elif [[ "$raw" =~ ^([0-9]+)h$ ]]; then
    echo "$(( BASH_REMATCH[1] * 3600 ))"
  elif [[ "$raw" =~ ^([0-9]+)d$ ]]; then
    echo "$(( BASH_REMATCH[1] * 86400 ))"
  else
    echo "Invalid duration: ${raw}" >&2
    exit 2
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --interval)
      INTERVAL_SEC="$2"
      shift 2
      ;;
    --duration)
      DURATION_SEC="$(parse_duration "$2")"
      shift 2
      ;;
    --once)
      ONCE=1
      shift
      ;;
    --grafana-url)
      GRAFANA_URL="${2%/}"
      shift 2
      ;;
    --container)
      GRAFANA_CONTAINER="$2"
      shift 2
      ;;
    --datasource-uid)
      DATASOURCE_UID="$2"
      shift 2
      ;;
    --webhook-url)
      WEBHOOK_URL="$2"
      shift 2
      ;;
    --run-id)
      RUN_ID="$2"
      shift 2
      ;;
    --out-dir)
      OUT_ROOT="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if ! [[ "$INTERVAL_SEC" =~ ^[0-9]+$ ]] || [[ "$INTERVAL_SEC" -lt 1 ]]; then
  echo "--interval must be a positive integer" >&2
  exit 2
fi

RUN_DIR="${OUT_ROOT}/${RUN_ID}"
mkdir -p "$RUN_DIR"
chmod 700 "$RUN_DIR"

JSONL_FILE="${RUN_DIR}/samples.jsonl"
CSV_FILE="${RUN_DIR}/samples.csv"
META_FILE="${RUN_DIR}/meta.json"

# Escape a value for curl -K - quoted strings and reject CR/LF injection.
curl_escape_cfg_val() {
  local val="$1"
  if [[ "$val" == *$'\n'* || "$val" == *$'\r'* ]]; then
    echo "ERROR: credential/token must not contain CR or LF characters" >&2
    return 1
  fi
  val="${val//\\/\\\\}"
  val="${val//\"/\\\"}"
  printf '%s' "$val"
}

# HTTP helper passing optional auth via curl stdin config (-K -) so secrets never appear in argv/ps/logs.
grafana_curl() {
  local method="$1"
  local endpoint="$2"
  local body="${3:-}"
  local cfg=""

  if [[ -n "${GRAFANA_SERVICE_TOKEN:-}" ]]; then
    local tok_esc
    tok_esc="$(curl_escape_cfg_val "$GRAFANA_SERVICE_TOKEN")"
    cfg="header = \"Authorization: Bearer ${tok_esc}\""
  elif [[ -n "${GRAFANA_USER:-}" && -n "${GRAFANA_PASSWORD:-}" ]]; then
    local cred_esc
    cred_esc="$(curl_escape_cfg_val "${GRAFANA_USER}:${GRAFANA_PASSWORD}")"
    cfg="user = \"${cred_esc}\""
  fi

  if [[ "$method" == "POST" ]]; then
    printf '%s\n' "$cfg" | curl -sS -m 15 -K - \
      -H 'Content-Type: application/json' \
      -X POST \
      --data "$body" \
      "${GRAFANA_URL}${endpoint}"
  else
    printf '%s\n' "$cfg" | curl -sS -m 10 -K - "${GRAFANA_URL}${endpoint}"
  fi
}

resolve_datasource_uid() {
  if [[ -n "$DATASOURCE_UID" ]]; then
    echo "$DATASOURCE_UID"
    return 0
  fi
  local resp=""
  resp="$(grafana_curl GET "/api/datasources" 2>/dev/null || true)"
  if [[ -z "$resp" ]]; then
    echo "crimsongate-soak"
    return 0
  fi
  python3 -c '
import json, sys
try:
    items = json.loads(sys.stdin.read())
except Exception:
    items = []
if isinstance(items, list):
    for pref in ("crimsongate-soak",):
        for ds in items:
            if isinstance(ds, dict) and ds.get("uid") == pref:
                print(pref)
                sys.exit(0)
    for ds in items:
        if isinstance(ds, dict) and ds.get("type") == "crimsongate-datasource" and ds.get("uid"):
            print(ds["uid"])
            sys.exit(0)
print("crimsongate-soak")
' <<<"$resp"
}

sample_plugin_rss_kb() {
  if ! command -v docker >/dev/null 2>&1; then
    echo "-1:0:none"
    return 0
  fi
  if ! docker inspect "$GRAFANA_CONTAINER" >/dev/null 2>&1; then
    echo "-1:0:none"
    return 0
  fi
  docker exec "$GRAFANA_CONTAINER" sh -c '
    rss_sum=0
    proc_cnt=0
    pids=""
    for s in /proc/[0-9]*/status; do
      [ -r "$s" ] || continue
      name=$(awk "/^Name:/ {print \$2}" "$s" 2>/dev/null || true)
      case "$name" in
        gpx_crimsongate*)
          kb=$(awk "/^VmRSS:/ {print \$2}" "$s" 2>/dev/null || echo 0)
          pid=$(echo "$s" | cut -d/ -f3)
          rss_sum=$((rss_sum + ${kb:-0}))
          proc_cnt=$((proc_cnt + 1))
          if [ -z "$pids" ]; then
            pids="$pid"
          else
            pids="${pids};${pid}"
          fi
          ;;
      esac
    done
    if [ "$proc_cnt" -eq 0 ]; then
      echo "-1:0:none"
    else
      echo "${rss_sum}:${proc_cnt}:${pids}"
    fi
  ' 2>/dev/null || echo "-1:0:none"
}

sample_error_logs() {
  local since_arg="$1"
  if ! command -v docker >/dev/null 2>&1 || ! docker inspect "$GRAFANA_CONTAINER" >/dev/null 2>&1; then
    echo "-1:-1:-1"
    return 0
  fi
  local logs=""
  if [[ -n "$since_arg" ]]; then
    logs="$(docker logs --since "$since_arg" "$GRAFANA_CONTAINER" 2>&1 || true)"
  else
    logs="$(docker logs --tail 500 "$GRAFANA_CONTAINER" 2>&1 || true)"
  fi
  python3 -c '
import sys
text = sys.stdin.read()
total_err = 0
plugin_err = 0
panics = 0
for line in text.splitlines():
    low = line.lower()
    if ("panic:" in low) or ("fatal error:" in low) or ("runtime error:" in low):
        panics += 1
    is_err = ("lvl=eror" in low) or ("level=error" in low) or ("panic:" in low) or ("fatal" in low)
    if is_err:
        total_err += 1
        if "crimsongate" in low:
            plugin_err += 1
print(f"{total_err}:{plugin_err}:{panics}")
' <<<"$logs"
}

sample_go_metrics() {
  local metrics_raw=""
  metrics_raw="$(grafana_curl GET "/metrics" 2>/dev/null || true)"
  python3 -c '
import sys
raw = sys.stdin.read()
vals = {
    "go_goroutines": -1.0,
    "go_memstats_alloc_bytes": -1.0,
    "go_memstats_heap_inuse_bytes": -1.0,
    "go_memstats_sys_bytes": -1.0,
    "plugin_req_total": 0.0,
}
for line in raw.splitlines():
    if not line or line.startswith("#"):
        continue
    parts = line.split()
    if len(parts) < 2:
        continue
    key, val_s = parts[0], parts[-1]
    try:
        val = float(val_s)
    except ValueError:
        continue
    if key in ("go_goroutines", "go_memstats_alloc_bytes", "go_memstats_heap_inuse_bytes", "go_memstats_sys_bytes"):
        vals[key] = val
    elif key.startswith("grafana_plugin_request_total") and "crimsongate-datasource" in key:
        vals["plugin_req_total"] += val
out = [
    str(int(vals["go_goroutines"])),
    str(int(vals["go_memstats_alloc_bytes"])),
    str(int(vals["go_memstats_heap_inuse_bytes"])),
    str(int(vals["go_memstats_sys_bytes"])),
    str(int(vals["plugin_req_total"])),
]
print(":".join(out))
' <<<"$metrics_raw"
}

sample_query_latency() {
  local ds_uid="$1"
  local now_ms from_ms payload
  now_ms="$(python3 -c 'import time; print(int(time.time() * 1000))')"
  from_ms="$(( now_ms - 604800000 ))"
  payload="$(python3 -c '
import json, sys
uid, frm, to = sys.argv[1], sys.argv[2], sys.argv[3]
body = {
    "from": frm,
    "to": to,
    "queries": [
        {
            "refId": "A",
            "datasource": {"type": "crimsongate-datasource", "uid": uid},
            "format": "time_series",
            "rawSql": "SELECT $__timeGroupAlias(ts, '\''1h'\''), host, AVG(cpu) AS cpu FROM CG_METRICS.SERVER_METRICS WHERE $__timeFilter(ts) GROUP BY $__timeGroup(ts, '\''1h'\''), host ORDER BY 1, 2",
            "intervalMs": 3600000,
            "maxDataPoints": 200,
        },
        {
            "refId": "B",
            "datasource": {"type": "crimsongate-datasource", "uid": uid},
            "format": "table",
            "rawSql": "SELECT status, COUNT(*) AS cnt, SUM(amount) AS total_amount FROM CG_SALES.ORDERS GROUP BY status ORDER BY status",
        },
    ],
}
print(json.dumps(body))
' "$ds_uid" "$from_ms" "$now_ms")"

  local t0_ns t1_ns resp status_ok
  t0_ns="$(python3 -c 'import time; print(time.time_ns())')"
  resp="$(grafana_curl POST "/api/ds/query" "$payload" 2>/dev/null || true)"
  t1_ns="$(python3 -c 'import time; print(time.time_ns())')"

  status_ok="$(python3 -c '
import json, sys
raw = sys.stdin.read()
if not raw:
    print("error:empty_response:0")
    sys.exit(0)
try:
    doc = json.loads(raw)
except Exception:
    print("error:invalid_json:0")
    sys.exit(0)
results = doc.get("results") if isinstance(doc, dict) else None
if not isinstance(results, dict) or not results:
    label = "missing_results" if isinstance(doc, dict) else "query_failed"
    print(f"error:{label}:0")
    sys.exit(0)
rows = 0
for ref_id, res in results.items():
    if isinstance(res, dict) and res.get("error"):
        print(f"error:ref_{ref_id}_failed:0")
        sys.exit(0)
    frames = res.get("frames", []) if isinstance(res, dict) else []
    for fr in frames:
        values = fr.get("data", {}).get("values", []) if isinstance(fr, dict) else []
        if values and isinstance(values[0], list):
            rows += len(values[0])
print(f"ok:ok:{rows}")
' <<<"$resp")"

  local lat_ms
  lat_ms="$(python3 -c 'import sys; print(round((int(sys.argv[2]) - int(sys.argv[1])) / 1e6, 2))' "$t0_ns" "$t1_ns")"
  echo "${lat_ms}:${status_ok}"
}

sample_webhook_count() {
  if [[ -z "$WEBHOOK_URL" ]]; then
    echo "-1"
    return 0
  fi
  local resp=""
  resp="$(curl -sS -m 5 "$WEBHOOK_URL" 2>/dev/null || true)"
  if [[ -z "$resp" ]]; then
    echo "-1"
    return 0
  fi
  python3 -c '
import json, sys
try:
    doc = json.loads(sys.stdin.read())
    print(int(doc.get("count", -1)))
except Exception:
    print(-1)
' <<<"$resp"
}

if [[ ! -f "$CSV_FILE" ]]; then
  echo "timestamp_utc,sample_seq,elapsed_sec,plugin_rss_kb,plugin_procs,grafana_goroutines,grafana_alloc_bytes,grafana_heap_inuse_bytes,grafana_sys_bytes,plugin_requests_total,query_latency_ms,query_status,query_detail,query_rows,container_errors,plugin_errors,webhook_events,plugin_pids,plugin_panics" >"$CSV_FILE"
fi

DS_UID="$(resolve_datasource_uid)"

python3 -c '
import json, sys
meta = {
    "run_id": sys.argv[1],
    "grafana_url": sys.argv[2],
    "container": sys.argv[3],
    "datasource_uid": sys.argv[4],
    "interval_sec": int(sys.argv[5]),
    "duration_sec": int(sys.argv[6]),
    "once": sys.argv[7] == "1",
    "started_at_utc": sys.argv[8],
}
with open(sys.argv[9], "w", encoding="utf-8") as fh:
    json.dump(meta, fh, indent=2)
    fh.write("\n")
' "$RUN_ID" "$GRAFANA_URL" "$GRAFANA_CONTAINER" "$DS_UID" "$INTERVAL_SEC" "$DURATION_SEC" "$ONCE" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$META_FILE"

echo "CrimsonGate soak sampler -> ${RUN_DIR} (ds_uid=${DS_UID}, interval=${INTERVAL_SEC}s, once=${ONCE})"

START_EPOCH="$(date +%s)"
LAST_TS=""
SEQ=0

while true; do
  SEQ=$((SEQ + 1))
  NOW_EPOCH="$(date +%s)"
  ELAPSED="$(( NOW_EPOCH - START_EPOCH ))"
  TS_UTC="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

  IFS=':' read -r RSS_KB PROC_CNT PLUGIN_PIDS <<<"$(sample_plugin_rss_kb)"
  IFS=':' read -r GOROUTINES ALLOC_B HEAP_INUSE_B SYS_B PLUGIN_REQS <<<"$(sample_go_metrics)"
  IFS=':' read -r QUERY_LAT_MS QUERY_STATUS QUERY_DETAIL QUERY_ROWS <<<"$(sample_query_latency "$DS_UID")"
  IFS=':' read -r TOTAL_ERRS PLUGIN_ERRS PLUGIN_PANICS <<<"$(sample_error_logs "$LAST_TS")"
  WEBHOOK_CNT="$(sample_webhook_count)"

  LAST_TS="$TS_UTC"

  printf '%s,%d,%d,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s\n' \
    "$TS_UTC" "$SEQ" "$ELAPSED" "$RSS_KB" "$PROC_CNT" \
    "$GOROUTINES" "$ALLOC_B" "$HEAP_INUSE_B" "$SYS_B" "$PLUGIN_REQS" \
    "$QUERY_LAT_MS" "$QUERY_STATUS" "$QUERY_DETAIL" "$QUERY_ROWS" \
    "$TOTAL_ERRS" "$PLUGIN_ERRS" "$WEBHOOK_CNT" "$PLUGIN_PIDS" "$PLUGIN_PANICS" >>"$CSV_FILE"

  python3 -c '
import json, sys
a = sys.argv[1:]
rec = {
    "timestamp_utc": a[0],
    "sample_seq": int(a[1]),
    "elapsed_sec": int(a[2]),
    "plugin_rss_kb": int(a[3]),
    "plugin_procs": int(a[4]),
    "grafana_goroutines": int(a[5]),
    "grafana_alloc_bytes": int(a[6]),
    "grafana_heap_inuse_bytes": int(a[7]),
    "grafana_sys_bytes": int(a[8]),
    "plugin_requests_total": int(a[9]),
    "query_latency_ms": float(a[10]),
    "query_status": a[11],
    "query_detail": a[12],
    "query_rows": int(a[13]),
    "container_errors": int(a[14]),
    "plugin_errors": int(a[15]),
    "webhook_events": int(a[16]),
    "plugin_pids": a[17],
    "plugin_panics": int(a[18]),
}
print(json.dumps(rec, separators=(",", ":")))
' "$TS_UTC" "$SEQ" "$ELAPSED" "$RSS_KB" "$PROC_CNT" \
  "$GOROUTINES" "$ALLOC_B" "$HEAP_INUSE_B" "$SYS_B" "$PLUGIN_REQS" \
  "$QUERY_LAT_MS" "$QUERY_STATUS" "$QUERY_DETAIL" "$QUERY_ROWS" \
  "$TOTAL_ERRS" "$PLUGIN_ERRS" "$WEBHOOK_CNT" "$PLUGIN_PIDS" "$PLUGIN_PANICS" >>"$JSONL_FILE"

  if [[ "$ONCE" -eq 1 ]]; then
    break
  fi

  NEXT_ELAPSED="$(( ($(date +%s) - START_EPOCH) + INTERVAL_SEC ))"
  if [[ "$NEXT_ELAPSED" -gt "$DURATION_SEC" ]]; then
    break
  fi

  sleep "$INTERVAL_SEC"
done

echo "Completed ${SEQ} sample(s). Output: ${JSONL_FILE} and ${CSV_FILE}"
