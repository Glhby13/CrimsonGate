#!/usr/bin/env bash
# Verify all 4 installation methods documented in README.md against Grafana 10.4.7 and 13.3.2:
#   1. Grafana CLI (`grafana cli --pluginUrl ... plugins install crimsongate-datasource`)
#   2. Manual unzip into /var/lib/grafana/plugins
#   3. Docker bind-mount (`-v .../crimsongate-datasource:/var/lib/grafana/plugins/crimsongate-datasource:ro`)
#   4. Offline / baked image (`/usr/share/grafana/data/plugins-bundled/crimsongate-datasource` + preinstall_disabled=true)
#
# Usage: ./testdata/oracle/install-check/verify-install-readme.sh [--zip <path>] [--versions "10.4.7 13.3.2"]
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CACHE_DIR="${HOME}/.cache/crimsongate/install-check"
ZIP_PATH=""
VERSIONS="grafana/grafana:10.4.7 grafana/grafana-enterprise:13.3.2"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --zip) ZIP_PATH="$2"; shift 2 ;;
    --versions) VERSIONS="$2"; shift 2 ;;
    *) echo "Unknown arg: $1" >&2; exit 2 ;;
  esac
done

mkdir -p "$CACHE_DIR"
WORK_DIR="$(mktemp -d "${CACHE_DIR}/run.XXXXXX")"
chmod 755 "$WORK_DIR"
CONTAINERS=()
IMAGES=()
HTTP_PID=""

