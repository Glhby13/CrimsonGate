#!/usr/bin/env bash
# End-to-end CrimsonGate plugin upgrade verification:
# GitHub release v0.2.3-beta -> current local dist/ WITHOUT modifying Grafana's SQLite DB
# or re-saving any datasource or dashboard.
# Never logs RO_PASSWORD or any secret.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../../.." && pwd)"

LEGACY_TAG="${LEGACY_TAG:-v0.2.3-beta}"
GH_REPO="${GH_REPO:-Glhby13/CrimsonGate}"
GRAFANA_IMAGE="${GRAFANA_IMAGE:-grafana/grafana-enterprise}"
GRAFANA_VERSION="${GRAFANA_VERSION:-13.3.2}"
CACHE_ROOT="${CACHE_ROOT:-${HOME}/.cache/crimsongate/upgrade-test}"
DIST_DIR="${DIST_DIR:-${REPO_ROOT}/dist}"
ENV_FILE="${ENV_FILE:-${REPO_ROOT}/.env}"
DOCKER_NETWORK="${DOCKER_NETWORK:-}"
ORACLE_HOST="${ORACLE_HOST:-oracle}"
ORACLE_PORT="${ORACLE_PORT:-1521}"
ORACLE_SERVICE="${ORACLE_SERVICE:-FREEPDB1}"
ORACLE_USER="${ORACLE_USER:-GRAFANA_RO}"
HOST_PORT="${HOST_PORT:-0}" # 0 = ephemeral loopback port chosen by Docker
STARTUP_TIMEOUT="${STARTUP_TIMEOUT:-90}"

usage() {
  cat <<EOF
Usage: $0 [options]

Options:
  --grafana-version <ver>   Grafana version >=13.0.0 for v0.2.3-beta compatibility (default: 13.3.2)
  --grafana-image <image>   Grafana Docker image repo (default: grafana/grafana-enterprise)
  --network <name>          Docker network reaching Oracle alias 'oracle' (auto-detected if omitted)
  --oracle-host <host>      Oracle host inside Docker network (default: oracle)
  --oracle-port <port>      Oracle port (default: 1521)
  --oracle-service <svc>    Oracle service name (default: FREEPDB1)
  --dist-dir <path>         Path to current built plugin dist/ (default: <repo>/dist)
  --cache-dir <path>        Cache dir for release zip & Grafana data (default: ~/.cache/crimsongate/upgrade-test)
  -h, --help                Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --grafana-version)
      GRAFANA_VERSION="${2:?missing value for --grafana-version}"
      shift 2
      ;;
    --grafana-version=*)
      GRAFANA_VERSION="${1#*=}"
      shift
      ;;
    --grafana-image)
      GRAFANA_IMAGE="${2:?missing value for --grafana-image}"
      shift 2
      ;;
    --grafana-image=*)
      GRAFANA_IMAGE="${1#*=}"
      shift
      ;;
    --network)
      DOCKER_NETWORK="${2:?missing value for --network}"
      shift 2
      ;;
    --network=*)
      DOCKER_NETWORK="${1#*=}"
      shift
      ;;
    --oracle-host)
      ORACLE_HOST="${2:?missing value for --oracle-host}"
      shift 2
      ;;
    --oracle-host=*)
      ORACLE_HOST="${1#*=}"
      shift
      ;;
    --oracle-port)
      ORACLE_PORT="${2:?missing value for --oracle-port}"
      shift 2
      ;;
    --oracle-port=*)
      ORACLE_PORT="${1#*=}"
      shift
      ;;
    --oracle-service)
      ORACLE_SERVICE="${2:?missing value for --oracle-service}"
      shift 2
      ;;
    --oracle-service=*)
      ORACLE_SERVICE="${1#*=}"
      shift
      ;;
    --dist-dir)
      DIST_DIR="${2:?missing value for --dist-dir}"
      shift 2
      ;;
    --dist-dir=*)
      DIST_DIR="${1#*=}"
      shift
      ;;
    --cache-dir)
      CACHE_ROOT="${2:?missing value for --cache-dir}"
      shift 2
      ;;
    --cache-dir=*)
      CACHE_ROOT="${1#*=}"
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

