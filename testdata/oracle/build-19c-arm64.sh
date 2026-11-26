#!/usr/bin/env bash
set -euo pipefail

# Plan, verify prerequisites, or build the local-only ARM64 Oracle 19c (19.19.0 EE) image
# from oracle/docker-images SingleInstance + LINUX.ARM64_1919000_db_home.zip.
#
# Modes:
#   --plan   (default) Print build plan and check installer presence/size (fast, read-only).
#   --verify           Verify full SHA-256 of LINUX.ARM64_1919000_db_home.zip (read-only).
#   --build            Verify SHA-256, stage oracle/docker-images outside git, and build
#                      local-only image crimsongate/oracle-database:19.19.0-ee (never push).

INSTALLER_DIR="${ORACLE_ISO_DIR:-/Users/macbook/Documents/custom-apps/lab/iso/oracle}"
INSTALLER_ZIP="${INSTALLER_DIR}/LINUX.ARM64_1919000_db_home.zip"
EXPECTED_SHA256="44e9fa1b5ca84781bb496fe200b9bd648438819f053b4227b74e5622d959f125"
EXPECTED_BYTES="2415583176"
LOCAL_IMAGE_TAG="${ORACLE_19C_IMAGE:-crimsongate/oracle-database:19.19.0-ee}"
WORK_DIR="${ORACLE_19C_BUILD_DIR:-${HOME}/.cache/crimsongate/oracle-docker-images}"

mode="${1:---plan}"

check_fast() {
  if [[ ! -f "${INSTALLER_ZIP}" ]]; then
    echo "MISSING installer: ${INSTALLER_ZIP}" >&2
    echo "Fallback: use UTM VM oracle-legacy on 192.168.128.13:1522/ORCLPDB1." >&2
    return 1
  fi
  actual_bytes="$(wc -c < "${INSTALLER_ZIP}" | tr -d ' ')"
  if [[ "${actual_bytes}" != "${EXPECTED_BYTES}" ]]; then
    echo "SIZE MISMATCH for ${INSTALLER_ZIP}: got ${actual_bytes}, expected ${EXPECTED_BYTES}" >&2
    return 1
  fi
  echo "OK installer present: ${INSTALLER_ZIP} (${actual_bytes} bytes)"
}

verify_sha256() {
  check_fast
  echo "Verifying SHA-256 (${EXPECTED_SHA256})..."
  actual_sha="$(shasum -a 256 "${INSTALLER_ZIP}" | awk '{print $1}')"
  if [[ "${actual_sha}" != "${EXPECTED_SHA256}" ]]; then
    echo "SHA-256 MISMATCH: got ${actual_sha}, expected ${EXPECTED_SHA256}" >&2
    return 1
  fi
  echo "OK SHA-256 verified: ${actual_sha}"
}

print_plan() {
  cat <<EOF
=== Local Oracle 19c ARM64 Build Plan (Phase 0) ===
Target tag (LOCAL ONLY, never push): ${LOCAL_IMAGE_TAG}
Platform:                            linux/arm64 (Apple Silicon native on OrbStack)
Installer:                           ${INSTALLER_ZIP}
Expected SHA-256:                    ${EXPECTED_SHA256}
Staging cache (outside git repo):    ${WORK_DIR}
Resource budget:
  - Build disk peak: ~16 GB free required (final image ~9.5 GB)
  - Container RAM:   mem_limit=3g, shm_size=1g (stop other Oracle containers first)
  - First boot DBCA: ~8-12 min on Apple Silicon ARM64 (ORCLCDB + ORCLPDB1 + seed)
  - Subsequent boot: ~25-40 s (persisted in volume oracle-19c-data)
Fallback if OL8 ARM64 build or DBCA fails:
  - Start UTM VM oracle-legacy ONLY -> 192.168.128.13:1522/ORCLPDB1

Steps executed when invoked with --build:
  1. Verify SHA-256 of LINUX.ARM64_1919000_db_home.zip before touching Docker.
  2. Shallow-clone https://github.com/oracle/docker-images.git into ${WORK_DIR}/docker-images.
  3. Copy installer into OracleDatabase/SingleInstance/dockerfiles/19.3.0/ (clean up after build).
  4. Run ./buildContainerImage.sh -v 19.3.0 -e -t "${LOCAL_IMAGE_TAG}" (linux/arm64).
  5. Start via: docker compose --profile oracle-19c up -d oracle-19c
EOF
}

case "${mode}" in
  --plan)
    check_fast
    print_plan
    ;;
  --verify)
    verify_sha256
    ;;
  --build)
    verify_sha256
    mkdir -p "$(dirname "${WORK_DIR}")"
    if [[ ! -d "${WORK_DIR}/.git" ]]; then
      git clone --depth 1 https://github.com/oracle/docker-images.git "${WORK_DIR}"
    fi
    stage_dir="${WORK_DIR}/OracleDatabase/SingleInstance/dockerfiles"
    setup_env="${stage_dir}/19.3.0/setupLinuxEnv.sh"
    # Upstream 19.3.0 setupLinuxEnv.sh installs OL9-only libxcrypt-compat and swallows yum errors on OL8 ARM64.
    if ! grep -q "set -eo pipefail" "${setup_env}"; then
      python3 - "${setup_env}" <<'PY'
import pathlib, sys
p = pathlib.Path(sys.argv[1])
s = p.read_text()
s = s.replace(
    '## Use OCI yum repos on OCI instead of public yum\nregion=$(curl --noproxy \'*\' -sfm 3 -H "Authorization: Bearer Oracle" http://169.254.169.254/opc/v2/instance/ | sed -nE \'s/^ *"regionIdentifier": "([^"]+)".*/\\1/p\')',
    'set -eo pipefail\n\n## Use OCI yum repos on OCI instead of public yum\nregion=$(curl --noproxy \'*\' -sfm 3 -H "Authorization: Bearer Oracle" http://169.254.169.254/opc/v2/instance/ | sed -nE \'s/^ *"regionIdentifier": "([^"]+)".*/\\1/p\' || true)',
)
s = s.replace(
    'yum -y install oracle-database-preinstall-19c openssl hostname libxcrypt-compat && \\',
    'yum -y install oracle-database-preinstall-19c openssl hostname && \\\nif yum list available libxcrypt-compat >/dev/null 2>&1; then yum -y install libxcrypt-compat; fi && \\',
)
p.write_text(s)
PY
      chmod ug+x "${setup_env}"
    fi
    ln -f "${INSTALLER_ZIP}" "${stage_dir}/19.3.0/LINUX.ARM64_1919000_db_home.zip" 2>/dev/null || \
      cp -f "${INSTALLER_ZIP}" "${stage_dir}/19.3.0/LINUX.ARM64_1919000_db_home.zip"
    trap 'rm -f "${stage_dir}/19.3.0/LINUX.ARM64_1919000_db_home.zip"' EXIT
    (
      cd "${stage_dir}"
      ./buildContainerImage.sh -v 19.3.0 -e -t "${LOCAL_IMAGE_TAG}"
    )
    echo "Built local-only image: ${LOCAL_IMAGE_TAG}"
    ;;
  *)
    echo "Usage: $0 [--plan | --verify | --build]" >&2
    exit 2
    ;;
esac
