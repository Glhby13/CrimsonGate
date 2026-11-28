# CrimsonGate: Oracle Database data source for Grafana

> **Status: stable (`v1.0.0`).** Verified across Grafana **10.4.7 – 13.3.2** and Oracle Database
> **11gR2 – 26ai**, including an 11-hour accelerated soak test (~785k queries, 0 clean errors, 0 panics,
> 17/17 fault recoveries <= 1.52s).
> **Signing:** `v1.0.0` is distributed unsigned; configure `allow_loading_unsigned_plugins = crimsongate-datasource`
> (private Grafana plugin signing may be added in a future release).

CrimsonGate (`crimsongate-datasource`) lets Grafana query Oracle Database directly: dashboards,
Explore, template variables and alerting. It has a Go backend (pure-Go Oracle driver, no Oracle
Instant Client needed) and a SQL editor with a visual query builder.

## Features

- **Query editor**: visual builder (schema, table, columns, aggregation, filter, group, order,
  limit) and a code editor with Oracle autocompletion for schemas, tables, columns and functions.
  Picking a table without columns runs `SELECT * ... FETCH FIRST 50 ROWS ONLY` (`ROWNUM` on 11g).
- **Formats**: table and time series (long frames are converted to wide time series).
- **Macros**: `$__timeFilter(col)`, `$__timeFrom()`, `$__timeTo()`, `$__timeGroup(col, interval[, fill])`,
  `$__timeGroupAlias(...)`, `$__unixEpochFilter(col)`, `$__unixEpochFrom()`, `$__unixEpochTo()`,
  `$__unixEpochGroup(...)`, `$__unixEpochGroupAlias(...)`, `$__unixEpochNano*` variants, `$__interval`.
- **Template variables**: SQL variable queries, `__text` / `__value` columns, `$__searchFilter`.
- **Alerting**: backend data source, so queries run in Grafana alert rules.
- **Connections**: service name, SID or full TNS descriptor; TCPS (TLS) with CA / client
  certificates; connection pool, query timeout and row limit settings.
- **Local integration & release-readiness harness**: serial Oracle 11g/19c/21c/26ai Compose profiles,
  seeded read-only fixtures, TCPS verification, `mage integration`, provisioned demo dashboard,
  Unified Alerting E2E, `v0.2.3-beta` upgrade verifier, and a 72-hour soak harness (see
  [testdata/oracle](testdata/oracle/README.md)).
- **Safety**: passwords and certificates are stored in Grafana's encrypted `secureJsonData`;
  read-only user recommended; row and time limits enforced in the backend.

## Compatibility

| Component | Supported |
|---|---|
| Grafana | **10.4.7 – 13.3.2** (`grafanaDependency >= 10.4.7`; CI E2E verified on 10.4.7, 10.4.19, 11.6.16, 12.4.16, 13.0.14, 13.3.2). |
| Oracle Database | 11gR2 (11.2) and later: 12c, 18c, 19c, 21c, 23ai / 26ai. Row limiting uses `FETCH FIRST` on 12c+ and `ROWNUM` on 11g. |
| Grafana server OS/arch | Linux `amd64` and `arm64` (backend binaries `gpx_crimsongate_linux_*`). |

Oracle behaviour notes:

- On 23ai / 26ai, SQL `BOOLEAN` columns are returned as numbers (`1`, `0`, or `NULL`), because the server converts them for the driver's protocol level.
- A query result keeps about 64 MiB of text (a soft limit: the row that crosses it is kept, then the result is truncated with a notice). A query fails if one fetch batch holds more than 128 MiB of LOB data; select fewer LOB columns or use `DBMS_LOB.SUBSTR`.
- Empty `CLOB` / `BLOB` values stay distinct from `NULL`. LOB values are read through locators, which adds one database round trip per LOB value, so avoid selecting LOB columns over many rows.

## Installation

CrimsonGate is not yet signed or listed in the Grafana plugin catalog, so Grafana must be told to
load it unsigned (see step 2). Download the zip of the version you want from the repository's
**Releases** page (`crimsongate-datasource-<version>.zip`).

### 1. Install the plugin files

**Grafana CLI**

