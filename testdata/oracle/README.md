# Portable Oracle demo dataset

Author / Agent: Codex

Demo-only, synthetic data for CrimsonGate datasource development. No customer data
or passwords belong in this directory. Run in a disposable target database/PDB.

## Portable SQL: 11gR2 XE, 19c, 21c XE, 23ai / 26ai Free

Use SQL*Plus or SQLcl as SYSDBA (recommended) or a DBA with authority to create and
alter users, quotas, tables, views and private synonyms in other schemas, grant
object access, and grant SELECT on SYS.V_$VERSION. The fixture accounts themselves
only receive CREATE SESSION; the script executor creates their objects.
The USERS tablespace must exist and have about 30 MB available per owner.
On 11g XE connect to database service XE. On 19c connect to your **target PDB**;
on 21c XE use XEPDB1; on Free use FREEPDB1. Never create these local users in CDB$ROOT.
The same base SQL runs on each version; it uses explicit IDs, no identity columns,
native JSON or SQL BOOLEAN. `03_modern.sql` uses dynamic SQL and skips versions <23.
Actual execution on older releases remains a separate compatibility test.

From this directory, connect first (SQL*Plus prompts for the admin password):

```text
sqlplus /nolog
CONNECT SYS@//localhost:1521/FREEPDB1 AS SYSDBA
SET ECHO OFF VERIFY OFF
ACCEPT cg_password CHAR PROMPT 'Demo schema password: ' HIDE
ACCEPT ro_password CHAR PROMPT 'Read-only password: ' HIDE
@00_users.sql
@01_schema.sql
@02_data.sql
@03_modern.sql
EXIT
```

Replace the host/service only, as described above. SQLcl accepts the same commands.
Passwords must start with a letter and contain 12–63 ASCII letters, digits,
underscore or #. For 11g use at most 30 characters (12–30 works on every version).
Do not use quotes, ampersands or whitespace: these are trusted SQL*Plus
substitution values (`&cg_password`, `&ro_password`), not bind parameters.
`00_users.sql` disables substitution echo and undefines both variables after use.
It creates/updates passwords on the four demo accounts, grants CREATE SESSION and
30 MB quota on USERS to the three owners. It grants SELECT on SYS.V_$VERSION
(directly, no dictionary-wide role); if your managed DBA cannot grant it, have SYS
run that statement in the target PDB. No ANY privilege is granted to demo users.

`01_schema.sql` recreates base demo tables/views/synonym and object-level SELECT
grants. `02_data.sql` replaces rows transactionally; business values are deterministic,
while time-series timestamps are relative to UTC SYSTIMESTAMP at load time.
`03_modern.sql` replaces its optional BOOLEAN/JSON rows. Re-running 00–03 is safe
for this fixture but destroys any edits in the demo base tables. It does not remove
pre-existing privileges from accounts: use fresh names/a disposable database;
`verify.sql` rejects unexpected system privileges or roles on GRAFANA_RO.
DDL commits implicitly. If a load fails, fix the cause and run the sequence again.

| Object | Rows / purpose |
| --- | --- |
| CG_SALES.CUSTOMERS / ORDERS | 100 each, FK and numeric amounts |
| CG_HR.DEPARTMENTS / EMPLOYEES | 100 each, FK, national-character names |
| CG_SALES.ORDER_SUMMARY | 100 grouped customer rows |
| CG_METRICS.SERVER_METRICS | 507, 3 hosts hourly over the previous 7 days |
| GRAFANA_RO.SERVER_METRICS | Private synonym for the metrics table |
| CG_METRICS.TYPE_ZOO | 3, including all-NULL payload and negative numbers |
| CG_METRICS.SLOW_QUERY | Bounded 100-million-term Cartesian aggregate for timeout tests |
| CG_METRICS.MODERN_TYPES | Optional 23+ BOOLEAN and JSON, including NULL row |

TYPE_ZOO covers NUMBER integer/decimal, BINARY_FLOAT/DOUBLE, VARCHAR2/NVARCHAR2,
CHAR/NCHAR, CLOB/NCLOB/BLOB/RAW, DATE, TIMESTAMP(6), both timezone timestamp
variants, and both interval families. UNISTR uses UTF-16 surrogate pairs to load
Indonesian and emoji safely regardless of SQL client file encoding. NVARCHAR2 and
NCLOB require a national character set that supports those pairs (normally AL16UTF16).
Set the client encoding to UTF-8 (`NLS_LANG=.AL32UTF8`) to display emoji.
TIMESTAMP without a zone is stored as UTC by convention; set the client session
time zone to UTC when comparing local-time-zone timestamps. Conversion/type support
in a datasource driver is a separate test from SQL fixture correctness.

Connect as GRAFANA_RO to run `@verify.sql`; it checks counts, view, synonym, NULLs,
privileges and denied INSERT. Example panel query:

