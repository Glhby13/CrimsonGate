#!/usr/bin/env bash
# End-to-end Grafana Unified Alerting verification for CrimsonGate.
# Compatible with Grafana 10.4.7 and 13.3.2+.
# Never logs datasource credentials or secrets.

set -euo pipefail

GRAFANA_URL="${GRAFANA_URL:-http://127.0.0.1:3000}"
WEBHOOK_URL="${WEBHOOK_URL:-http://127.0.0.1:8088}"
WEBHOOK_TARGET_URL="${WEBHOOK_TARGET_URL:-http://alert-webhook:8080/alerts}"
DS_UID="${DS_UID:-}"
GRAFANA_USER="${GRAFANA_USER:-}"
GRAFANA_PASSWORD="${GRAFANA_PASSWORD:-}"
POLL_TIMEOUT="${POLL_TIMEOUT:-90}"
POLL_INTERVAL="${POLL_INTERVAL:-2}"

usage() {
  cat <<EOF
Usage: $0 [options]

Options:
  --grafana-url <url>         Grafana base URL (default: http://127.0.0.1:3000)
  --webhook-url <url>         Host-reachable webhook receiver URL (default: http://127.0.0.1:8088)
  --webhook-target-url <url>  Grafana-reachable webhook POST target (default: http://alert-webhook:8080/alerts)
  --ds-uid <uid>              CrimsonGate datasource UID (auto-detected if omitted)
  --timeout <seconds>         Max wait per state transition (default: 90)
  -h, --help                  Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --grafana-url)
      GRAFANA_URL="${2:?missing value for --grafana-url}"
      shift 2
      ;;
    --grafana-url=*)
      GRAFANA_URL="${1#*=}"
      shift
      ;;
    --webhook-url)
      WEBHOOK_URL="${2:?missing value for --webhook-url}"
      shift 2
      ;;
    --webhook-url=*)
      WEBHOOK_URL="${1#*=}"
      shift
      ;;
    --webhook-target-url)
      WEBHOOK_TARGET_URL="${2:?missing value for --webhook-target-url}"
      shift 2
      ;;
    --webhook-target-url=*)
      WEBHOOK_TARGET_URL="${1#*=}"
      shift
      ;;
    --ds-uid)
      DS_UID="${2:?missing value for --ds-uid}"
      shift 2
      ;;
    --ds-uid=*)
      DS_UID="${1#*=}"
      shift
      ;;
    --timeout)
      POLL_TIMEOUT="${2:?missing value for --timeout}"
      shift 2
      ;;
    --timeout=*)
      POLL_TIMEOUT="${1#*=}"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

GRAFANA_URL="${GRAFANA_URL%/}"
WEBHOOK_URL="${WEBHOOK_URL%/}"

RUN_ID="cg$(date +%s)$$RANDOM"
RUN_ID="${RUN_ID:0:20}"
FOLDER_UID="cg-alert-${RUN_ID}"
FOLDER_TITLE="CrimsonGate Alert E2E (${RUN_ID})"
CP_UID="cg-cp-${RUN_ID}"
CP_NAME="crimsongate-webhook-${RUN_ID}"
RULE1_UID="cg-r1-${RUN_ID}"
RULE2_UID="cg-r2-${RUN_ID}"
RULE3_UID="cg-r3-${RUN_ID}"
RULE_GROUP="cg-e2e-group-${RUN_ID}"

TMP_DIR="$(mktemp -d)"
ORIG_POLICIES_FILE="${TMP_DIR}/orig_policies.json"
POLICIES_MODIFIED=0
CP_CREATED=0
FOLDER_CREATED=0
CREATED_RULES=()

PASS_COUNT=0
FAIL_COUNT=0
SUMMARY_LINES=()

record_result() {
  local status="$1"
  local label="$2"
  local detail="${3:-}"
  if [[ "$status" == "PASS" ]]; then
    PASS_COUNT=$((PASS_COUNT + 1))
    SUMMARY_LINES+=("  [PASS] ${label}${detail:+ — ${detail}}")
    echo "[PASS] ${label}${detail:+ — ${detail}}"
  else
    FAIL_COUNT=$((FAIL_COUNT + 1))
    SUMMARY_LINES+=("  [FAIL] ${label}${detail:+ — ${detail}}")
    echo "[FAIL] ${label}${detail:+ — ${detail}}" >&2
  fi
}