```bash
grafana cli --pluginUrl ./crimsongate-datasource-1.0.0.zip plugins install crimsongate-datasource
```

**Manual** (any Grafana installation): unzip into Grafana's plugin directory
(`/var/lib/grafana/plugins` by default, see `[paths] plugins` in `grafana.ini`):

```bash
unzip crimsongate-datasource-1.0.0.zip -d /var/lib/grafana/plugins/
# result: /var/lib/grafana/plugins/crimsongate-datasource/{plugin.json,module.js,gpx_crimsongate_linux_*}
```

**Docker**

```bash
docker run -d -p 3000:3000 \
  -v "$PWD/crimsongate-datasource:/var/lib/grafana/plugins/crimsongate-datasource:ro" \
  -e GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=crimsongate-datasource \
  grafana/grafana:13.3.2
```

**Kubernetes / offline servers**: bake the plugin into your Grafana image (copy it to
`/usr/share/grafana/data/plugins-bundled/crimsongate-datasource/` and set
`GF_PATHS_PLUGINS=/usr/share/grafana/data/plugins-bundled`, which an `emptyDir` or PVC on
`/var/lib/grafana` cannot hide), or mount it from a volume. Servers without internet access should
also set `[plugins] preinstall_disabled = true` (`GF_PLUGINS_PREINSTALL_DISABLED=true`).

### 2. Allow the unsigned plugin

```ini
# grafana.ini
[plugins]
allow_loading_unsigned_plugins = crimsongate-datasource
```

or `GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=crimsongate-datasource`. Restart Grafana, then check
**Administration → Plugins and data → Plugins → CrimsonGate**.

### 3. Create an Oracle read-only user

Grant only what dashboards need:

```sql
CREATE USER grafana_ro IDENTIFIED BY "<strong password>";
GRANT CREATE SESSION TO grafana_ro;
GRANT SELECT ON app_schema.some_table TO grafana_ro;      -- per table or view
GRANT SELECT ON SYS.V_$VERSION TO grafana_ro;             -- optional: version shown by "Save & test"
```

The schema, table and column pickers list what the user can see through `ALL_TABLES`, `ALL_VIEWS`
and `ALL_TAB_COLUMNS`.

## Configuration

**Connections → Data sources → Add data source → CrimsonGate**

| Setting | Notes |
|---|---|
| Host / Port | Default port `1521`. |
| Connection type | `Service name` (e.g. `FREEPDB1`, `ORCLPDB1`), `SID` (e.g. `XE` on 11g) or `TNS descriptor` (full `(DESCRIPTION=...)`). |
| User / Password | Password is stored encrypted (`secureJsonData`). |
| TLS mode | `disable`, `tcps` (verify server), `tcps-skip-verify` (testing only). CA, client certificate and key are secure fields. |
| Pool | Max open (10), max idle (2), connection max lifetime (14400 s). |
| Query timeout / Max rows | 60 s and 100000 rows by default; larger results are truncated with a notice. |
| Session time zone | Optional `ALTER SESSION SET TIME_ZONE` value. |

**Save & test** runs a health check and shows the Oracle version.

### Provisioning

```yaml
apiVersion: 1
datasources:
  - name: Oracle
    type: crimsongate-datasource
    access: proxy
    jsonData:
      host: db.example.com
      port: 1521
      connectionType: serviceName      # serviceName | sid | tns
      serviceName: ORCLPDB1
      user: GRAFANA_RO
      tlsMode: disable                 # disable | tcps | tcps-skip-verify
      queryTimeoutSeconds: 60
      maxRows: 100000
    secureJsonData:
      password: $ORACLE_RO_PASSWORD
```

## Writing queries

```sql
-- Time series: one row per time bucket
SELECT $__timeGroupAlias(created_at, $__interval), COUNT(*) AS orders
FROM sales.orders
WHERE $__timeFilter(created_at)
GROUP BY $__timeGroup(created_at, $__interval)
ORDER BY 1
```

- Time columns must be `DATE` or `TIMESTAMP`; the time column should be named `time` (the
  `...Alias` macros do this) and the result ordered by time.
