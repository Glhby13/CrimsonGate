#!/usr/bin/env bash
set -euo pipefail

# Capture optional Harbor robot secret into a non-exported variable and remove
# the env var immediately before any subprocess runs (npm, mage, docker, etc.).
_HARBOR_ROBOT_SECRET="${HARBOR_ROBOT_SECRET:-}"
unset HARBOR_ROBOT_SECRET
export -n _HARBOR_ROBOT_SECRET 2>/dev/null || true

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "${REPO_ROOT}"

GRAFANA_VERSION="${GRAFANA_VERSION:-13.3.2}"
PLUGIN_ID="crimsongate-datasource"
IMAGE_VERSION="${IMAGE_VERSION:-0.2.0}"
REGISTRY="${REGISTRY:-harbor.lab.local}"
IMAGE_REPO="${IMAGE_REPO:-grafana-custom/grafana-custom}"
PLATFORMS="${PLATFORMS:-linux/amd64,linux/arm64}"
DIST_IMAGE_DIR="${DIST_IMAGE_DIR:-${HOME}/.cache/crimsongate}"
PLUGINS_FILE="${PLUGINS_FILE:-${REPO_ROOT}/plugins/default.txt}"
PLUGIN_CACHE_DIR="${PLUGIN_CACHE_DIR:-${DIST_IMAGE_DIR}/plugins}"
PLUGINS_OUT_DIR="${REPO_ROOT}/build/plugins"

SECRETS_FILE="${SECRETS_FILE:-/Users/macbook/Documents/custom-apps/lab/SECRETS.md}"
HARBOR_ROBOT_USER="${HARBOR_ROBOT_USER:-robot\$grafana-custom+mac-push}"
LAB_CA_CERT="${LAB_CA_CERT:-/Users/macbook/Documents/custom-apps/lab/certs/lab-wildcard.crt}"
CRANE_BIN="${CRANE_BIN:-/opt/homebrew/bin/crane}"