# Enforce Grafana >= 13.0.0 because v0.2.3-beta declares grafanaDependency >=13.0.0
gf_major="${GRAFANA_VERSION%%.*}"
if [[ "$gf_major" =~ ^[0-9]+$ ]] && (( gf_major < 13 )); then
  echo "ERROR: ${LEGACY_TAG} declares grafanaDependency '>=13.0.0'; got GRAFANA_VERSION=${GRAFANA_VERSION}" >&2
  exit 2
fi

if [[ ! -f "${DIST_DIR}/plugin.json" ]]; then
  echo "ERROR: Local build not found at ${DIST_DIR}/plugin.json. Build dist/ before running upgrade verification." >&2
  exit 1
fi

FIXTURE_DASHBOARD="${SCRIPT_DIR}/legacy-dashboard-v0.2.3.json"
if [[ ! -f "$FIXTURE_DASHBOARD" ]]; then
  echo "ERROR: Missing fixture dashboard ${FIXTURE_DASHBOARD}" >&2
  exit 1
fi

CONTAINER_NAME="crimsongate-upgrade-e2e-$$"
TMP_DIR="$(mktemp -d)"
umask 077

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

cleanup() {
  set +e
  docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT

# Verify ENV_FILE exists and defines non-empty RO_PASSWORD without ever loading it into shell vars
check_ro_password_file() {
  if [[ ! -f "$ENV_FILE" ]]; then
    echo "ERROR: ${ENV_FILE} was not found (required for RO_PASSWORD)." >&2
    exit 1
  fi
  if ! python3 -I - "$ENV_FILE" <<'PY'
import sys
found = False
with open(sys.argv[1], "r", encoding="utf-8") as fh:
    for raw in fh:
        line = raw.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        if k.strip() == "RO_PASSWORD":
            v = v.strip()
            if len(v) >= 2 and v[0] == v[-1] and v[0] in ("'", '"'):
                v = v[1:-1]
            found = bool(v)
raise SystemExit(0 if found else 1)
PY
  then
    echo "ERROR: RO_PASSWORD is missing or empty in ${ENV_FILE}." >&2
    exit 1
  fi
}

detect_docker_network() {
  if [[ -n "$DOCKER_NETWORK" ]]; then
    return 0
  fi
  # Prefer the network attached to a running compose oracle container, else *_default for CrimsonGate
  DOCKER_NETWORK="$(python3 - <<'PY'
import json, subprocess

out = subprocess.check_output(
    ["docker", "ps", "--format", "{{.Names}}"], text=True
).splitlines()
candidates = [n for n in out if "oracle" in n.lower() or "crimsongate" in n.lower()]
for name in candidates:
    info = json.loads(subprocess.check_output(["docker", "inspect", name], text=True))
    nets = list((info[0].get("NetworkSettings") or {}).get("Networks", {}).keys())
    for net in nets:
        if net != "bridge":
            print(net)
            raise SystemExit(0)

nets = subprocess.check_output(["docker", "network", "ls", "--format", "{{.Name}}"], text=True).splitlines()
for net in nets:
    if "crimsongate" in net.lower() and net.endswith("_default"):
        print(net)
        raise SystemExit(0)
for net in nets:
    if "crimsongate" in net.lower():
        print(net)
        raise SystemExit(0)
PY
)"
  if [[ -z "$DOCKER_NETWORK" ]]; then
    echo "ERROR: Could not auto-detect CrimsonGate Docker network. Pass --network <name>." >&2
    exit 1
  fi
}

echo "=== CrimsonGate Upgrade Path Verification (${LEGACY_TAG} -> local dist/) ==="
check_ro_password_file
detect_docker_network

RELEASE_CACHE_DIR="${CACHE_ROOT}/releases/${LEGACY_TAG}"
DATA_DIR="${CACHE_ROOT}/data"
PLUGINS_STAGE_DIR="${CACHE_ROOT}/plugins/crimsongate-datasource"

mkdir -p "$RELEASE_CACHE_DIR"