CURL_AUTH_ARGS=()
setup_grafana_auth() {
  local code
  code="$(curl -sS -o /dev/null -w '%{http_code}' "${GRAFANA_URL}/api/org" || echo "000")"
  if [[ "$code" == "200" ]]; then
    return 0
  fi
  local user="${GRAFANA_USER:-admin}"
  local pass="${GRAFANA_PASSWORD:-admin}"
  local netrc_file="${TMP_DIR}/grafana.netrc"
  local host
  host="$(python3 -c 'import urllib.parse, sys; u = urllib.parse.urlparse(sys.argv[1]); print(u.hostname or "127.0.0.1")' "${GRAFANA_URL}")"
  umask 077
  printf 'machine %s login %s password %s\n' "$host" "$user" "$pass" > "$netrc_file"
  CURL_AUTH_ARGS=(--netrc-file "$netrc_file")
}

gf_api() {
  local method="$1"
  local path="$2"
  local body_file="${3:-}"
  local out_file="${TMP_DIR}/resp_body.json"
  local args=(-sS -X "$method" -H "Accept: application/json" -H "X-Disable-Provenance: true")
  if [[ ${#CURL_AUTH_ARGS[@]} -gt 0 ]]; then
    args+=("${CURL_AUTH_ARGS[@]}")
  fi
  if [[ -n "$body_file" ]]; then
    args+=(-H "Content-Type: application/json" --data-binary "@${body_file}")
  fi
  local http_code
  http_code="$(curl "${args[@]}" -o "$out_file" -w '%{http_code}' "${GRAFANA_URL}${path}")"
  printf '%s' "$http_code"
}

cleanup() {
  set +e
  if [[ ${#CREATED_RULES[@]} -gt 0 ]]; then
    for ruid in "${CREATED_RULES[@]}"; do
      gf_api DELETE "/api/v1/provisioning/alert-rules/${ruid}" >/dev/null 2>&1 || true
    done
  fi
  if [[ "$POLICIES_MODIFIED" -eq 1 && -s "$ORIG_POLICIES_FILE" ]]; then
    local restore_code
    restore_code="$(gf_api PUT "/api/v1/provisioning/policies" "$ORIG_POLICIES_FILE" 2>/dev/null || echo "000")"
    if [[ "$restore_code" != "200" && "$restore_code" != "202" ]]; then
      local backup_dir="${HOME}/.cache/crimsongate"
      mkdir -p "$backup_dir"
      local backup_path="${backup_dir}/alerting-policy-backup-${RUN_ID}.json"
      cp "$ORIG_POLICIES_FILE" "$backup_path"
      chmod 600 "$backup_path"
      echo "WARN: failed to restore Grafana notification policies (HTTP ${restore_code}); backup preserved at ${backup_path}" >&2
    fi
  fi
  if [[ "$CP_CREATED" -eq 1 ]]; then
    gf_api DELETE "/api/v1/provisioning/contact-points/${CP_UID}" >/dev/null 2>&1 || true
  fi
  if [[ "$FOLDER_CREATED" -eq 1 ]]; then
    gf_api DELETE "/api/folders/${FOLDER_UID}?forceDeleteRules=true" >/dev/null 2>&1 || true
  fi
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT

echo "=== CrimsonGate Unified Alerting E2E Verification ==="
echo "Grafana URL : ${GRAFANA_URL}"
echo "Webhook URL : ${WEBHOOK_URL} (target: ${WEBHOOK_TARGET_URL})"

# 1. Preflight: Grafana health & version + Webhook health
setup_grafana_auth
code="$(gf_api GET "/api/health")"
if [[ "$code" != "200" ]]; then
  record_result FAIL "Grafana health check" "HTTP ${code} from ${GRAFANA_URL}/api/health"
  exit 1
fi
GRAFANA_VER="$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("version","unknown"))' "${TMP_DIR}/resp_body.json")"
record_result PASS "Grafana reachable" "version=${GRAFANA_VER}"

wh_code="$(curl -sS -o /dev/null -w '%{http_code}' "${WEBHOOK_URL}/healthz" || echo "000")"
if [[ "$wh_code" != "200" ]]; then
  record_result FAIL "Webhook receiver health check" "HTTP ${wh_code} from ${WEBHOOK_URL}/healthz"
  exit 1
fi
record_result PASS "Webhook receiver reachable" "${WEBHOOK_URL}/healthz"

# 2. Auto-detect or verify CrimsonGate datasource UID
if [[ -z "$DS_UID" ]]; then
  code="$(gf_api GET "/api/datasources")"
  if [[ "$code" != "200" ]]; then
    record_result FAIL "List datasources" "HTTP ${code}"
    exit 1
  fi
  DS_UID="$(python3 - "${TMP_DIR}/resp_body.json" <<'PY'
import json, sys
items = json.load(open(sys.argv[1]))
for ds in items:
    if ds.get("type") == "crimsongate-datasource":
        print(ds.get("uid", ""))
        break
PY
)"
fi

if [[ -z "$DS_UID" ]]; then
  record_result FAIL "Resolve CrimsonGate datasource" "No datasource of type crimsongate-datasource found"
  exit 1
fi

code="$(gf_api GET "/api/datasources/uid/${DS_UID}/health")"
if [[ "$code" != "200" ]]; then
  record_result FAIL "CrimsonGate datasource health" "UID=${DS_UID} returned HTTP ${code}"
  exit 1
fi
ds_status="$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("status",""))' "${TMP_DIR}/resp_body.json")"
ds_status_upper="$(printf '%s' "$ds_status" | tr '[:lower:]' '[:upper:]')"
if [[ "$ds_status_upper" != "OK" ]]; then
  record_result FAIL "CrimsonGate datasource health" "UID=${DS_UID} status=${ds_status}"
  exit 1
fi
record_result PASS "CrimsonGate datasource healthy" "UID=${DS_UID}"

# 3. Create temporary folder for alert rules
cat > "${TMP_DIR}/folder.json" <<JSON
{
  "uid": "${FOLDER_UID}",
  "title": "${FOLDER_TITLE}"
}
JSON
code="$(gf_api POST "/api/folders" "${TMP_DIR}/folder.json")"
if [[ "$code" != "200" ]]; then
  record_result FAIL "Create alert folder" "HTTP ${code}"
  exit 1
fi
FOLDER_CREATED=1

# 4. Configure contact point & notification policy
cat > "${TMP_DIR}/contact_point.json" <<JSON
{
  "uid": "${CP_UID}",
  "name": "${CP_NAME}",
  "type": "webhook",
  "settings": {
    "url": "${WEBHOOK_TARGET_URL}",
    "httpMethod": "POST"
  },
  "disableResolveMessage": false
}
JSON

code="$(gf_api POST "/api/v1/provisioning/contact-points" "${TMP_DIR}/contact_point.json")"
if [[ "$code" != "202" && "$code" != "200" && "$code" != "201" ]]; then
  record_result FAIL "Create webhook contact point" "HTTP ${code}"
  exit 1
fi
CP_CREATED=1
record_result PASS "Created webhook contact point" "name=${CP_NAME}"

code="$(gf_api GET "/api/v1/provisioning/policies")"
if [[ "$code" != "200" ]]; then
  record_result FAIL "Fetch notification policies" "HTTP ${code}"
  exit 1
fi
cp "${TMP_DIR}/resp_body.json" "$ORIG_POLICIES_FILE"

python3 - "$ORIG_POLICIES_FILE" "${TMP_DIR}/new_policies.json" "$CP_NAME" "$RUN_ID" <<'PY'
import copy, json, sys

orig_path, out_path, cp_name, run_id = sys.argv[1:5]
tree = json.load(open(orig_path))
updated = copy.deepcopy(tree)
if not updated.get("receiver"):
    updated["receiver"] = cp_name
routes = list(updated.get("routes") or [])
routes.insert(0, {
    "receiver": cp_name,
    "object_matchers": [["cg_e2e_run", "=", run_id]],
    "group_by": ["alertname", "cg_case"],
    "group_wait": "2s",
    "group_interval": "2s",
    "repeat_interval": "10s",
    "continue": False,
})
updated["routes"] = routes
with open(out_path, "w", encoding="utf-8") as fh:
    json.dump(updated, fh)
PY

code="$(gf_api PUT "/api/v1/provisioning/policies" "${TMP_DIR}/new_policies.json")"
if [[ "$code" != "202" && "$code" != "200" ]]; then
  record_result FAIL "Update notification policy" "HTTP ${code}"
  exit 1
fi
POLICIES_MODIFIED=1
record_result PASS "Configured notification policy route" "group_wait=2s, group_interval=2s, repeat_interval=10s"

# Clear webhook events before rules run
del_code="$(curl -sS -X DELETE -o /dev/null -w '%{http_code}' "${WEBHOOK_URL}/alerts")"
if [[ "$del_code" != "200" ]]; then
  record_result FAIL "Clear webhook events" "HTTP ${del_code}"
  exit 1
fi
record_result PASS "Cleared webhook events" "DELETE /alerts -> 200"

# Helper to build rule JSON compatible with Grafana 10.4.7 and 13.3.2
write_rule_json() {
  local out_path="$1"
  local rule_uid="$2"
  local title="$3"
  local raw_sql="$4"
  local threshold="$5"
  local no_data_state="$6"
  local exec_err_state="$7"
  local case_label="$8"

  python3 - "$out_path" "$rule_uid" "$FOLDER_UID" "$RULE_GROUP" "$title" "$DS_UID" "$raw_sql" "$threshold" "$no_data_state" "$exec_err_state" "$RUN_ID" "$case_label" <<'PY'
import json, sys

(
    out_path,
    rule_uid,
    folder_uid,
    rule_group,
    title,
    ds_uid,
    raw_sql,
    threshold_str,
    no_data_state,
    exec_err_state,
    run_id,
    case_label,
) = sys.argv[1:13]
threshold = float(threshold_str)

rule = {
    "uid": rule_uid,
    "orgID": 1,
    "folderUID": folder_uid,
    "ruleGroup": rule_group,
    "title": title,
    "condition": "C",
    "for": "0s",
    "noDataState": no_data_state,
    "execErrState": exec_err_state,
    "annotations": {
        "summary": f"CrimsonGate e2e {case_label}"
    },
    "labels": {
        "cg_e2e_run": run_id,
        "cg_case": case_label
    },
    "data": [
        {
            "refId": "A",
            "queryType": "",
            "relativeTimeRange": {"from": 600, "to": 0},
            "datasourceUid": ds_uid,
            "model": {
                "refId": "A",
                "datasource": {"type": "crimsongate-datasource", "uid": ds_uid},
                "editorMode": "code",
                "format": "table",
                "rawSql": raw_sql
            }
        },
        {
            "refId": "B",
            "queryType": "",
            "relativeTimeRange": {"from": 600, "to": 0},
            "datasourceUid": "__expr__",
            "model": {
                "refId": "B",
                "datasource": {"type": "__expr__", "uid": "__expr__"},
                "type": "reduce",
                "expression": "A",
                "reducer": "last"
            }
        },
        {
            "refId": "C",
            "queryType": "",
            "relativeTimeRange": {"from": 600, "to": 0},
            "datasourceUid": "__expr__",
            "model": {
                "refId": "C",
                "datasource": {"type": "__expr__", "uid": "__expr__"},
                "type": "threshold",
                "expression": "B",
                "conditions": [
                    {
                        "evaluator": {"type": "gt", "params": [threshold]},
                        "operator": {"type": "and"},
                        "query": {"params": ["C"]},
                        "reducer": {"type": "last", "params": []},
                        "type": "query"
                    }
                ]
            }
        }
    ]
}

with open(out_path, "w", encoding="utf-8") as fh:
    json.dump(rule, fh)
PY
}

set_group_interval_fast() {
  local grp_file="${TMP_DIR}/rule_group.json"
  local code
  code="$(gf_api GET "/api/v1/provisioning/folder/${FOLDER_UID}/rule-groups/${RULE_GROUP}")"
  if [[ "$code" == "200" ]]; then
    python3 - "${TMP_DIR}/resp_body.json" "$grp_file" <<'PY'
import json, sys
g = json.load(open(sys.argv[1]))
g["interval"] = 10
with open(sys.argv[2], "w", encoding="utf-8") as fh:
    json.dump(g, fh)
PY
    gf_api PUT "/api/v1/provisioning/folder/${FOLDER_UID}/rule-groups/${RULE_GROUP}" "$grp_file" >/dev/null 2>&1 || true
  fi
}

wait_for_webhook_alert() {
  local case_label="$1"
  local expected_status="$2"
  local deadline=$((SECONDS + POLL_TIMEOUT))
  local events_file="${TMP_DIR}/webhook_events.json"

  while (( SECONDS < deadline )); do
    if curl -sS "${WEBHOOK_URL}/alerts" -o "$events_file" 2>/dev/null; then
      if python3 - "$events_file" "$RUN_ID" "$case_label" "$expected_status" <<'PY'
import json, sys

events_path, run_id, case_label, expected_status = sys.argv[1:5]
data = json.load(open(events_path))
for ev in data.get("events", []):
    payload = ev.get("payload")
    if not isinstance(payload, dict):
        continue
    top_status = str(payload.get("status", "")).lower()
    for alert in payload.get("alerts") or []:
        labels = alert.get("labels") or {}
        a_status = str(alert.get("status") or top_status).lower()
        if labels.get("cg_e2e_run") == run_id and labels.get("cg_case") == case_label:
            if a_status == expected_status.lower():
                sys.exit(0)
        # Also match DatasourceNoData / DatasourceError wrapper alerts carrying rulename/labels
        if labels.get("cg_e2e_run") == run_id and expected_status.lower() == "firing" and a_status == "firing":
            if labels.get("cg_case") == case_label:
                sys.exit(0)
sys.exit(1)
PY
      then
        return 0
      fi
    fi
    sleep "$POLL_INTERVAL"
  done
  return 1
}

wait_for_grafana_rule_state() {
  local rule_uid="$1"
  local case_label="$2"
  local match_mode="$3" # nodata | error | alerting
  local deadline=$((SECONDS + POLL_TIMEOUT))

  while (( SECONDS < deadline )); do
    local code
    code="$(gf_api GET "/api/prometheus/grafana/api/v1/rules")"
    if [[ "$code" == "200" ]]; then
      if python3 - "${TMP_DIR}/resp_body.json" "$rule_uid" "$RUN_ID" "$case_label" "$match_mode" <<'PY'
import json, sys

path, rule_uid, run_id, case_label, mode = sys.argv[1:6]
doc = json.load(open(path))
groups = (doc.get("data") or {}).get("groups") or []
for grp in groups:
    for r in grp.get("rules") or []:
        labels = r.get("labels") or {}
        uid_match = (r.get("uid") == rule_uid) or (labels.get("cg_e2e_run") == run_id and labels.get("cg_case") == case_label)
        if not uid_match:
            continue
        state = str(r.get("state", "")).lower()
        health = str(r.get("health", "")).lower()
        last_err = str(r.get("lastError") or "")
        alerts = r.get("alerts") or []
        if mode == "nodata":
            if health == "nodata" or state in ("firing", "alerting"):
                sys.exit(0)
            for a in alerts:
                al = a.get("labels") or {}
                if al.get("alertname") == "DatasourceNoData" or str(a.get("state", "")).lower() in ("alerting", "firing", "nodata"):
                    sys.exit(0)
        elif mode == "error":
            if health == "error" or bool(last_err) or state in ("firing", "alerting", "error"):
                if health == "error" or bool(last_err):
                    sys.exit(0)
                for a in alerts:
                    al = a.get("labels") or {}
                    if al.get("alertname") == "DatasourceError":
                        sys.exit(0)
        elif mode == "alerting":
            if state in ("firing", "alerting"):
                sys.exit(0)
sys.exit(1)
PY
      then
        return 0
      fi
    fi
    sleep "$POLL_INTERVAL"
  done
  return 1
}

# ==============================================================================
# Rule 1: Firing -> Resolved
# ==============================================================================
write_rule_json "${TMP_DIR}/rule1.json" "$RULE1_UID" "CG Firing-Resolve ${RUN_ID}" \
  "SELECT 100 AS val FROM DUAL" "50" "NoData" "Error" "firing_resolve"

code="$(gf_api POST "/api/v1/provisioning/alert-rules" "${TMP_DIR}/rule1.json")"
if [[ "$code" != "201" && "$code" != "200" ]]; then
  record_result FAIL "Rule 1 create (Firing)" "HTTP ${code}"
else
  CREATED_RULES+=("$RULE1_UID")
  set_group_interval_fast
  if wait_for_webhook_alert "firing_resolve" "firing"; then
    record_result PASS "Rule 1 Firing -> webhook" "SELECT 100 AS val FROM DUAL > 50 triggered firing webhook"
  else
    record_result FAIL "Rule 1 Firing -> webhook" "Timed out waiting for firing webhook event"
  fi

  # Update Rule 1 query to SELECT 0 AS val FROM DUAL so it resolves
  write_rule_json "${TMP_DIR}/rule1_resolve.json" "$RULE1_UID" "CG Firing-Resolve ${RUN_ID}" \
    "SELECT 0 AS val FROM DUAL" "50" "NoData" "Error" "firing_resolve"
  up_code="$(gf_api PUT "/api/v1/provisioning/alert-rules/${RULE1_UID}" "${TMP_DIR}/rule1_resolve.json")"
  if [[ "$up_code" != "200" ]]; then
    record_result FAIL "Rule 1 update for Resolve" "HTTP ${up_code}"
  else
    set_group_interval_fast
    if wait_for_webhook_alert "firing_resolve" "resolved"; then
      record_result PASS "Rule 1 Resolve -> webhook" "SELECT 0 AS val FROM DUAL <= 50 triggered resolved webhook"
    else
      record_result FAIL "Rule 1 Resolve -> webhook" "Timed out waiting for resolved webhook event"
    fi
  fi
fi

# ==============================================================================
# Rule 2: NoData (0 rows with noDataState=Alerting)
# ==============================================================================
write_rule_json "${TMP_DIR}/rule2.json" "$RULE2_UID" "CG NoData ${RUN_ID}" \
  "SELECT 1 AS val FROM DUAL WHERE 1=0" "50" "Alerting" "Error" "nodata_case"

code="$(gf_api POST "/api/v1/provisioning/alert-rules" "${TMP_DIR}/rule2.json")"
if [[ "$code" != "201" && "$code" != "200" ]]; then
  record_result FAIL "Rule 2 create (NoData)" "HTTP ${code}"
else
  CREATED_RULES+=("$RULE2_UID")
  set_group_interval_fast
  state_ok=0
  wh_ok=0
  if wait_for_grafana_rule_state "$RULE2_UID" "nodata_case" "nodata"; then
    state_ok=1
  fi
  if wait_for_webhook_alert "nodata_case" "firing"; then
    wh_ok=1
  fi
  if [[ "$state_ok" -eq 1 && "$wh_ok" -eq 1 ]]; then
    record_result PASS "Rule 2 NoData state & webhook" "Grafana rule state=Alerting/NoData and firing webhook received"
  else
    record_result FAIL "Rule 2 NoData verification" "state_ok=${state_ok}, webhook_ok=${wh_ok} within ${POLL_TIMEOUT}s"
  fi
fi

# ==============================================================================
# Rule 3: Error (invalid SQL / nonexistent table with execErrState=Error)
# ==============================================================================
write_rule_json "${TMP_DIR}/rule3.json" "$RULE3_UID" "CG ExecError ${RUN_ID}" \
  "SELECT val FROM CG_METRICS.NONEXISTENT_ALERT_TABLE_E2E" "50" "NoData" "Error" "error_case"

code="$(gf_api POST "/api/v1/provisioning/alert-rules" "${TMP_DIR}/rule3.json")"
if [[ "$code" != "201" && "$code" != "200" ]]; then
  record_result FAIL "Rule 3 create (Error)" "HTTP ${code}"
else
  CREATED_RULES+=("$RULE3_UID")
  set_group_interval_fast
  err_state_ok=0
  err_wh_ok=0
  if wait_for_grafana_rule_state "$RULE3_UID" "error_case" "error"; then
    err_state_ok=1
  fi
  if wait_for_webhook_alert "error_case" "firing"; then
    err_wh_ok=1
  fi
  if [[ "$err_state_ok" -eq 1 && "$err_wh_ok" -eq 1 ]]; then
    record_result PASS "Rule 3 Error state & webhook" "Grafana rule health=error (DatasourceError) and webhook received"
  else
    record_result FAIL "Rule 3 Error verification" "state_ok=${err_state_ok}, webhook_ok=${err_wh_ok} within ${POLL_TIMEOUT}s"
  fi
fi

echo ""
echo "=== Alerting Verification Summary (Grafana ${GRAFANA_VER}) ==="
for line in "${SUMMARY_LINES[@]}"; do
  echo "$line"
done
echo "Total: ${PASS_COUNT} passed, ${FAIL_COUNT} failed"

if [[ "$FAIL_COUNT" -gt 0 ]]; then
  exit 1
fi
exit 0
