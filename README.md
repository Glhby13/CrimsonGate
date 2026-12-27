# CrimsonGate — Grafana Oracle Datasource Plugin (Open Source)

**CrimsonGate is a free, open-source Oracle Database data source plugin for Grafana OSS. Run SQL against Oracle 11g–26ai for dashboards, alerting and variables — pure-Go backend, no Oracle Instant Client required.**

[![Release](https://img.shields.io/github/v/release/Glhby13/CrimsonGate?label=release)](https://github.com/Glhby13/CrimsonGate/releases)
[![Grafana](https://img.shields.io/badge/Grafana-10.4.7%20--%2013.3.2-F46800)](https://grafana.com/)
[![Oracle](https://img.shields.io/badge/Oracle%20Database-11gR2%20--%2026ai-F80000)](https://www.oracle.com/database/)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)

> **Unsigned plugin notice:** CrimsonGate releases (current: `v1.1.5`) are distributed unsigned. Configure `allow_loading_unsigned_plugins = crimsongate-datasource` in Grafana (see [Installation](#installation)).

---

## Screenshots

Captured from a real Grafana 13.3.2 instance connected to Oracle Database 26ai Free.

### Dashboards with time series, stats, tables and annotations

![CrimsonGate dashboard with Oracle time series, stats, bar chart and tables](src/img/screenshots/dashboard-overview.png)

### Template variables populated by SQL

![Grafana template variable populated from an Oracle SQL query](src/img/screenshots/template-variables.png)

### SQL editor with Grafana macros

![CrimsonGate SQL code editor using $__timeGroupAlias and $__timeFilter macros](src/img/screenshots/sql-editor-macros.png)

### Visual query builder (schemas, tables, columns, aggregations, group by)

![CrimsonGate visual query builder generating Oracle SQL](src/img/screenshots/visual-query-builder.png)

### Unified Alerting on Oracle queries

![Grafana alert rule evaluating an Oracle query through CrimsonGate](src/img/screenshots/unified-alerting.png)

### Connection, TLS, pool limits and safety options

![CrimsonGate data source settings: connection type, authentication, TLS/TCPS](src/img/screenshots/config-connection-tls.png)

![CrimsonGate additional settings: connection pool, timeouts, time zones, read-only SQL guard](src/img/screenshots/config-advanced-safety.png)

## Why CrimsonGate?

Looking for a **Grafana Oracle datasource** that works on **Grafana OSS** without an Enterprise license? CrimsonGate is built for that case.

| | CrimsonGate | Grafana Labs official Oracle plugin |
|---|---|---|
| **License / cost** | Free, open source (Apache-2.0) | Commercial: requires Grafana Enterprise or a Grafana Cloud Pro/Advanced plan |
| **Runs on Grafana OSS** | Yes, no license key | Needs an Enterprise license |
| **Oracle Instant Client** | Not needed (pure-Go driver) | Not needed since v3 (also pure Go) |

CrimsonGate also provides a visual query builder, a SQL editor with Grafana macros, template variables, annotations and server-side Unified Alerting. See [Features](#features) and the [Compatibility](#compatibility) table for supported Grafana and Oracle versions. Comparison reflects the official plugin's public documentation at the time of writing.

## Overview

CrimsonGate (`crimsongate-datasource`) connects Grafana directly to Oracle Database for **dashboards**, **Explore**, **template variables**, **annotations**, and **Unified Alerting**.

Because its Go backend uses a pure-Go Oracle wire-protocol driver, you do **not** need to install Oracle Instant Client, `LD_LIBRARY_PATH`, or CGO dependencies on your Grafana server or container images.

## Features

- **Visual Query Builder & SQL Code Editor**
  - Point-and-click builder for schemas, tables, columns, aggregations, filters, `GROUP BY`, `ORDER BY`, and row limits (automatically uses `FETCH FIRST n ROWS ONLY` on Oracle 12c+ and `ROWNUM` on 11g).
  - SQL code editor with autocompletion for schemas, tables, columns, Oracle functions, and Grafana macros.
  - Selecting a table without choosing columns runs a safe preview (`SELECT * ...` limited to 50 rows).
- **Table & Time Series Formats**
  - Native table output and time-series framing, including automatic long-to-wide conversion for multi-series queries and gap filling (`NULL`, `previous`, or constant value).
- **Grafana Macros & Template Variables**
  - Full set of time-filter, time-bucket, and Unix-epoch macros (`$__timeFilter`, `$__timeGroupAlias`, `$__unixEpochFilter`, `$__interval`, and more).
  - SQL variable queries with `__text` / `__value` columns, multi-value interpolation, and `$__searchFilter` (bare or inside quotes).
- **Unified Alerting**
  - Full backend data source implementation — queries execute server-side in Grafana alert rules without requiring a browser session.
- **Flexible Connectivity & TLS**
  - Connect using a **Service Name**, **SID**, or full **TNS Descriptor**.
  - Optional **TCPS (TLS)** with custom CA, client certificate/key, or Oracle wallet (use either PEM certificates or a wallet; PEM settings replace the wallet certificates).
  - Configurable connection pool, query timeout, max rows, and session time zone.
- **Operational Safety & Resilience**
  - Built-in **read-only SQL guard** (enabled by default) rejects non-`SELECT`/`WITH` statements and multi-statement batches before they reach Oracle.
  - Automatic **big-number precision preservation** promotes integers outside the `float64` safe range (`|n| > 2^53 - 1`) to exact strings so large IDs and account numbers never lose digits. Decimals and ratios stay numeric `float64`, so values with more than about 15 significant decimal digits are rounded; cast them to text in SQL (`TO_CHAR(...)`) if you need every digit.
  - Passwords and TLS keys are stored in Grafana's encrypted `secureJsonData`.
  - Automatic recovery from dropped or restarted database connections without restarting Grafana.
  - Recovery after a firewall or NAT silently drops idle connections: the pool is replaced and a connection attempt never outlives the query timeout.
  - Built-in memory and row guardrails (configurable row limit, 64 MiB result text cap, 128 MiB LOB fetch batch cap) and sanitized error messages that never expose credentials or connection strings.
- **Timezone & Compatibility Options**
  - Configurable `naiveTimeZone` for timezone-naive `DATE`/`TIMESTAMP` columns, plus optional `outputMode` (`typed` / `string`), `frameNameMode` (`refId` / `response`), and bare `$__from`/`$__to` macro expansion for smooth dashboard migrations.

## Compatibility

| Component | Supported Versions | Notes |
|---|---|---|
| **Grafana** | **10.4.7 – 13.3.2** (`>= 10.4.7`) | CI E2E verified on 10.4.7, 10.4.19, 11.6.16, 12.4.16, 13.0.14, and 13.3.2. |
| **Oracle Database** | **11gR2 – 26ai** | Tested across 11g XE, 19c EE, 21c XE, and 26ai Free. Uses `FETCH FIRST` on 12c+ and `ROWNUM` on 11g. |
| **Grafana Server OS/Arch** | **Linux `amd64` and `arm64`** | Packaged with `gpx_crimsongate_linux_amd64` and `gpx_crimsongate_linux_arm64`. |

### Oracle Behavior & Limits

- **Oracle 23ai / 26ai `BOOLEAN` columns:** Returned as numeric `1`, `0`, or `NULL` because the database converts native SQL booleans for the driver's protocol level.
- **Result size guardrails:** A single query result keeps up to ~64 MiB of text (soft limit: the row crossing the threshold is retained and remaining rows are truncated with a notice). A query fails with a clear error if a single fetch batch exceeds 128 MiB of LOB data — select fewer LOB columns or use `DBMS_LOB.SUBSTR`.
- **`CLOB` / `BLOB` handling:** Empty LOBs are preserved as empty values rather than `NULL`. Because LOBs are fetched via locators (one round trip per LOB value), avoid selecting LOB columns across large row sets.

---

## Installation

Download the release archive (`crimsongate-datasource-<version>.zip`) and its `.sha256` checksum from the [**Releases**](https://github.com/Glhby13/CrimsonGate/releases) page.

### 1. Verify the Checksum (Recommended)

```bash
sha256sum -c crimsongate-datasource-1.1.5.zip.sha256
```

### 2. Install the Plugin

Choose the method that matches your deployment:

#### Option A — Grafana CLI

```bash
grafana cli --pluginUrl ./crimsongate-datasource-1.1.5.zip plugins install crimsongate-datasource
```

#### Option B — Manual Installation

Unzip the archive into Grafana's plugins directory (`/var/lib/grafana/plugins` by default; check `[paths] plugins` in `grafana.ini`):

```bash
unzip crimsongate-datasource-1.1.5.zip -d /var/lib/grafana/plugins/
# Expected layout:
# /var/lib/grafana/plugins/crimsongate-datasource/{plugin.json,module.js,gpx_crimsongate_linux_*}
```

#### Option C — Docker

```bash
unzip crimsongate-datasource-1.1.5.zip -d ./plugins

docker run -d -p 3000:3000 \
  -v "$PWD/plugins/crimsongate-datasource:/var/lib/grafana/plugins/crimsongate-datasource:ro" \
  -e GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=crimsongate-datasource \
  grafana/grafana:13.3.2
```

#### Option D — Kubernetes / Air-Gapped (Offline) Environments

Bake the plugin directory into a custom Grafana image under `/usr/share/grafana/data/plugins-bundled/crimsongate-datasource/` and configure:

```bash
GF_PATHS_PLUGINS=/usr/share/grafana/data/plugins-bundled
GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=crimsongate-datasource
GF_PLUGINS_PREINSTALL_DISABLED=true
```

Placing the plugin in `plugins-bundled` prevents an `emptyDir` or PVC mounted on `/var/lib/grafana` from hiding it.

### 3. Allow the Unsigned Plugin

Add the plugin ID to `grafana.ini`:

```ini
[plugins]
allow_loading_unsigned_plugins = crimsongate-datasource
```

Or set the environment variable:

```bash
GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=crimsongate-datasource
```

Restart Grafana, then verify the plugin appears under **Administration → Plugins and data → Plugins → CrimsonGate**.

### 4. Create a Read-Only Oracle User

Always connect Grafana with a dedicated, least-privilege read-only database account:

```sql
CREATE USER grafana_ro IDENTIFIED BY "<strong-password>";
GRANT CREATE SESSION TO grafana_ro;
GRANT SELECT ON app_schema.some_table TO grafana_ro; -- grant only required tables/views
GRANT SELECT ON SYS.V_$VERSION TO grafana_ro;        -- optional: displays Oracle version on Save & test
```

The visual query builder discovers schemas, tables, and columns via `ALL_TABLES`, `ALL_VIEWS`, and `ALL_TAB_COLUMNS`, so users only see objects they have `SELECT` access to.

---

## Configuration

Navigate to **Connections → Data sources → Add data source → CrimsonGate**.

| Setting | Default | Description |
|---|---|---|
| **Host / Port** | `1521` | Oracle database hostname or IP and listener port. |
| **Connection type** | `Service name` | `Service name` (e.g. `ORCLPDB1`, `FREEPDB1`), `SID` (e.g. `XE`), or `TNS descriptor` (full `(DESCRIPTION=...)`). |
| **User / Password** | — | Oracle username and password (password is stored encrypted in `secureJsonData`). |
| **TLS mode** | `disable` | `disable` (plain TCP), `tcps` (TLS with server certificate verification), or `tcps-skip-verify` (testing only). CA certificate, client certificate, and client key are stored in `secureJsonData`. |
| **Connection pool** | `10` / `2` / `14400s` | Max open connections, max idle connections, and connection max lifetime. |
| **Query timeout** | `60s` | Maximum execution time per query. |
| **Max rows** | `100000` | Maximum rows returned per query (larger results are truncated with a notice). |
| **Session time zone** | *(empty)* | Optional `ALTER SESSION SET TIME_ZONE` value (e.g. `UTC`, `+07:00`). |

Click **Save & test** to verify connectivity and display the Oracle Database version.

### Provisioning Example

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
      maxOpenConns: 10
      maxIdleConns: 2
      connMaxLifetimeSeconds: 14400
      queryTimeoutSeconds: 60
      maxRows: 100000
    secureJsonData:
      password: $ORACLE_RO_PASSWORD
```

---

## Writing Queries

### Time Series Example

```sql
SELECT
  $__timeGroupAlias(created_at, $__interval),
  COUNT(*) AS orders
FROM sales.orders
WHERE $__timeFilter(created_at)
GROUP BY $__timeGroup(created_at, $__interval)
ORDER BY 1
```

- Time columns should be `DATE` or `TIMESTAMP`, aliased as `time` (handled automatically by the `...Alias` macros), and ordered chronologically.
- Multi-series queries (time column + one or more string label columns + numeric value column) are automatically pivoted into wide time-series frames.

### Template Variable Example

```sql
SELECT
  region_name AS "__text",
  region_id   AS "__value"
FROM sales.regions
ORDER BY region_name
```

### Macro Reference

| Macro | Description |
|---|---|
| `$__timeFilter(col)` | Expands to a time-range predicate on `DATE`/`TIMESTAMP` column `col`. |
| `$__timeFrom()` / `$__timeTo()` | Start and end of the dashboard time range as Oracle timestamp literals. |
| `$__timeGroup(col, interval[, fill])` | Buckets `col` into `interval` (e.g. `'5m'`, `$__interval`). Optional `fill`: `NULL`, `previous`, or a numeric value. |
| `$__timeGroupAlias(col, interval[, fill])` | Same as `$__timeGroup`, aliased as `"time"`. |
| `$__unixEpochFilter(col)` | Time-range predicate for numeric Unix-epoch (seconds) columns. |
| `$__unixEpochFrom()` / `$__unixEpochTo()` | Dashboard time range start/end in Unix seconds. |
| `$__unixEpochGroup(col, interval[, fill])` | Time bucketing for Unix-epoch (seconds) columns (`...Alias` variant available). |
| `$__unixEpochNanoFilter(col)` | Time-range predicate for Unix-epoch nanosecond columns (`$__unixEpochNanoFrom()` / `$__unixEpochNanoTo()` also supported). |
| `$__interval` | Grafana's auto-calculated interval for the current panel and time range. |

### Query Editor Tips

- **Case sensitivity:** Unquoted Oracle identifiers default to uppercase; the visual builder automatically quotes mixed-case identifiers.
- **Wildcards in `LIKE`:** In visual builder mode, `%` and `_` in `LIKE` filters are matched literally (`ESCAPE '\'`). Switch to SQL code mode when you want SQL wildcard matching.
- **Macro safety:** Macro column arguments accept plain columns or simple expressions (including balanced functions like `TRUNC(created_at)` or `COALESCE(a, b)`). Comments, semicolons (`;`), nested macros, and `q'[...]'` quoting inside macro arguments are rejected.

---

## FAQ

### How do I connect Grafana to Oracle Database?
Install CrimsonGate (see [Installation](#installation)), add a new data source of type **CrimsonGate**, then enter host, port, and a Service Name, SID, or TNS descriptor with a read-only Oracle user. See [Configuration](#configuration).

### Is there a free Grafana Oracle datasource for Grafana OSS?
Yes. CrimsonGate is Apache-2.0 licensed and runs on Grafana OSS 10.4.7 through 13.3.2.

### Do I need Oracle Instant Client?
No. The Go backend uses a pure-Go Oracle driver, so there is no CGO, Instant Client, or `LD_LIBRARY_PATH` to manage, including in minimal container images.

### Which Oracle versions are supported?
Oracle Database 11gR2, 12c, 19c, 21c, 23ai and 26ai (tested on 11g XE, 19c, 21c XE and 26ai Free). 11g uses `ROWNUM`, 12c+ uses `FETCH FIRST`.

### Does it support Grafana alerting and template variables?
Yes. It is a full backend data source, so Unified Alerting rules run server-side, and SQL variable queries with `__text` / `__value` are supported.

### Can it modify my data?
Not by default. A read-only SQL guard rejects anything except `SELECT` / `WITH`, and you should still connect with a read-only Oracle account.

## Troubleshooting

| Symptom | Cause & Fix |
|---|---|
| Plugin does not appear in Grafana | Ensure `allow_loading_unsigned_plugins = crimsongate-datasource` is set and Grafana was restarted. In Kubernetes, verify `/var/lib/grafana/plugins` is not shadowed by an `emptyDir` or PVC. |
| `ORA-28000` / `ORA-28001` on Save & test | The Oracle account is locked or its password has expired. Unlock or reset the account in Oracle. |
| Results truncated with a notice | The query exceeded `Max rows` or the 64 MiB text safeguard. Narrow the time range, aggregate in SQL, or adjust `Max rows` in data source settings. |
| Slow queries with `CLOB` / `BLOB` columns | LOBs are read via locators (one round trip per value). Exclude unused LOB columns or slice them with `DBMS_LOB.SUBSTR(col, 200, 1)`. |
| `FETCH FIRST` syntax error on Oracle 11g | Ensure **Save & test** succeeded so the server version is detected, or write `ROWNUM <= N` in custom SQL. |

---

## Building from Source & Development

### Prerequisites

- **Node.js** (see [`.nvmrc`](.nvmrc))
- **Go** (see [`go.mod`](go.mod))
- [**Mage**](https://magefile.org/)

### Build

```bash
npm ci
npm run build                         # Frontend -> dist/
mage -v build:linux build:linuxARM64  # Backend  -> dist/gpx_crimsongate_linux_{amd64,arm64}
```

Package the resulting `dist/` directory inside a top-level `crimsongate-datasource/` folder to create an installable zip archive.

### Local Development & Testing

- **End-to-end API battery:** with the demo stack running (`docker compose --profile oracle-free up -d`), `GRAFANA_URL=http://127.0.0.1:3000 node scripts/e2e-battery.mjs` sends 33 checks through Grafana's query API (read-only guard, error messages, types, limits, macros, time series, concurrency, resource endpoints) and exits non-zero on failure.
- **Oracle integration tests:** `go test -tags integration -count=1 ./pkg/plugin/` with `CG_IT_REQUIRED=26ai` (or `11g`, `19c`, `21c`) and the matching `CG_IT_<SLOT>_*` variables.
- **Silent network drops:** [`testdata/oracle/soak/blackhole_proxy.py`](testdata/oracle/soak/blackhole_proxy.py) sits between the plugin and Oracle and stops forwarding without closing connections, like an idle timeout on a firewall or NAT (see the [soak README](testdata/oracle/soak/README.md)).


```bash
npm run dev                  # Webpack watch mode
npm run server               # Start Grafana via Docker Compose with dist/ mounted
npm run typecheck            # TypeScript type check
npm run lint                 # ESLint
npm run test:ci              # Jest frontend unit tests
go test -race ./pkg/...      # Go backend unit tests
npm run e2e                  # Playwright E2E suite (@grafana/plugin-e2e)
```

For local multi-version Oracle testing (11g / 19c / 21c / 26ai), TCPS verification, Unified Alerting E2E, upgrade testing, and the soak harness, see [`testdata/oracle/README.md`](testdata/oracle/README.md).

---

## Versioning & Releases

- CrimsonGate follows [Semantic Versioning](https://semver.org/) (`MAJOR.MINOR.PATCH`).
- Stable releases are tagged `vX.Y.Z`; pre-releases use `vX.Y.Z-beta` or `vX.Y.Z-rc.N`.
- Release workflows automatically build multi-arch Linux binaries (`amd64` + `arm64`), package the plugin zip, and attach SHA-256 checksums to GitHub Releases.
- Only `-beta` tags are called beta. No release is signed by Grafana yet (see [Allow the Unsigned Plugin](#3-allow-the-unsigned-plugin)).
- Full release notes are maintained in [CHANGELOG.md](CHANGELOG.md).

## Security

- Always use a dedicated **read-only** Oracle account — CrimsonGate executes whatever SQL a Grafana editor writes.
- Use **TCPS (`tcps`)** with a CA certificate over untrusted networks.
- Error messages displayed in Grafana are sanitized to prevent leaking credentials, hostnames, or DSNs.
- **Known bundled dependency note:** Two upstream frontend advisories (`js-cookie` 2.x and `i18next` 23 via `@grafana/plugin-ui` 0.16.1) remain in the current release to preserve Grafana 10.4–12.x compatibility; see [CHANGELOG.md](CHANGELOG.md) for details.
- Please report security vulnerabilities privately to the repository maintainer rather than opening a public issue.

## License

Licensed under the **Apache License 2.0** — see [LICENSE](LICENSE) and [NOTICE](NOTICE).

Includes a vendored and patched copy of [go-ora](https://github.com/sijms/go-ora) (MIT License); see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) and [`third_party/go-ora/PATCHES.md`](third_party/go-ora/PATCHES.md).

*"Grafana" and "Oracle" are trademarks of their respective owners. CrimsonGate is an independent open-source project and is not affiliated with or endorsed by Grafana Labs or Oracle Corporation.*
