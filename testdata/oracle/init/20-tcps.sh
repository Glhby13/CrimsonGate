#!/usr/bin/env bash
# Oracle's 19c runUserScripts.sh *sources* *.sh files, so an `exit` here would end
# the whole init run (and skip later scripts such as 20-tcps.sh). Run as a child instead.
if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
  bash "${BASH_SOURCE[0]}"
  return $?
fi

set -euo pipefail

# Optional TCPS 2484 listener + auto-login wallet setup inside Oracle 19c/21c/Free containers.
# Enabled only when CG_ENABLE_TCPS=true. Expects container-readable wallet staging in
# testdata/oracle/tls/wallet (created via ./testdata/oracle/tls/gen-certs.sh on host).

rm -f /tmp/crimsongate-tcps-ready

if [[ "${CG_ENABLE_TCPS:-false}" != "true" ]]; then
  exit 0
fi

stage_dir="/opt/crimsongate-demo/tls/wallet"
if [[ ! -r "${stage_dir}/ca.pem" ]]; then
  echo "Missing or unreadable ${stage_dir}/ca.pem; run ./testdata/oracle/tls/gen-certs.sh on host first" >&2
  exit 1
fi

oracle_base="${ORACLE_BASE:-/opt/oracle}"
wallet_dir="${oracle_base}/oradata/tcps-wallet"
admin_dir="${ORACLE_BASE_HOME:-${ORACLE_HOME}}/network/admin"
if [[ -n "${ORACLE_SID:-}" && -d "${oracle_base}/oradata/dbconfig/${ORACLE_SID}" ]]; then
  admin_dir="${oracle_base}/oradata/dbconfig/${ORACLE_SID}"
fi

rm -rf "${wallet_dir}"
mkdir -p "${wallet_dir}"
chmod 700 "${wallet_dir}"

if [[ -r "${stage_dir}/cwallet.sso" ]]; then
  cp -f "${stage_dir}/cwallet.sso" "${wallet_dir}/cwallet.sso"
  chmod 600 "${wallet_dir}/cwallet.sso"
else
  echo "Missing ${stage_dir}/cwallet.sso run ./testdata/oracle/tls/gen-certs.sh on host" >&2
  exit 1
fi

client_auth="FALSE"
if [[ "${CG_TCPS_CLIENT_AUTH:-false}" == "true" ]]; then
  client_auth="TRUE"
fi

sqlnet_file="${admin_dir}/sqlnet.ora"
listener_file="${admin_dir}/listener.ora"
touch "${sqlnet_file}" "${listener_file}"

remove_marked_block() {
  local file="$1"
  local tmp="${file}.cg.tmp"
  awk '
    /^# BEGIN CRIMSONGATE TCPS$/ { skip=1; next }
    /^# END CRIMSONGATE TCPS$/   { skip=0; next }
    !skip { print }
  ' "${file}" > "${tmp}"
  mv "${tmp}" "${file}"
}

remove_marked_block "${sqlnet_file}"
cat >> "${sqlnet_file}" <<EOF
# BEGIN CRIMSONGATE TCPS
WALLET_LOCATION = (SOURCE = (METHOD = FILE) (METHOD_DATA = (DIRECTORY = ${wallet_dir})))
SSL_CLIENT_AUTHENTICATION = ${client_auth}
SSL_VERSION = 1.2
# END CRIMSONGATE TCPS
EOF

# Always refresh listener.ora block so CG_TCPS_CLIENT_AUTH changes take effect on restart.
remove_marked_block "${listener_file}"
cat >> "${listener_file}" <<EOF
# BEGIN CRIMSONGATE TCPS
LISTENER_TCPS =
  (DESCRIPTION_LIST =
    (DESCRIPTION =
      (ADDRESS = (PROTOCOL = TCPS)(HOST = 0.0.0.0)(PORT = 2484))
    )
  )
WALLET_LOCATION = (SOURCE = (METHOD = FILE) (METHOD_DATA = (DIRECTORY = ${wallet_dir})))
SSL_CLIENT_AUTHENTICATION = ${client_auth}
# END CRIMSONGATE TCPS
EOF

if lsnrctl status LISTENER_TCPS >/dev/null 2>&1; then
  lsnrctl reload LISTENER_TCPS >/dev/null
else
  lsnrctl start LISTENER_TCPS >/dev/null
fi

sqlplus -s / as sysdba <<'SQL' >/dev/null
WHENEVER SQLERROR EXIT SQL.SQLCODE
ALTER SYSTEM SET LOCAL_LISTENER = '(ADDRESS_LIST=(ADDRESS=(PROTOCOL=TCP)(HOST=0.0.0.0)(PORT=1521))(ADDRESS=(PROTOCOL=TCPS)(HOST=0.0.0.0)(PORT=2484)))' SCOPE=MEMORY;
ALTER SYSTEM REGISTER;
EXIT SUCCESS
SQL

tcps_status="$(lsnrctl status LISTENER_TCPS)"
if ! printf '%s\n' "${tcps_status}" | grep -Eqi 'PROTOCOL=tcps.*PORT=2484|PORT=2484.*PROTOCOL=tcps'; then
  echo "LISTENER_TCPS is running without expected TCPS endpoint on port 2484" >&2
  printf '%s\n' "${tcps_status}" >&2
  exit 1
fi

# Some images (observed on 19c) never register services dynamically with the TCPS
# listener, which then answers ORA-12514. Fall back to static registration.
has_services() { lsnrctl status LISTENER_TCPS | grep -q '^Service "'; }
for _ in 1 2 3 4 5; do
  has_services && break
  sleep 2
done
if ! has_services; then
  service="${CG_TARGET_PDB:-${ORACLE_PDB:-FREEPDB1}}"
  remove_marked_block "${listener_file}"
  cat >> "${listener_file}" <<EOF
# BEGIN CRIMSONGATE TCPS
LISTENER_TCPS =
  (DESCRIPTION_LIST =
    (DESCRIPTION =
      (ADDRESS = (PROTOCOL = TCPS)(HOST = 0.0.0.0)(PORT = 2484))
    )
  )
SID_LIST_LISTENER_TCPS =
  (SID_LIST =
    (SID_DESC =
      (GLOBAL_DBNAME = ${service})
      (SID_NAME = ${ORACLE_SID})
      (ORACLE_HOME = ${ORACLE_HOME})
    )
  )
WALLET_LOCATION = (SOURCE = (METHOD = FILE) (METHOD_DATA = (DIRECTORY = ${wallet_dir})))
SSL_CLIENT_AUTHENTICATION = ${client_auth}
# END CRIMSONGATE TCPS
EOF
  lsnrctl stop LISTENER_TCPS >/dev/null
  lsnrctl start LISTENER_TCPS >/dev/null
  has_services || { echo "LISTENER_TCPS has no service registered" >&2; exit 1; }
fi

touch /tmp/crimsongate-tcps-ready