usage() {
  cat <<EOF
Usage: $(basename "$0") [build|push|all] [GRAFANA_VERSION] [PLUGIN[@VERSION] ...] [options]

Build and/or push the custom multi-arch Grafana image: grafana/grafana:<version>
+ the CrimsonGate Oracle datasource + official catalog plugins, all bundled in
/usr/share/grafana/data/plugins-bundled so the server never needs internet.

Examples:
  $(basename "$0") build 13.3.2                         # plugins from plugins/default.txt
  $(basename "$0") build 13.3.2 volkovlabs-echarts-panel marcusolsson-calendar-panel@4.2.4
  $(basename "$0") push 13.3.2                          # push the OCI tar built above
  $(basename "$0") all 13.3.2 --no-plugins              # CrimsonGate only, build+push

Modes:
  build   Resolve + download catalog plugins (grafana.com, sha256-verified), build
          CrimsonGate (frontend + linux/amd64,arm64 backend) and export a multi-arch
          OCI tarball to \${OCI_TAR}. No registry access needed. Starts Docker Desktop
          if needed and stops it at the end ONLY if this script started it.
  push    Push \${OCI_TAR} to \${FULL_IMAGE} with crane (no Docker Desktop needed) and
          verify the remote index has every platform as a plain image manifest.
  all     Build and push directly via docker buildx (default).

Plugins:
  PLUGIN[@VERSION]     Catalog plugin id; without @VERSION the newest version whose
                       grafanaDependency accepts GRAFANA_VERSION is used. A plugin the
                       base image already bundles (e.g. canvas) is kept unless pinned.
  When no PLUGIN arguments are given, \${PLUGINS_FILE} is used (one id[@version] per
  line, # comments). The resolved set is written to build/plugins/plugins.lock,
  copied next to the OCI tar and baked into the image (/usr/share/grafana/BUNDLED_PLUGINS.*).

Options:
  --plugins-file FILE  Plugin list file (default: plugins/default.txt)
  --no-plugins         Bundle CrimsonGate only
  --registry HOST      Target registry (default: ${REGISTRY})
  --image-version V    CrimsonGate image version suffix (default: ${IMAGE_VERSION})
  --tag TAG            Full image tag (default: <grafana>-crimsongate-<image-version>)

Environment overrides:
  GRAFANA_VERSION, IMAGE_VERSION, REGISTRY, IMAGE_REPO (${IMAGE_REPO}), IMAGE_TAG,
  PLATFORMS (${PLATFORMS}), DIST_IMAGE_DIR (${DIST_IMAGE_DIR}), OCI_TAR,
  PLUGINS_FILE, PLUGIN_CACHE_DIR, SECRETS_FILE, HARBOR_ROBOT_USER,
  HARBOR_ROBOT_SECRET (read from SECRETS_FILE if unset), LAB_CA_CERT, CRANE_BIN,
  SKIP_LOGIN=1, BUILDX_BUILDER
EOF
}

MODE="all"
PLUGIN_ARGS=()
NO_PLUGINS=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    -h|--help|help) usage; exit 0 ;;
    build|push|all) MODE="$1" ;;
    --plugins-file) PLUGINS_FILE="${2:?--plugins-file needs a path}"; shift ;;
    --no-plugins) NO_PLUGINS=1 ;;
    --registry) REGISTRY="${2:?--registry needs a host}"; shift ;;
    --image-version) IMAGE_VERSION="${2:?--image-version needs a value}"; shift ;;
    --tag) IMAGE_TAG="${2:?--tag needs a value}"; shift ;;
    -*) echo "ERROR: Unknown option: $1" >&2; usage >&2; exit 1 ;;
    *)
      if [[ "$1" =~ ^[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$ ]]; then
        GRAFANA_VERSION="$1"
      elif [[ "$1" =~ ^[a-z0-9][a-z0-9-]*[a-z0-9](@[0-9][0-9A-Za-z.+-]*)?$ ]]; then
        PLUGIN_ARGS+=("$1")
      else
        echo "ERROR: Not a Grafana version or plugin id: $1" >&2; exit 1
      fi
      ;;
  esac
  shift
done

IMAGE_TAG="${IMAGE_TAG:-${GRAFANA_VERSION}-crimsongate-${IMAGE_VERSION}}"
FULL_IMAGE="${REGISTRY}/${IMAGE_REPO}:${IMAGE_TAG}"
OCI_TAR="${OCI_TAR:-${DIST_IMAGE_DIR}/grafana-custom-${IMAGE_TAG}.oci.tar}"
PLUGINS_LOCK_COPY="${OCI_TAR%.oci.tar}.plugins.lock"

DOCKER_STARTED_BY_SCRIPT=0
TMP_FILES=()
SELECTED_BUILDX_BUILDER=""

cleanup() {
  local f
  for f in ${TMP_FILES[@]+"${TMP_FILES[@]}"}; do
    rm -f "$f"
  done
  if [ "${DOCKER_STARTED_BY_SCRIPT}" = "1" ]; then
    echo "==> Stopping Docker Desktop (started by this script)..."
    osascript -e 'quit app "Docker"' >/dev/null 2>&1 || open -a Docker --args --shutdown >/dev/null 2>&1 || true
    for _ in $(seq 1 30); do
      if ! pgrep -f "Docker Desktop" >/dev/null 2>&1 && ! docker info >/dev/null 2>&1; then
        break
      fi
      sleep 2
    done
  fi
}
trap cleanup EXIT

read_robot_secret() {
  if [ -n "${_HARBOR_ROBOT_SECRET}" ]; then
    printf '%s' "${_HARBOR_ROBOT_SECRET}"
    return 0
  fi
  if [ ! -r "${SECRETS_FILE}" ]; then
    echo "ERROR: Secrets file not readable: ${SECRETS_FILE} (or set HARBOR_ROBOT_SECRET)" >&2
    return 1
  fi
  python3 - "${SECRETS_FILE}" "${HARBOR_ROBOT_USER}" <<'PY'
import sys

secrets_path, robot_user = sys.argv[1], sys.argv[2]
secret = ""
with open(secrets_path, encoding="utf-8") as fh:
    for line in fh:
        if robot_user in line and "|" in line:
            cols = [c.strip().strip("`") for c in line.split("|")]
            if len(cols) > 3 and cols[3]:
                secret = cols[3]
                break

if not secret:
    sys.stderr.write(f"ERROR: Could not find credential for {robot_user} in {secrets_path}\n")
    sys.exit(1)

sys.stdout.write(secret)
PY
}

ensure_docker_running() {
  local stop_on_exit="${1:-0}"
  if docker info >/dev/null 2>&1; then
    return 0
  fi
  echo "==> Docker daemon is not running; starting Docker Desktop..."
  if [ "${stop_on_exit}" = "1" ]; then
    DOCKER_STARTED_BY_SCRIPT=1
  fi
  open -a Docker
  local ready=0
  for _ in $(seq 1 90); do
    if docker info >/dev/null 2>&1; then
      ready=1
      break
    fi
    sleep 2
  done
  if [ "${ready}" != "1" ]; then
    echo "ERROR: Docker daemon did not become ready within 180s" >&2
    exit 1
  fi
}

ensure_container_builder() {
  SELECTED_BUILDX_BUILDER=""
  if [ -n "${BUILDX_BUILDER:-}" ]; then
    SELECTED_BUILDX_BUILDER="${BUILDX_BUILDER}"
    return 0
  fi
  local current_driver
  current_driver="$(docker buildx inspect 2>/dev/null | awk -F': *' '/^Driver:/{print $2; exit}' || true)"
  if [ "${current_driver}" = "docker-container" ]; then
    return 0
  fi
  local builder_name="crimsongate-multiarch"
  if ! docker buildx inspect "${builder_name}" >/dev/null 2>&1; then
    if [ -r "${LAB_CA_CERT}" ]; then
      local tmp_toml
      tmp_toml="$(mktemp)"
      TMP_FILES+=("${tmp_toml}")
      cat >"${tmp_toml}" <<EOF
[registry."${REGISTRY}"]
  ca=["${LAB_CA_CERT}"]
EOF
      if ! docker buildx create --name "${builder_name}" --driver docker-container --config "${tmp_toml}" >/dev/null; then
        echo "ERROR: Failed to create docker buildx builder '${builder_name}' with CA config ${LAB_CA_CERT}" >&2
        return 1
      fi
    else
      if ! docker buildx create --name "${builder_name}" --driver docker-container >/dev/null; then
        echo "ERROR: Failed to create docker buildx builder '${builder_name}'" >&2
        return 1
      fi
    fi
  fi
  SELECTED_BUILDX_BUILDER="${builder_name}"
}

build_plugin_dist() {
  if ! command -v mage >/dev/null 2>&1; then
    GOPATH_BIN="$(go env GOPATH)/bin"
    if [ -x "${GOPATH_BIN}/mage" ]; then
      export PATH="${GOPATH_BIN}:${PATH}"
    else
      echo "ERROR: mage not found in PATH or ${GOPATH_BIN}" >&2
      exit 1
    fi
  fi

  echo "==> Cleaning previous dist/ artifacts..."
  rm -rf dist

  if [ ! -d node_modules ]; then
    echo "==> Installing frontend dependencies (npm ci)..."
    npm ci
  fi

  echo "==> Building frontend bundle (webpack production)..."
  npm run build

  echo "==> Building backend binaries (linux/amd64 + linux/arm64 via mage)..."
  mage -v build:linux build:linuxARM64

  echo "==> Verifying dist/ plugin bundle..."
  for required_file in \
    "dist/plugin.json" \
    "dist/module.js" \
    "dist/gpx_crimsongate_linux_amd64" \
    "dist/gpx_crimsongate_linux_arm64"; do
    if [ ! -s "${required_file}" ]; then
      echo "ERROR: Missing or empty required build artifact: ${required_file}" >&2
      exit 1
    fi
  done

  for bin_file in \
    "dist/gpx_crimsongate_linux_amd64" \
    "dist/gpx_crimsongate_linux_arm64"; do
    chmod 0755 "${bin_file}"
    if [ ! -x "${bin_file}" ]; then
      echo "ERROR: Backend binary is not executable: ${bin_file}" >&2
      exit 1
    fi
  done

  if ! grep -q "\"id\"[[:space:]]*:[[:space:]]*\"${PLUGIN_ID}\"" dist/plugin.json; then
    echo "ERROR: dist/plugin.json does not contain expected id=${PLUGIN_ID}" >&2
    exit 1
  fi
}

prepare_catalog_plugins() {
  local args=(--grafana-version "${GRAFANA_VERSION}" --out "${PLUGINS_OUT_DIR}" --cache "${PLUGIN_CACHE_DIR}")
  if [ "${NO_PLUGINS}" = "1" ]; then
    echo "==> Catalog plugins: none (--no-plugins)"
  elif [ "${#PLUGIN_ARGS[@]}" -gt 0 ]; then
    echo "==> Resolving catalog plugins for Grafana ${GRAFANA_VERSION} (command line)..."
    args+=("${PLUGIN_ARGS[@]}")
  elif [ -r "${PLUGINS_FILE}" ]; then
    echo "==> Resolving catalog plugins for Grafana ${GRAFANA_VERSION} (${PLUGINS_FILE})..."
    args+=(--plugins-file "${PLUGINS_FILE}")
  else
    echo "==> Catalog plugins: none (${PLUGINS_FILE} not found)"
  fi
  python3 -I "${SCRIPT_DIR}/resolve-plugins.py" "${args[@]}"
}

run_mode_build() {
  prepare_catalog_plugins
  build_plugin_dist
  ensure_docker_running 1

  mkdir -p "$(dirname "${OCI_TAR}")"
  rm -f "${OCI_TAR}"

  ensure_container_builder
  local builder_args=()
  if [ -n "${SELECTED_BUILDX_BUILDER}" ]; then
    builder_args=(--builder "${SELECTED_BUILDX_BUILDER}")
  fi

  echo "==> Building multi-arch OCI archive ${OCI_TAR} (${PLATFORMS})..."
  docker buildx build \
    ${builder_args[@]+"${builder_args[@]}"} \
    --platform "${PLATFORMS}" \
    --build-arg "GRAFANA_VERSION=${GRAFANA_VERSION}" \
    --build-arg "IMAGE_VERSION=${IMAGE_VERSION}" \
    --output "type=oci,dest=${OCI_TAR}" \
    -t "${FULL_IMAGE}" \
    .

  if [ ! -s "${OCI_TAR}" ]; then
    echo "ERROR: Expected OCI tarball was not created: ${OCI_TAR}" >&2
    exit 1
  fi

  local sha
  sha="$(shasum -a 256 "${OCI_TAR}" | awk '{print $1}')"
  cp "${PLUGINS_OUT_DIR}/plugins.lock" "${PLUGINS_LOCK_COPY}"
  echo "==> OCI archive ready:"
  echo "    Path:    ${OCI_TAR}"
  echo "    SHA256:  ${sha}"
  echo "    Plugins: ${PLUGINS_LOCK_COPY}"
  echo "    Push:    $(basename "$0") push ${GRAFANA_VERSION} --image-version ${IMAGE_VERSION} [--registry HOST]"
}

run_mode_push() {
  if [ ! -x "${CRANE_BIN}" ]; then
    if command -v crane >/dev/null 2>&1; then
      CRANE_BIN="$(command -v crane)"
    else
      echo "ERROR: crane not found at ${CRANE_BIN} or in PATH" >&2
      exit 1
    fi
  fi

  if [ ! -s "${OCI_TAR}" ]; then
    echo "ERROR: OCI tarball not found or empty: ${OCI_TAR} (run '$(basename "$0") build' first)" >&2
    exit 1
  fi

  local crane_env=()
  if [ -r "${LAB_CA_CERT}" ]; then
    local ca_bundle
    ca_bundle="$(mktemp)"
    TMP_FILES+=("${ca_bundle}")
    if [ -r /etc/ssl/cert.pem ]; then
      cat /etc/ssl/cert.pem "${LAB_CA_CERT}" >"${ca_bundle}"
    else
      cat "${LAB_CA_CERT}" >"${ca_bundle}"
    fi
    crane_env=(env "SSL_CERT_FILE=${ca_bundle}")
  fi

  if [ "${SKIP_LOGIN:-0}" != "1" ]; then
    echo "==> Logging in to ${REGISTRY} via crane as ${HARBOR_ROBOT_USER}..."
    read_robot_secret | ${crane_env[@]+"${crane_env[@]}"} "${CRANE_BIN}" auth login "${REGISTRY}" -u "${HARBOR_ROBOT_USER}" --password-stdin
    _HARBOR_ROBOT_SECRET=""
  fi

  local oci_dir
  oci_dir="$(mktemp -d)"
  # Ensure temporary extracted OCI layout directory is cleaned up on exit
  trap 'rm -rf "'"${oci_dir}"'"; cleanup' EXIT
  tar -xf "${OCI_TAR}" -C "${oci_dir}"

  # buildx writes an OCI layout whose index.json holds ONE entry: the multi-arch
  # image index. `crane push --index` would wrap that in another index (nested
  # index, which kubelet/containerd cannot resolve by platform). Push the single
  # entry as-is instead.
  local entries
  entries="$(python3 -c 'import json,sys; print(len(json.load(open(sys.argv[1]))["manifests"]))' "${oci_dir}/index.json")"
  if [ "${entries}" != "1" ]; then
    echo "ERROR: ${OCI_TAR} index.json has ${entries} entries; expected exactly 1 multi-arch index" >&2
    exit 1
  fi
  echo "==> Pushing multi-arch image index from ${OCI_TAR} to ${FULL_IMAGE}..."
  ${crane_env[@]+"${crane_env[@]}"} "${CRANE_BIN}" push "${oci_dir}" "${FULL_IMAGE}"

  echo "==> Verifying pushed manifest and platform digests..."
  local index_digest manifest_json
  index_digest="$(${crane_env[@]+"${crane_env[@]}"} "${CRANE_BIN}" digest "${FULL_IMAGE}")"
  manifest_json="$(${crane_env[@]+"${crane_env[@]}"} "${CRANE_BIN}" manifest "${FULL_IMAGE}")"

  IFS=',' read -r -a platform_list <<<"${PLATFORMS}"
  local plat os arch plat_digest
  for plat in "${platform_list[@]}"; do
    os="${plat%%/*}"
    arch="${plat#*/}"
    if ! printf '%s' "${manifest_json}" | python3 -c '
import json, sys
os_name, arch_name = sys.argv[1], sys.argv[2]
data = json.load(sys.stdin)
manifests = data.get("manifests", [])
image_types = ("application/vnd.oci.image.manifest.v1+json",
               "application/vnd.docker.distribution.manifest.v2+json")
ok = any(
    m.get("platform", {}).get("os") == os_name
    and m.get("platform", {}).get("architecture") == arch_name
    and m.get("mediaType") in image_types
    for m in manifests
)
sys.exit(0 if ok else 1)
' "${os}" "${arch}"; then
      echo "ERROR: Remote index for ${FULL_IMAGE} has no image manifest for ${plat} (missing or nested index)" >&2
      exit 1
    fi
    plat_digest="$(${crane_env[@]+"${crane_env[@]}"} "${CRANE_BIN}" digest --platform "${plat}" "${FULL_IMAGE}")"
    echo "    Platform ${plat}: ${plat_digest}"
  done

  echo "==> Successfully pushed ${FULL_IMAGE} (index: ${index_digest})"
}

run_mode_all() {
  prepare_catalog_plugins
  build_plugin_dist
  ensure_docker_running 0

  if [ "${SKIP_LOGIN:-0}" != "1" ]; then
    echo "==> Logging in to ${REGISTRY} as ${HARBOR_ROBOT_USER}..."
    read_robot_secret | docker login "${REGISTRY}" -u "${HARBOR_ROBOT_USER}" --password-stdin
    _HARBOR_ROBOT_SECRET=""
  fi

  build_and_push() {
    local builder_args=("$@")
    docker buildx build \
      ${builder_args[@]+"${builder_args[@]}"} \
      --platform "${PLATFORMS}" \
      --build-arg "GRAFANA_VERSION=${GRAFANA_VERSION}" \
      --build-arg "IMAGE_VERSION=${IMAGE_VERSION}" \
      --push \
      -t "${FULL_IMAGE}" \
      .
  }

  echo "==> Building and pushing multi-arch image ${FULL_IMAGE} (${PLATFORMS})..."
  if [ -n "${BUILDX_BUILDER:-}" ]; then
    build_and_push --builder "${BUILDX_BUILDER}"
  else
    local build_log
    build_log="$(mktemp)"
    TMP_FILES+=("${build_log}")
    if ! build_and_push 2>&1 | tee "${build_log}"; then
      if grep -qiE 'x509|certificate|tls' "${build_log}" && [ -r "${LAB_CA_CERT}" ]; then
        echo "==> TLS error detected; retrying with CA-configured buildx builder (${LAB_CA_CERT})..."
        local builder_name="crimsongate-lab-ca"
        local tmp_toml
        tmp_toml="$(mktemp)"
        TMP_FILES+=("${tmp_toml}")
        cat >"${tmp_toml}" <<EOF
[registry."${REGISTRY}"]
  ca=["${LAB_CA_CERT}"]
EOF
        if ! docker buildx inspect "${builder_name}" >/dev/null 2>&1; then
          if ! docker buildx create --name "${builder_name}" --driver docker-container --config "${tmp_toml}" >/dev/null; then
            echo "ERROR: Failed to create docker buildx builder '${builder_name}' with CA config ${LAB_CA_CERT}" >&2
            exit 1
          fi
        fi
        build_and_push --builder "${builder_name}"
      else
        exit 1
      fi
    fi
  fi

  echo "==> Successfully pushed ${FULL_IMAGE}"
}

case "${MODE}" in
  build) run_mode_build ;;
  push)  run_mode_push ;;
  all)   run_mode_all ;;
esac