```sql
SELECT ts AS time, host, cpu, mem
FROM CG_METRICS.SERVER_METRICS
WHERE ts >= CAST(SYSTIMESTAMP AT TIME ZONE 'UTC' AS TIMESTAMP) - INTERVAL '7' DAY
ORDER BY ts, host;
```

For timeout/cancellation tests only, issue `SELECT * FROM CG_METRICS.SLOW_QUERY`
with a short client deadline. Runtime varies with hardware and optimizer; there
is no guaranteed sleep duration or DBMS_LOCK grant. Never poll this view in panels.
Cleanup as SYSDBA/admin: `@99_drop.sql` idempotently drops **all four accounts and
every object they own**. Disconnect demo users first; it does not kill sessions.

## Apple Silicon local Docker

Based on the [gvenzl Oracle Free image](https://github.com/gvenzl/oci-oracle-free),
whose 23.5+ images support ARM64. The compose service uses `23-slim`, native ARM64,
persistent `oracle-data`, a database+fixture healthcheck and localhost-only 1521.
The existing Grafana service is unchanged. Only the oracle service needs starting:

```sh
cd /Users/macbook/Documents/custom-apps/oracle-grafana-datasource/CrimsonGate
cp testdata/oracle/.env.example .env
chmod 600 .env
# Fill all three values locally; do not commit .env or print it in logs.
docker info
docker compose config --quiet
docker compose up -d oracle
docker compose ps oracle
```

The repository-root `.env` is ignored by git. `ORACLE_PASSWORD` configures SYS/SYSTEM;
`CG_PASSWORD` supplies `&cg_password`, and `RO_PASSWORD` supplies `&ro_password`.
There are no default passwords. The init shell selects FREEPDB1 before running
00–03; it passes secrets through SQL*Plus stdin without command echo. A persistent
completion marker prevents reloads on restart. Health goes green only after init.
Do not share `docker inspect`/`docker compose config` output: container environment
variables contain local credentials; use `config --quiet` for validation.

Verify as GRAFANA_RO without putting the password in process arguments/history:

```sh
docker compose exec -T oracle bash -c 'export NLS_LANG=.AL32UTF8; sqlplus -s /nolog <<SQL
SET ECHO OFF VERIFY OFF
WHENEVER SQLERROR EXIT SQL.SQLCODE
CONNECT GRAFANA_RO/"${RO_PASSWORD}"@//localhost:1521/FREEPDB1
@/opt/crimsongate-demo/verify.sql
EXIT
SQL'
```

Host go-ora DSN (replace `<pw>` locally):
`oracle://GRAFANA_RO:<pw>@localhost:1521/FREEPDB1`.
From the Grafana compose network use host `oracle` instead of `localhost`.

Changing `.env` does not rotate existing persisted users. To reload fixture data,
run 01/02/03 as SYS in FREEPDB1 manually. For a completely fresh database, remove
**only the Oracle container and its named volume** after checking the volume name;
this erases the local database. Do not run project-wide `down -v` when other dev
services have data. An init failure leaves health red; review the error, fix it,
and restart Oracle to retry the idempotent loader.

## Operational notes

- **Time-series freshness:** `02_data.sql` anchors `CG_METRICS.SERVER_METRICS` to `SYSTIMESTAMP` at load time (7 days back). Dashboards using "Last 7 days" go empty about a week after loading; rerun `02_data.sql` (as SYSDBA) to refresh.
- **Demo-only passwords:** passwords are passed as substitution variables and end up in the executed `CREATE/ALTER USER` statements, so a DBA can see them in `V$SQL` or audit trails. Use these scripts only for demo/test databases, never with production credentials.
- **Schema owners are locked:** `CG_SALES`, `CG_HR`, `CG_METRICS` are created `ACCOUNT LOCK` without `CREATE SESSION`; only `GRAFANA_RO` can log in.
- **`V$VERSION` grant:** `GRANT SELECT ON SYS.V_$VERSION` requires SYSDBA (or grant authority on that view). Without it the plugin health check falls back to `PRODUCT_COMPONENT_VERSION`.
- **`verify.sql` counts:** the expected `507` metric rows assume the default 7-day window in `02_data.sql`; update both together.

## Important change history

- 2026-11-25: Added portable 11g-compatible base fixtures, optional modern types,
  read-only grants and native ARM64 Oracle dev service with automatic PDB load.

Verified locally on 2026-11-25: `23-slim` resolved to Oracle AI Database 26ai Free
23.26.4.0.0 on ARM64. Automatic init, two cleanup passes, two complete load passes,
and GRAFANA_RO verification passed (100 rows per business table, 507 metrics,
3 type rows, 2 modern rows). Unicode/emoji, all base type selections, view/synonym,
NULL values and rejected INSERT were checked. 11gR2, 19c and 21c were reviewed for
base-SQL compatibility but were not executed in this local verification.
