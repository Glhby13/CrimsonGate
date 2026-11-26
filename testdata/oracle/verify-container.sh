#!/usr/bin/env bash
set -euo pipefail

# Runs testdata/oracle/verify.sql inside an already-running Compose Oracle service
# as GRAFANA_RO without exposing RO_PASSWORD in argv, shell history, or stdout.
# Usage: ./testdata/oracle/verify-container.sh [oracle-free|oracle-xe21|oracle-xe11|oracle-19c|oracle-tls]

service="${1:-oracle-free}"

docker compose --profile "${service#oracle-}" --profile "${service}" --profile oracle exec -T "${service}" bash -c '
  set -euo pipefail
  export NLS_LANG=.AL32UTF8
  ora_rel="$(sqlplus -version | awk '\''/Release/ {print $3; exit}'\'')"
  if [[ "${CG_TARGET_PDB:-}" == "NONE" || "${ora_rel}" == 11.* ]]; then
    svc="${ORACLE_SID:-XE}"
  else
    svc="${CG_TARGET_PDB:-${ORACLE_PDB:-${ORACLE_DATABASE:-FREEPDB1}}}"
  fi
  sqlplus -s /nolog <<SQL
SET ECHO OFF VERIFY OFF
WHENEVER SQLERROR EXIT SQL.SQLCODE
CONNECT GRAFANA_RO/"${RO_PASSWORD}"@//localhost:1521/${svc}
@/opt/crimsongate-demo/verify.sql
EXIT SUCCESS
SQL
'