# 1. Download v0.2.3-beta release zip if not cached
ZIP_FILE="$(find "$RELEASE_CACHE_DIR" -maxdepth 1 -name 'crimsongate-datasource-*.zip' | head -n 1 || true)"
if [[ -z "$ZIP_FILE" ]]; then
  echo "Downloading ${LEGACY_TAG} asset into ${RELEASE_CACHE_DIR}..."
  gh release download "$LEGACY_TAG" \
    --repo "$GH_REPO" \
    -p 'crimsongate-datasource-*.zip' \
    -p 'crimsongate-datasource-*.zip.sha256' \
    -D "$RELEASE_CACHE_DIR"
  ZIP_FILE="$(find "$RELEASE_CACHE_DIR" -maxdepth 1 -name 'crimsongate-datasource-*.zip' | head -n 1 || true)"
fi

if [[ -z "$ZIP_FILE" || ! -f "$ZIP_FILE" ]]; then
  record_result FAIL "Download ${LEGACY_TAG} release archive" "No crimsongate-datasource-*.zip in ${RELEASE_CACHE_DIR}"
  exit 1
fi

SHA_FILE="${ZIP_FILE}.sha256"
if [[ ! -f "$SHA_FILE" ]]; then
  record_result FAIL "Verify ${LEGACY_TAG} SHA-256 checksum" "Missing required checksum file $(basename "$SHA_FILE")"
  exit 1
fi
(cd "$RELEASE_CACHE_DIR" && shasum -a 256 -c "$(basename "$SHA_FILE")" >/dev/null)
record_result PASS "Verified ${LEGACY_TAG} SHA-256 checksum" "$(basename "$ZIP_FILE")"

# Clean persistent SQLite data dir for a reproducible fresh v0.2.3-beta baseline, then preserve across Phase A -> B
rm -rf "$DATA_DIR" "$PLUGINS_STAGE_DIR"
mkdir -p "$DATA_DIR" "$PLUGINS_STAGE_DIR"

# Extract v0.2.3-beta into PLUGINS_STAGE_DIR
EXTRACT_TMP="${TMP_DIR}/extract_v023"
mkdir -p "$EXTRACT_TMP"
unzip -q "$ZIP_FILE" -d "$EXTRACT_TMP"
if [[ -f "${EXTRACT_TMP}/crimsongate-datasource/plugin.json" ]]; then
  cp -R "${EXTRACT_TMP}/crimsongate-datasource/." "$PLUGINS_STAGE_DIR/"
elif [[ -f "${EXTRACT_TMP}/plugin.json" ]]; then
  cp -R "${EXTRACT_TMP}/." "$PLUGINS_STAGE_DIR/"
else
  echo "ERROR: Unexpected archive layout in ${ZIP_FILE}" >&2
  exit 1
fi
chmod +x "$PLUGINS_STAGE_DIR"/gpx_crimsongate* 2>/dev/null || true

EXPECTED_LEGACY_VER="${LEGACY_TAG#v}"
LEGACY_PLUGIN_VER="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["info"]["version"])' "${PLUGINS_STAGE_DIR}/plugin.json")"
if [[ "$LEGACY_PLUGIN_VER" != "$EXPECTED_LEGACY_VER" ]]; then
  record_result FAIL "Verify ${LEGACY_TAG} archive version" "expected ${EXPECTED_LEGACY_VER}, got ${LEGACY_PLUGIN_VER}"
  exit 1
fi
TARGET_PLUGIN_VER="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["info"]["version"])' "${DIST_DIR}/plugin.json")"
echo "Docker network     : ${DOCKER_NETWORK}"
echo "Grafana image      : ${GRAFANA_IMAGE}:${GRAFANA_VERSION}"
echo "Phase A plugin ver : ${LEGACY_PLUGIN_VER}"
echo "Phase B plugin ver : ${TARGET_PLUGIN_VER}"

GRAFANA_BASE_URL=""

