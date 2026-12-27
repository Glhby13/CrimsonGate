# Portable Oracle demo dataset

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
native JSON or SQL BOOLEAN. `03_modern.sql` uses dynamic SQL to load native `JSON` on 21c+ and `BOOLEAN`+`JSON` on 23ai+, skipping versions <21.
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
| CG_METRICS.MODERN_TYPES | Optional 21c+ native JSON and 23ai+ BOOLEAN, including NULL row |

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

## OrbStack / Apple Silicon local Docker profiles

Plain `docker compose up -d` and `docker compose pull` (used by CI e2e) start **only**
`grafana` (`GRAFANA_IMAGE` / `GRAFANA_VERSION` select 10.4.x–13.3.x). All Oracle and
auxiliary containers live behind explicit profiles, bind only to loopback (`127.0.0.1`),
and share the compose network alias `oracle` + host port `127.0.0.1:1521` so **only one
Oracle database can run at a time** (~2–3 GB RAM each):

| Profile | Service | Image / Platform | Service / SID | Notes |
| --- | --- | --- | --- | --- |
| *(default)* | `grafana` | `grafana/${GRAFANA_IMAGE}:${GRAFANA_VERSION}` | — | Only service started by plain `docker compose up -d` |
| `oracle` / `oracle-free` | `oracle-free` | `gvenzl/oracle-free:23-slim-faststart` (`linux/arm64`) | `FREEPDB1` | Native ARM64 23ai/26ai Free (includes `MODERN_TYPES`) |
| `oracle-xe21` | `oracle-xe21` | `gvenzl/oracle-xe:21-slim` (`linux/amd64`) | `XEPDB1` | Runs via OrbStack Rosetta (`shm_size: 1g`); fallback VM `oracle-legacy` `:1523` |
| `oracle-xe11` | `oracle-xe11` | `gvenzl/oracle-xe:11` (`linux/amd64`) | `XE` | Runs via OrbStack Rosetta (`ORACLE_BASE=/u01/app/oracle`, non-CDB, passwords <=30 chars); fallback VM `oracle-legacy` `:1521` |
| `oracle-19c` | `oracle-19c` | `crimsongate/oracle-database:19.19.0-ee` (`linux/arm64`) | `ORCLPDB1` | Local-only build via `./testdata/oracle/build-19c-arm64.sh`; fallback VM `oracle-legacy` `:1522` |
| `tls` | `oracle-tls` | `gvenzl/oracle-free:23-slim-faststart` (`linux/arm64`) | `FREEPDB1` | Enables TCPS on `127.0.0.1:2484` + auto-login wallet (generate certs first) |
| `alert-webhook` | `alert-webhook` | `python:3.12-alpine` | — | Local webhook receiver on `127.0.0.1:8088` (`http://alert-webhook:8080` in compose) |

Setup and validate without printing expanded `.env` secrets:

```sh
cd CrimsonGate   # repository root
cp testdata/oracle/.env.example .env
chmod 600 .env
# Fill ORACLE_PASSWORD, CG_PASSWORD, RO_PASSWORD locally (12-30 chars so 11g XE also works).
# Never commit .env or run plain `docker compose config` in shared logs.
docker compose config --quiet
docker compose --profile oracle-free config --quiet
docker compose --profile oracle-free up -d oracle-free
docker compose --profile oracle-free ps
```

`init/10-demo.sh` detects non-CDB 11g (`XE`) vs multitenant PDBs (`FREEPDB1`, `XEPDB1`,
`ORCLPDB1`), writes its completion marker to `${ORACLE_BASE}/oradata/.crimsongate-demo-ready`,
and passes credentials over SQL*Plus stdin without echo. Switch Oracle versions by stopping
the active Oracle profile before starting the next one:

```sh
./testdata/oracle/verify-container.sh oracle-free
docker compose --profile oracle-free stop oracle-free

docker compose --profile oracle-xe11 up -d oracle-xe11
./testdata/oracle/verify-container.sh oracle-xe11
```

Host `go-ora` DSNs (replace `<pw>` locally):
- Free / TLS TCP: `oracle://GRAFANA_RO:<pw>@127.0.0.1:1521/FREEPDB1`
- 21c XE: `oracle://GRAFANA_RO:<pw>@127.0.0.1:1521/XEPDB1`
- 19c EE: `oracle://GRAFANA_RO:<pw>@127.0.0.1:1521/ORCLPDB1`
- 11g XE: `oracle://GRAFANA_RO:<pw>@127.0.0.1:1521/XE`

From the Grafana compose network, every active Oracle service is reachable at host `oracle`.

### Local Oracle 19c ARM64 image build & fallback

Oracle 19c (`19.19.0` EE ARM64) is never pushed to any public registry. Check the plan and
verify the local installer SHA-256 before building:

```sh
./testdata/oracle/build-19c-arm64.sh --plan
./testdata/oracle/build-19c-arm64.sh --verify
./testdata/oracle/build-19c-arm64.sh --build
```

If local OL8 ARM64 build or first-boot DBCA is unsuitable, fall back to the `oracle-legacy`
VM (`192.168.128.13`: 11g `:1521/XE`, 19c `:1522/ORCLPDB1`, 21c `:1523/XEPDB1`).

### Local TCPS (port 2484) & alert webhook helpers

