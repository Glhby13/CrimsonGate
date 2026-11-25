#!/usr/bin/env bash
# Author / Agent: Codex
set -euo pipefail
# Executed by the image on initialization and startup. Do not reload on restart.
if [[ -f /opt/oracle/oradata/.crimsongate-demo-ready ]]; then
  touch /tmp/crimsongate-demo-ready
  exit 0
fi
for name in CG_PASSWORD RO_PASSWORD; do
  value=${!name:-}
  if [[ ! $value =~ ^[A-Za-z][A-Za-z0-9_#]{11,62}$ ]]; then
    echo "Invalid $name: use 12-63 ASCII letters/digits/_/#, starting with a letter" >&2
    exit 1
  fi
done
# Secrets go through stdin, never SQL*Plus argv, logs or committed SQL files.
sqlplus -s / as sysdba <<SQL
SET ECHO OFF VERIFY OFF FEEDBACK OFF
WHENEVER OSERROR EXIT FAILURE
WHENEVER SQLERROR EXIT SQL.SQLCODE ROLLBACK
ALTER SESSION SET CONTAINER = FREEPDB1;
DEFINE cg_password = '$CG_PASSWORD'
DEFINE ro_password = '$RO_PASSWORD'
@/opt/crimsongate-demo/00_users.sql
@/opt/crimsongate-demo/01_schema.sql
@/opt/crimsongate-demo/02_data.sql
@/opt/crimsongate-demo/03_modern.sql
EXIT SUCCESS
SQL
touch /opt/oracle/oradata/.crimsongate-demo-ready /tmp/crimsongate-demo-ready