start_grafana_container() {
  docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true
  docker run -d \
    --name "$CONTAINER_NAME" \
    --user "$(id -u):$(id -g)" \
    --network "$DOCKER_NETWORK" \
    -p "127.0.0.1:${HOST_PORT}:3000" \
    -v "${DATA_DIR}:/var/lib/grafana" \
    -v "${PLUGINS_STAGE_DIR}:/var/lib/grafana/plugins/crimsongate-datasource:ro" \
    -e GF_AUTH_ANONYMOUS_ENABLED=true \
    -e GF_AUTH_ANONYMOUS_ORG_ROLE=Admin \
    -e GF_AUTH_BASIC_ENABLED=false \
    -e GF_DEFAULT_APP_MODE=development \
    -e GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=crimsongate-datasource \
    -e GF_ANALYTICS_REPORTING_ENABLED=false \
    -e GF_ANALYTICS_CHECK_FOR_UPDATES=false \
    "${GRAFANA_IMAGE}:${GRAFANA_VERSION}" >/dev/null

  local mapped
  mapped="$(docker port "$CONTAINER_NAME" 3000/tcp | head -n 1)"
  local port="${mapped##*:}"
  GRAFANA_BASE_URL="http://127.0.0.1:${port}"

  local deadline=$((SECONDS + STARTUP_TIMEOUT))
  while (( SECONDS < deadline )); do
    local code
    code="$(curl -sS -o /dev/null -w '%{http_code}' "${GRAFANA_BASE_URL}/api/health" 2>/dev/null || echo "000")"
    if [[ "$code" == "200" ]]; then
      return 0
    fi
    sleep 1
  done
  echo "ERROR: Grafana container ${CONTAINER_NAME} failed to become healthy within ${STARTUP_TIMEOUT}s" >&2
  docker logs --tail 40 "$CONTAINER_NAME" >&2 || true
  return 1
}

gf_req() {
  local method="$1"
  local path="$2"
  local body_file="${3:-}"
  local out_file="${TMP_DIR}/gf_resp.json"
  local args=(-sS -X "$method" -H "Accept: application/json")
  if [[ -n "$body_file" ]]; then
    args+=(-H "Content-Type: application/json" --data-binary "@${body_file}")
  fi
  curl "${args[@]}" -o "$out_file" -w '%{http_code}' "${GRAFANA_BASE_URL}${path}"
}

assert_plugin_version() {
  local phase_label="$1"
  local expected_ver="$2"
  local code="000"
  local attempt
  for attempt in $(seq 1 15); do
    code="$(gf_req GET "/api/plugins/crimsongate-datasource/settings")"
    if [[ "$code" == "200" ]]; then
      break
    fi
    sleep 1
  done
  if [[ "$code" != "200" ]]; then
    docker logs --tail 30 "$CONTAINER_NAME" >&2 || true
    record_result FAIL "${phase_label}: plugin settings API" "HTTP ${code}"
    return 1
  fi
  local actual_ver
  actual_ver="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("info",{}).get("version",""))' "${TMP_DIR}/gf_resp.json")"
  if [[ "$actual_ver" != "$expected_ver" ]]; then
    record_result FAIL "${phase_label}: plugin version check" "expected=${expected_ver}, actual=${actual_ver}"
    return 1
  fi
  record_result PASS "${phase_label}: plugin version loaded" "version=${actual_ver}"
}

assert_ds_health() {
  local phase_label="$1"
  local ds_uid="$2"
  local code
  code="$(gf_req GET "/api/datasources/uid/${ds_uid}/health")"
  if [[ "$code" != "200" ]]; then
    local msg
    msg="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("message",""))' "${TMP_DIR}/gf_resp.json" 2>/dev/null || true)"
    record_result FAIL "${phase_label}: datasource health" "HTTP ${code} ${msg}"
    return 1
  fi
  local st st_upper
  st="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("status",""))' "${TMP_DIR}/gf_resp.json")"
  st_upper="$(printf '%s' "$st" | tr '[:lower:]' '[:upper:]')"
  if [[ "$st_upper" != "OK" ]]; then
    record_result FAIL "${phase_label}: datasource health" "status=${st}"
    return 1
  fi
  record_result PASS "${phase_label}: datasource health OK" "uid=${ds_uid}"
}