Generate gitignored self-signed certificates (`ca.pem`, `wrong-ca.pem` for negative tests,
`server.pem`/`server.p12` with SANs for `localhost`/`127.0.0.1`/`oracle*`, and `client.pem`/`client.key`
for mTLS) before starting the `tls` profile or setting `CG_ENABLE_TCPS=true`:

```sh
./testdata/oracle/tls/gen-certs.sh
docker compose --profile tls up -d oracle-tls
```

Start the local alert webhook receiver (`GET /healthz`, `POST /webhook`, `GET /requests`,
`DELETE /requests`) with `docker compose --profile alert-webhook up -d alert-webhook`.

Changing `.env` does not rotate existing persisted users. To reload fixture data,
run 01/02/03 as SYS in the target DB/PDB manually. For a completely fresh database, remove
**only that Oracle service's container and named volume** (`oracle-data`, `oracle-xe21-data`,
`oracle-xe11-data`, or `oracle-19c-data`). Do not run project-wide `down -v` when other dev
services have data. An init failure leaves health red; review the error, fix it,
and restart the Oracle container to retry the idempotent loader.

## Operational notes

- **Time-series freshness:** `02_data.sql` anchors `CG_METRICS.SERVER_METRICS` to `SYSTIMESTAMP` at load time (7 days back). Dashboards using "Last 7 days" go empty about a week after loading; rerun `02_data.sql` (as SYSDBA) to refresh.
- **Demo-only passwords:** passwords are passed as substitution variables and end up in the executed `CREATE/ALTER USER` statements, so a DBA can see them in `V$SQL` or audit trails. Use these scripts only for demo/test databases, never with production credentials.
- **Schema owners are locked:** `CG_SALES`, `CG_HR`, `CG_METRICS` are created `ACCOUNT LOCK` without `CREATE SESSION`; only `GRAFANA_RO` can log in.
- **`V$VERSION` grant:** `GRANT SELECT ON SYS.V_$VERSION` requires SYSDBA (or grant authority on that view). Without it the plugin health check falls back to `PRODUCT_COMPONENT_VERSION`.
- **`verify.sql` counts:** the expected `507` metric rows assume the default 7-day window in `02_data.sql`; update both together.

## Important change history

- 2026-12-27: release notes of stable and `rc` tags no longer say "beta" (`release.yml`); the
  notes of v1.1.2 to v1.1.5 were corrected. Plugin binaries are unchanged.
- 2026-12-27: 1.1.5 verification: 2.25 h TCPS soak (179,992 queries), mutual TLS, silent network
  drops (`soak/blackhole_proxy.py`), large results, several datasources sharing small pools, and
  integration on 11g, 21c and 26ai. Found and fixed a pool that stayed stuck after a TLS outage.
- 2026-12-14: resilience tests pass the SID on the admin connection, so `LockedAndExpiredAccounts`
  runs on SID targets (11g XE). `CG_IT_ORACLE_CONTAINER` must start with `crimsongate-oracle-`.
- 2026-12-14: 8.5 h accelerated soak on 26ai at `727d007` (v1.1.4) passed: 604,775 queries, no errors
  outside fault windows, 13 fault injections recovered (max 1.5 s), no panic, RSS slope 0.14 MB/h.
- 2026-12-13: `init/10-demo.sh` and `20-tcps.sh` run as child processes when the image *sources*
  them (19c), so the demo loader's `exit 0` no longer skips TCPS setup; `20-tcps.sh` falls back to
  static service registration when the listener receives none (19c answered ORA-12514).
- 2026-11-26: restrict Oracle bind mounts to seed/verification SQL and the test wallet; remove PKCS12 staging fallback and retain host CA/client keys outside container mounts.

- 2026-11-26: Added OrbStack Docker Compose profiles (`oracle-free`, `oracle-xe21`,
  `oracle-xe11`, `oracle-19c`, `tls`, `alert-webhook`), multi-version `init/10-demo.sh`
  (`XE` non-CDB + `FREEPDB1`/`XEPDB1`/`ORCLPDB1` PDBs, `${ORACLE_BASE}/oradata` marker),
  NLS-safe `02_data.sql`, TCPS 2484 wallet/certificate helpers, `verify-container.sh`,
  and local 19c ARM64 build plan (`build-19c-arm64.sh`).
- 2026-11-25: Added portable 11g-compatible base fixtures, optional modern types,
  read-only grants and native ARM64 Oracle dev service with automatic PDB load.

Verified locally on 2026-11-25: `23-slim` resolved to Oracle AI Database 26ai Free
23.26.4.0.0 on ARM64. Automatic init, two cleanup passes, two complete load passes,
and GRAFANA_RO verification passed (100 rows per business table, 507 metrics,
3 type rows, 2 modern rows). Unicode/emoji, all base type selections, view/synonym,
NULL values and rejected INSERT were checked. 11gR2, 19c and 21c were reviewed for
base-SQL compatibility but were not executed in this local verification.

### TCPS mount boundary

Oracle containers mount only the seed SQL files, verification SQL, init scripts, and
`tls/wallet`. Host `tls/certs` (including the CA and client private keys) is never
mounted into Oracle containers. The auto-login `cwallet.sso` contains the test server
private key in an obfuscated form and is intentionally readable by the container
Oracle user; use this fixture only for local self-signed testing. PKCS12 staging is
not supported; regenerate `cwallet.sso` with `gen-certs.sh` if missing.