cleanup() {
  if [[ -n "$HTTP_PID" ]]; then
    kill "$HTTP_PID" 2>/dev/null || true
  fi
  for c in "${CONTAINERS[@]:-}"; do
    docker rm -f "$c" >/dev/null 2>&1 || true
  done
  for img in "${IMAGES[@]:-}"; do
    docker rmi -f "$img" >/dev/null 2>&1 || true
  done
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

if [[ -z "$ZIP_PATH" ]]; then
  if [[ ! -f "${REPO_ROOT}/dist/plugin.json" ]]; then
    echo "ERROR: dist/plugin.json not found; build plugin first or pass --zip" >&2
    exit 1
  fi
  STAGE="${WORK_DIR}/stage"
  mkdir -p "${STAGE}/crimsongate-datasource"
  cp -R "${REPO_ROOT}/dist/." "${STAGE}/crimsongate-datasource/"
  ZIP_PATH="${WORK_DIR}/crimsongate-datasource-local.zip"
  (cd "$STAGE" && zip -qr "$ZIP_PATH" crimsongate-datasource)
fi

UNZIP_DIR="${WORK_DIR}/unzipped"
mkdir -p "$UNZIP_DIR"
chmod 755 "$UNZIP_DIR"
unzip -q "$ZIP_PATH" -d "$UNZIP_DIR"
chmod -R a+rX "$UNZIP_DIR"
if [[ ! -f "${UNZIP_DIR}/crimsongate-datasource/plugin.json" ]]; then
  echo "ERROR: zip does not contain top-level crimsongate-datasource/plugin.json" >&2
  exit 1
fi

wait_plugin_loaded() {
  local port="$1"
  local label="$2"
  local i
  for i in $(seq 1 45); do
    if curl -sf -u admin:admin "http://127.0.0.1:${port}/api/plugins/crimsongate-datasource/settings" \
      | python3 -I -c "import json,sys; d=json.load(sys.stdin); assert d.get('id')=='crimsongate-datasource' and d.get('type')=='datasource' and d.get('info',{}).get('version')" 2>/dev/null; then
      echo "PASS: ${label} (plugin registered & loaded)"
      return 0
    fi
    sleep 1
  done
  echo "FAIL: ${label} (plugin not registered within 45s)" >&2
  return 1
}

FAILURES=0
PORT_BASE=13400
PORT_IDX=0

next_port() {
  PORT_IDX=$((PORT_IDX + 1))
  echo $((PORT_BASE + PORT_IDX))
}

for img in $VERSIONS; do
  ver="${img##*:}"
  echo "=== Testing ${img} ==="

  # Method 1: Grafana CLI with local file path vs HTTP URL
  echo "-- [1/4] Grafana CLI (${ver}) --"
  cli_ok=0
  if docker run --rm --entrypoint grafana \
    -v "${ZIP_PATH}:/tmp/plugin.zip:ro" \
    "$img" \
    cli --pluginsDir /tmp/plugins --pluginUrl /tmp/plugin.zip plugins install crimsongate-datasource >/dev/null 2>&1; then
    echo "PASS: grafana cli --pluginUrl /tmp/plugin.zip (${ver})"
    cli_ok=1
  else
    echo "INFO: grafana cli --pluginUrl <local-path> failed on ${ver}, trying HTTP URL..."
    http_port="$(next_port)"
    python3 -I -m http.server "$http_port" --bind 0.0.0.0 --directory "$(dirname "$ZIP_PATH")" >/dev/null 2>&1 &
    HTTP_PID="$!"
    sleep 1
    zip_name="$(basename "$ZIP_PATH")"
    if docker run --rm --entrypoint grafana --add-host=host.docker.internal:host-gateway \
      "$img" \
      cli --pluginsDir /tmp/plugins --pluginUrl "http://host.docker.internal:${http_port}/${zip_name}" plugins install crimsongate-datasource >/dev/null 2>&1; then
      echo "PASS: grafana cli --pluginUrl http://... (${ver}) [NOTE: local path rejected; HTTP URL required]"
      cli_ok=1
    else
      echo "FAIL: grafana cli (${ver}) failed for both local path and HTTP URL" >&2
    fi
    kill "$HTTP_PID" 2>/dev/null || true
    HTTP_PID=""
  fi
  if [[ "$cli_ok" -ne 1 ]]; then
    FAILURES=$((FAILURES + 1))
  fi

  # Method 2: Manual unzip into /var/lib/grafana/plugins
  echo "-- [2/4] Manual unzip (${ver}) --"
  p2="$(next_port)"
  c2="cg-install-unzip-${ver//./-}"
  CONTAINERS+=("$c2")
  docker run -d --name "$c2" -p "127.0.0.1:${p2}:3000" \
    -v "${UNZIP_DIR}:/var/lib/grafana/plugins:ro" \
    -e GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=crimsongate-datasource \
    "$img" >/dev/null
  wait_plugin_loaded "$p2" "Manual unzip (${ver})" || FAILURES=$((FAILURES + 1))
  docker rm -f "$c2" >/dev/null 2>&1 || true

  # Method 3: Docker bind-mount single plugin dir
  echo "-- [3/4] Docker bind-mount (${ver}) --"
  p3="$(next_port)"
  c3="cg-install-docker-${ver//./-}"
  CONTAINERS+=("$c3")
  docker run -d --name "$c3" -p "127.0.0.1:${p3}:3000" \
    -v "${UNZIP_DIR}/crimsongate-datasource:/var/lib/grafana/plugins/crimsongate-datasource:ro" \
    -e GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=crimsongate-datasource \
    "$img" >/dev/null
  wait_plugin_loaded "$p3" "Docker bind-mount (${ver})" || FAILURES=$((FAILURES + 1))
  docker rm -f "$c3" >/dev/null 2>&1 || true

  # Method 4: Offline baked image (/usr/share/grafana/data/plugins-bundled + preinstall_disabled)
  echo "-- [4/4] Offline bundled image (${ver}) --"
  off_dir="${WORK_DIR}/offline-${ver}"
  mkdir -p "$off_dir"
  cp -R "${UNZIP_DIR}/crimsongate-datasource" "${off_dir}/crimsongate-datasource"
  cat > "${off_dir}/Dockerfile" <<DOCKERFILE
FROM ${img}
COPY crimsongate-datasource /usr/share/grafana/data/plugins-bundled/crimsongate-datasource
ENV GF_PATHS_PLUGINS=/usr/share/grafana/data/plugins-bundled
ENV GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=crimsongate-datasource
ENV GF_PLUGINS_PREINSTALL_DISABLED=true
DOCKERFILE
  off_img="cg-install-offline:${ver}"
  IMAGES+=("$off_img")
  docker build -q -t "$off_img" "$off_dir" >/dev/null
  p4="$(next_port)"
  c4="cg-install-offline-${ver//./-}"
  CONTAINERS+=("$c4")
  docker run -d --name "$c4" -p "127.0.0.1:${p4}:3000" \
    -v /var/lib/grafana \
    "$off_img" >/dev/null
  wait_plugin_loaded "$p4" "Offline bundled image (${ver})" || FAILURES=$((FAILURES + 1))
  docker rm -f "$c4" >/dev/null 2>&1 || true
done

if [[ "$FAILURES" -gt 0 ]]; then
  echo "INSTALL CHECK FAILED (${FAILURES} failure(s))" >&2
  exit 1
fi
echo "ALL INSTALL-FROM-README CHECKS PASSED"