run_saved_dashboard_queries() {
  local phase_label="$1"
  local ds_uid="$2"
  local dash_uid="$3"

  local code
  code="$(gf_req GET "/api/dashboards/uid/${dash_uid}")"
  if [[ "$code" != "200" ]]; then
    record_result FAIL "${phase_label}: fetch saved dashboard" "HTTP ${code}"
    return 1
  fi
  cp "${TMP_DIR}/gf_resp.json" "${TMP_DIR}/saved_dash.json"

  # Build /api/ds/query payloads directly from the saved dashboard JSON (no modifications)
  python3 - "${TMP_DIR}/saved_dash.json" "${TMP_DIR}" "$ds_uid" <<'PY'
import json, sys, time

dash_doc = json.load(open(sys.argv[1]))
tmp_dir = sys.argv[2]
ds_uid = sys.argv[3]
dash = dash_doc["dashboard"]

now_ms = int(time.time() * 1000)
from_ms = now_ms - 7 * 24 * 3600 * 1000  # 7d window covers 02_data.sql 168h seed

cases = []
for panel in dash.get("panels", []):
    for target in panel.get("targets", []):
        ref_id = target["refId"]
        cases.append((f"panel_{ref_id}", panel.get("title", ref_id), target))

for var in (dash.get("templating") or {}).get("list", []):
    vname = var["name"]
    vq = var.get("query")
    if isinstance(vq, str):
        model = {
            "refId": "OracleVariableQueryEditor-VariableQuery",
            "datasource": {"type": "crimsongate-datasource", "uid": ds_uid},
            "rawSql": vq,
            "format": "table",
        }
    else:
        model = dict(vq)
        model.setdefault("datasource", {"type": "crimsongate-datasource", "uid": ds_uid})
        model.setdefault("refId", "OracleVariableQueryEditor-VariableQuery")
        model.setdefault("format", "table")
    cases.append((f"var_{vname}", f"Variable ${vname}", model))

manifest = []
for slug, title, model in cases:
    q = dict(model)
    q["datasource"] = {"type": "crimsongate-datasource", "uid": ds_uid}
    q.setdefault("intervalMs", 60000)
    q.setdefault("maxDataPoints", 1000)
    req = {
        "from": str(from_ms),
        "to": str(now_ms),
        "queries": [q],
    }
    req_file = f"{tmp_dir}/query_{slug}.json"
    with open(req_file, "w", encoding="utf-8") as fh:
        json.dump(req, fh)
    manifest.append({"slug": slug, "title": title, "refId": q["refId"], "file": req_file})

with open(f"{tmp_dir}/query_manifest.json", "w", encoding="utf-8") as fh:
    json.dump(manifest, fh)
PY

  local count
  count="$(python3 -c 'import json,sys; print(len(json.load(open(sys.argv[1]))))' "${TMP_DIR}/query_manifest.json")"
  local idx=0
  while (( idx < count )); do
    local meta slug title ref_id qfile
    meta="$(python3 - "${TMP_DIR}/query_manifest.json" "$idx" <<'PY'
import json, sys
item = json.load(open(sys.argv[1]))[int(sys.argv[2])]
print(f"{item['slug']}\t{item['refId']}\t{item['file']}\t{item['title']}")
PY
)"
    IFS=$'\t' read -r slug ref_id qfile title <<< "$meta"
    local qcode
    qcode="$(gf_req POST "/api/ds/query" "$qfile")"
    if [[ "$qcode" != "200" ]]; then
      record_result FAIL "${phase_label}: ${title}" "HTTP ${qcode}"
    else
      if R_INFO="$(python3 - "${TMP_DIR}/gf_resp.json" "$ref_id" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
ref_id = sys.argv[2]
res = (doc.get("results") or {}).get(ref_id) or {}
if res.get("error"):
    print("ERR:" + str(res.get("error")))
    sys.exit(1)
frames = res.get("frames") or []
if not frames:
    print("ERR:no frames returned")
    sys.exit(1)
rows = 0
for fr in frames:
    vals = (fr.get("data") or {}).get("values") or []
    if vals and isinstance(vals[0], list):
        rows += len(vals[0])
if rows <= 0:
    print("ERR:0 rows returned")
    sys.exit(1)
print(f"frames={len(frames)}, rows={rows}")
PY
)"; then
        record_result PASS "${phase_label}: ${title}" "${R_INFO}"
      else
        record_result FAIL "${phase_label}: ${title}" "${R_INFO}"
      fi
    fi
    idx=$((idx + 1))
  done
}

