#!/usr/bin/env bash
# Oracle's 19c runUserScripts.sh *sources* *.sh files, so an `exit` here would end
# the whole init run (and skip later scripts such as 20-tcps.sh). Run as a child instead.
if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
  bash "${BASH_SOURCE[0]}"
  return $?
fi

set -euo pipefail

# Executed by Oracle container images on initialization and startup.
# Supports gvenzl/oracle-free (FREEPDB1), gvenzl/oracle-xe:21-slim (XEPDB1),
# gvenzl/oracle-xe:11 (non-CDB XE, ORACLE_BASE=/u01/app/oracle), and
# oracle/docker-images 19c SingleInstance (ORCLPDB1).

oradata_dir="${ORACLE_BASE:-/opt/oracle}/oradata"
marker_file="${oradata_dir}/.crimsongate-demo-ready"

if [[ -f "${marker_file}" ]]; then
  touch /tmp/crimsongate-demo-ready
  exit 0
fi

ora_rel="$(sqlplus -version | awk '/Release/ {print $3; exit}')"

for name in CG_PASSWORD RO_PASSWORD; do
  value="${!name:-}"
  if [[ ! "${value}" =~ ^[A-Za-z][A-Za-z0-9_#]{11,62}$ ]]; then
    echo "Invalid ${name}: use 12-63 ASCII letters/digits/_/#, starting with a letter" >&2
    exit 1
  fi
  if [[ "${ora_rel}" == 11.* ]] && (( ${#value} > 30 )); then
    echo "Invalid ${name}: Oracle 11g limits passwords to 30 bytes (got ${#value}); use 12-30 chars" >&2
    exit 1
  fi
done

target_pdb="${CG_TARGET_PDB:-}"
if [[ "${target_pdb}" == "NONE" || "${ora_rel}" == 11.* ]]; then
  target_pdb=""
elif [[ -z "${target_pdb}" ]]; then
  if [[ -n "${ORACLE_PDB:-}" ]]; then
    target_pdb="${ORACLE_PDB}"
  elif [[ -n "${ORACLE_DATABASE:-}" ]]; then
    target_pdb="${ORACLE_DATABASE}"
  elif [[ "${ORACLE_SID:-}" == "XE" ]]; then
    target_pdb="XEPDB1"
  else
    target_pdb="FREEPDB1"
  fi
fi

container_stmt=""
if [[ -n "${target_pdb}" ]]; then
  if [[ ! "${target_pdb}" =~ ^[A-Za-z][A-Za-z0-9_$#]{0,29}$ ]]; then
    echo "Invalid target PDB identifier: ${target_pdb}" >&2
    exit 1
  fi
  container_stmt="ALTER SESSION SET CONTAINER = ${target_pdb};"
fi

# Secrets go through stdin, never SQL*Plus argv, logs or committed SQL files.
sqlplus -s / as sysdba <<SQL
SET ECHO OFF VERIFY OFF FEEDBACK OFF
WHENEVER OSERROR EXIT FAILURE
WHENEVER SQLERROR EXIT SQL.SQLCODE ROLLBACK
${container_stmt}
DEFINE cg_password = '${CG_PASSWORD}'
DEFINE ro_password = '${RO_PASSWORD}'
@/opt/crimsongate-demo/00_users.sql
@/opt/crimsongate-demo/01_schema.sql
@/opt/crimsongate-demo/02_data.sql
@/opt/crimsongate-demo/03_modern.sql
EXIT SUCCESS
SQL

touch "${marker_file}" /tmp/crimsongate-demo-ready