- Unquoted Oracle identifiers are upper case; the builder quotes mixed-case names automatically.
- Variable query example: `SELECT region AS "__text", region_id AS "__value" FROM sales.regions`.
- Macro column arguments must be a plain column or expression: comments, `;`, nested macros and
  `q'[...]'` quoting inside a macro argument are rejected.
- In the builder, LIKE values match `%` and `_` literally; type the pattern in code mode for wildcards.

## Build from source

Requirements: Node.js (see `.nvmrc`), Go (see `go.mod`), [Mage](https://magefile.org/).

```bash
npm ci
npm run build                         # frontend → dist/
mage -v build:linux build:linuxARM64  # backend → dist/gpx_crimsongate_linux_{amd64,arm64}
```

The `dist/` directory is the plugin. Package it as a zip with a top-level
`crimsongate-datasource/` folder.

### Development

```bash
npm run dev                  # webpack watch
npm run server               # Grafana from docker-compose with the plugin mounted
npm run test:ci              # Jest (frontend)
npm run typecheck && npm run lint
go test ./pkg/...            # backend
npm run e2e                  # Playwright (@grafana/plugin-e2e)
```

`docker-compose.yaml` also starts an Oracle Free database with a synthetic demo dataset; see
[`testdata/oracle/README.md`](testdata/oracle/README.md).

## Versioning and releases

- Versions follow Semantic Versioning (`MAJOR.MINOR.PATCH`; `package.json` → `plugin.json`).
- Stable releases are tagged `vX.Y.Z` (starting with `v1.0.0`); pre-releases use `vX.Y.Z-beta` or `vX.Y.Z-rc.N`.
- The release workflow builds the plugin zip (`linux/amd64` + `linux/arm64`) and SHA-256 checksum and attaches them to GitHub Releases.
- `v1.0.0` is unsigned (`allow_loading_unsigned_plugins = crimsongate-datasource`).
- See [CHANGELOG.md](CHANGELOG.md) for what changed in each version.

## Security

- Use a dedicated read-only Oracle user; CrimsonGate runs whatever SQL a dashboard editor writes.
- Prefer `tcps` with a CA certificate over plain TCP across untrusted networks.
- Report security issues privately to the repository owner rather than in public issues.
- Error messages shown in Grafana are sanitized (no DSN, password or host details).
- Known bundled frontend advisories (`js-cookie` 2.x, `i18next` 23 via @grafana/plugin-ui 0.16.1)
  remain because their fixes require Grafana 13-only packages; see CHANGELOG.

## License

Apache License 2.0, see [LICENSE](LICENSE) and [NOTICE](NOTICE). Includes a modified copy of
[go-ora](https://github.com/sijms/go-ora) (MIT), see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

"Grafana" and "Oracle" are trademarks of their respective owners. CrimsonGate is an independent
project, not affiliated with or endorsed by Grafana Labs or Oracle Corporation.

## Important change history

- 2026-11-29 (1.0.0): first stable release; passed 11-hour accelerated soak test (785,686 queries, 0 clean errors, RSS slope +0.041 MB/h, p95 ratio 0.99x, 17/17 fault recoveries <= 1.52s, 44 alert webhook events), added headless soak runner & trend analyzer, documented unsigned plugin policy.
- 2026-11-28 (0.6.0-beta): release-readiness verification (alerting E2E on 10.4.7 & 13.3.2, v0.2.3-beta upgrade path, provisioned demo dashboard, install-from-README checks, 72h soak harness), macro nested-parens & multibyte `q'...'` support, idle-threshold checkout ping, NLS-safe date/datetime & boolean builder literals, and empty long time-series frame fix.
- 2026-11-28 (0.5.0-beta): connection resilience, sanitized errors, macro and builder hardening, fuzz tests.
- 2026-11-27 (0.4.0-beta): Grafana 10.4 support, Oracle 11g/19c/21c/26ai integration suite, result memory limits.
- 2026-11-26: fixed `$__timeGroup` fill modes and empty-LOB handling
  (`LOB FETCH=STREAM` plus vendored go-ora Patch 4).
- 2026-11-26 (unreleased): added the serial Oracle integration harness and TCPS
  fixtures. Oracle containers mount only seed SQL and the test wallet; host CA
  and client private keys remain outside container mounts. Grafana 10.4.7 build
  baseline and expanded compatibility tests are under validation.