# ==============================================================================
# PHASE A: Run Grafana with CrimsonGate v0.2.3-beta, save datasource & dashboard
# ==============================================================================
echo ""
echo "--- Phase A: Baseline on ${LEGACY_TAG} ---"
start_grafana_container
assert_plugin_version "Phase A (${LEGACY_TAG})" "$LEGACY_PLUGIN_VER"

DS_UID="cg-up-ds"
DASH_UID="cg-legacy-v023"

# Build datasource payload via Python reading RO_PASSWORD directly from .env (never in argv/env/logs)
python3 -I - "${TMP_DIR}/create_ds.json" "$ENV_FILE" "$DS_UID" "$ORACLE_HOST" "$ORACLE_PORT" "$ORACLE_SERVICE" "$ORACLE_USER" <<'PY'
import json, os, sys

out_path, env_path, ds_uid, host, port, svc, user = sys.argv[1:8]
ro_password = ""
with open(env_path, "r", encoding="utf-8") as ef:
    for line in ef:
        s = line.strip()
        if not s or s.startswith("#") or "=" not in s:
            continue
        k, v = s.split("=", 1)
        if k.strip() == "RO_PASSWORD":
            v = v.strip()
            if len(v) >= 2 and v[0] == v[-1] and v[0] in ("'", '"'):
                v = v[1:-1]
            ro_password = v
            break
if not ro_password:
    raise SystemExit("RO_PASSWORD not found in env file")

payload = {
    "uid": ds_uid,
    "name": "CrimsonGate Upgrade Test",
    "type": "crimsongate-datasource",
    "access": "proxy",
    "isDefault": True,
    "jsonData": {
        "host": host,
        "port": int(port),
        "connectionType": "serviceName",
        "serviceName": svc,
        "user": user,
        "tlsMode": "disable",
        "maxOpenConns": 10,
        "maxIdleConns": 2,
        "connMaxLifetimeSeconds": 14400,
        "queryTimeoutSeconds": 60,
        "maxRows": 100000,
    },
    "secureJsonData": {
        "password": ro_password,
    },
}
fd = os.open(out_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w", encoding="utf-8") as fh:
    json.dump(payload, fh)
PY

ds_code="$(gf_req POST "/api/datasources" "${TMP_DIR}/create_ds.json")"
rm -f "${TMP_DIR}/create_ds.json"
if [[ "$ds_code" != "200" ]]; then
  record_result FAIL "Phase A: create datasource" "HTTP ${ds_code}"
  exit 1
fi
record_result PASS "Phase A: created datasource in Grafana SQLite DB" "uid=${DS_UID}"

assert_ds_health "Phase A" "$DS_UID"

# Prepare dashboard payload from legacy fixture
python3 - "$FIXTURE_DASHBOARD" "${TMP_DIR}/save_dash.json" "$DS_UID" <<'PY'
import json, sys

fixture_path, out_path, ds_uid = sys.argv[1:4]
raw = open(fixture_path, "r", encoding="utf-8").read().replace("__DS_UID__", ds_uid)
dash = json.loads(raw)
payload = {
    "dashboard": dash,
    "overwrite": True,
    "message": "Saved under CrimsonGate v0.2.3-beta",
}
with open(out_path, "w", encoding="utf-8") as fh:
    json.dump(payload, fh)
PY

dash_code="$(gf_req POST "/api/dashboards/db" "${TMP_DIR}/save_dash.json")"
if [[ "$dash_code" != "200" ]]; then
  record_result FAIL "Phase A: save v0.2.3-beta dashboard" "HTTP ${dash_code}"
  exit 1
fi
PHASE_A_DASH_VER="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("version",0))' "${TMP_DIR}/gf_resp.json")"
record_result PASS "Phase A: saved v0.2.3-beta dashboard" "uid=${DASH_UID}, version=${PHASE_A_DASH_VER}"

run_saved_dashboard_queries "Phase A (${LEGACY_TAG})" "$DS_UID" "$DASH_UID"

# Record SQLite DB datasource updated timestamp / version before stopping
gf_req GET "/api/datasources/uid/${DS_UID}" >/dev/null
PHASE_A_DS_VER="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("version",0))' "${TMP_DIR}/gf_resp.json")"

# ==============================================================================
# PHASE B: Stop container, swap plugin to local dist/, restart WITHOUT re-saving
# ==============================================================================
echo ""
echo "--- Phase B: In-place Upgrade to local dist/ (${TARGET_PLUGIN_VER}) ---"
docker stop "$CONTAINER_NAME" >/dev/null
docker rm "$CONTAINER_NAME" >/dev/null

if [[ ! -f "${DATA_DIR}/grafana.db" ]]; then
  record_result FAIL "Phase B: SQLite persistence check" "${DATA_DIR}/grafana.db missing after container stop"
  exit 1
fi
record_result PASS "Phase B: preserved Grafana SQLite DB untouched" "${DATA_DIR}/grafana.db"

rm -rf "$PLUGINS_STAGE_DIR"
mkdir -p "$PLUGINS_STAGE_DIR"
cp -R "${DIST_DIR}/." "$PLUGINS_STAGE_DIR/"
chmod +x "$PLUGINS_STAGE_DIR"/gpx_crimsongate* 2>/dev/null || true

start_grafana_container
assert_plugin_version "Phase B (upgraded)" "$TARGET_PLUGIN_VER"

# Confirm datasource & dashboard versions in SQLite were NOT modified or re-saved
ds_get_code="$(gf_req GET "/api/datasources/uid/${DS_UID}")"
if [[ "$ds_get_code" != "200" ]]; then
  record_result FAIL "Phase B: fetch persisted datasource" "HTTP ${ds_get_code}"
  exit 1
fi
PHASE_B_DS_VER="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("version",0))' "${TMP_DIR}/gf_resp.json")"
if [[ "$PHASE_B_DS_VER" == "$PHASE_A_DS_VER" ]]; then
  record_result PASS "Phase B: datasource unmodified (no re-save)" "version=${PHASE_B_DS_VER}"
else
  record_result FAIL "Phase B: datasource version changed unexpectedly" "before=${PHASE_A_DS_VER}, after=${PHASE_B_DS_VER}"
fi

dash_get_code="$(gf_req GET "/api/dashboards/uid/${DASH_UID}")"
if [[ "$dash_get_code" != "200" ]]; then
  record_result FAIL "Phase B: fetch persisted dashboard" "HTTP ${dash_get_code}"
  exit 1
fi
PHASE_B_DASH_VER="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["dashboard"].get("version",0))' "${TMP_DIR}/gf_resp.json")"
if [[ "$PHASE_B_DASH_VER" == "$PHASE_A_DASH_VER" ]]; then
  record_result PASS "Phase B: dashboard unmodified (no re-save)" "version=${PHASE_B_DASH_VER}"
else
  record_result FAIL "Phase B: dashboard version changed unexpectedly" "before=${PHASE_A_DASH_VER}, after=${PHASE_B_DASH_VER}"
fi

assert_ds_health "Phase B" "$DS_UID"
run_saved_dashboard_queries "Phase B (upgraded ${TARGET_PLUGIN_VER})" "$DS_UID" "$DASH_UID"

# Also verify resource endpoints (schemas/tables/columns/version) work post-upgrade without re-save
res_code="$(gf_req GET "/api/datasources/uid/${DS_UID}/resources/schemas")"
if [[ "$res_code" == "200" ]] && python3 -c 'import json,sys; s=json.load(open(sys.argv[1])); sys.exit(0 if "CG_METRICS" in s else 1)' "${TMP_DIR}/gf_resp.json"; then
  record_result PASS "Phase B: resource endpoint /schemas" "CG_METRICS present"
else
  record_result FAIL "Phase B: resource endpoint /schemas" "HTTP ${res_code}"
fi

echo ""
echo "=== Upgrade Verification Summary (${LEGACY_PLUGIN_VER} -> ${TARGET_PLUGIN_VER} on Grafana ${GRAFANA_VERSION}) ==="
for line in "${SUMMARY_LINES[@]}"; do
  echo "$line"
done
echo "Total: ${PASS_COUNT} passed, ${FAIL_COUNT} failed"

if [[ "$FAIL_COUNT" -gt 0 ]]; then
  exit 1
fi
exit 0
