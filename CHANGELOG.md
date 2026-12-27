# Changelog

Versions follow Semantic Versioning (`MAJOR.MINOR.PATCH`; pre-releases use `-beta` / `-rc.N`).

## Unreleased

- Release notes of stable versions no longer call the build "beta"; only `-beta` tags do. The plugin itself is unchanged.

## 1.1.5 (2026-12-27)

- **Consistent timeout message:** a query that ran past the query timeout could report "database connection lost" or a cancel code depending on timing; it now always says the query timeout was exceeded. Queries still waiting for a connection when the datasource settings are saved now say so instead of "Oracle operation failed".
- **Fix a datasource that stayed stuck after a network outage on TCPS:** a connection attempt whose TLS handshake got no answer never ended, kept its place in the connection pool, and every later query timed out until Grafana or the plugin was restarted. The whole logon is now bounded by the query timeout.
- **Fix a run of failed queries after a firewall or NAT silently drops idle connections:** each dead pooled connection used up one query's full timeout (four failures in a row with four idle connections). The checkout probe is now limited to 5 seconds and, once one connection stops getting answers, the other connections last used before that are replaced without being probed. A statement already sent on a dead connection still fails once, because it is never replayed.
- **TCPS hint:** the message for a handshake closed by the server now also mentions a missing client certificate (mutual TLS).

## 1.1.4 (2026-12-13)

- **Fix the query builder blanking the panel:** adding a filter row (before choosing its field, operator or value) generated `WHERE 1 = 0`, so the result silently showed "No data". Incomplete rules now add no condition; only an unsupported operator still fails closed.
- **Fix code-editor autocomplete after `SCHEMA.`:** typing a schema name and a dot suggested the login user's tables instead of that schema's. Unquoted names are now matched in upper case, as Oracle does.
- **Fix TLS setup errors hidden behind a generic message:** a missing or unreadable wallet, or an invalid CA / client certificate, showed "Oracle operation failed". The reason is shown again.
- **Clearer wallet + PEM conflict:** PEM certificate settings replace the wallet certificates; when both are set and the handshake fails, the message now says so.
- **Test harness:** TCPS now works on the Oracle 19c test profile (the init script no longer exits the whole init run, and the listener gets a static service registration when dynamic registration does not happen).

## 1.1.3 (2026-12-11)

- **Fix `BINARY_FLOAT` / `BINARY_DOUBLE` `NaN` and `Infinity` turning the whole column into text** (regression since 1.1.0). They stay numeric `float64`; only integers outside the safe range are returned as exact strings.
- **Fix silently wrong dates for epoch-millisecond `time` columns.** A `time` column in `time_series` queries must be seconds; milliseconds overflowed and produced a date in 2262. Out-of-range values now fail with a clear message.
- **Clearer SQL errors.** Common Oracle errors (`ORA-00904`, `ORA-00942`, `ORA-00936`, `ORA-00933`, `ORA-00979`, ...) now show static explanatory text instead of only the error code. Messages still never echo identifiers or SQL from the database.
- **Invalid datasource settings now explain themselves.** Queries, health checks and resource calls on a datasource with an invalid host, port, pool or timeout setting return the reason instead of Grafana's generic "An error occurred within the plugin".
- **TCPS hint.** A TLS connection closed by a plain-text listener now says to check the TCPS port and `tlsMode` instead of "connection lost".
- **Faster multi-query requests.** Independent queries in one request (alert rules, mixed panels) run concurrently, bounded by the connection pool, instead of one after another.
- **Security:** built with Go 1.27.5 and `golang.org/x/net` 0.64.0, fixing the `govulncheck` findings GO-2026-7037, 7038, 7039, 7049, 7051 and 7052.
- **Tests and docs:** the Oracle integration suite now matches the 1.1.0+ big-number behaviour and passes on Oracle 11g XE, 21c XE and 26ai Free; new `scripts/e2e-battery.mjs` runs 33 end-to-end checks against a running Grafana + Oracle stack; README precision note corrected.

## 1.1.2 (2026-12-11)

- **Fix dashboards with several SQL variables on Grafana 13:** variable and metadata queries shared one request id, so Grafana cancelled all but the last variable query when variables loaded in parallel. The unresolved variables then expanded to `IN ()` and panels failed with `ORA-00936`. Each request now has its own id.
- **Fix bare `$__searchFilter`:** `LIKE $__searchFilter` (without quotes, as in Grafana's own SQL data sources) reached Oracle as `LIKE %` (`ORA-00936` / `ORA-01013`). A token outside a string literal is now replaced by a quoted, escaped literal; the quoted form `'$__searchFilter'` keeps working.
- **Docs:** README now includes real screenshots (also listed in `plugin.json`) and a Why/FAQ section.

## 1.1.1 (2026-12-03)

- **Fix repeating decimals & ratios staying numeric:** only integers outside IEEE-754 `float64` safe range (`|n| > 2^53 - 1`) are promoted to exact strings. Fractional decimals and repeating ratios (such as `1/3`, `100*2/3`, or unrounded `AVG(...)`) always remain `float64` so ratio panels and `time_series` queries work reliably.
- **Read-only SQL guard hardening:** also reject `SELECT ... FOR UPDATE` row-locking clauses outside comments and string literals.
- **UI clarity:** document in the `naiveTimeZone` field description that it applies to timezone-naive result columns and does not shift `$__timeFilter` predicates.

## 1.1.0 (2026-12-03)

- **Big-number precision preservation:** numeric columns containing values outside IEEE-754 `float64` / JavaScript safe integer precision (`|n| > 2^53 - 1` or high-precision decimals) are automatically promoted to exact decimal strings instead of silently losing digits, while standard metrics stay native `float64`/`int64`.
- **Read-only SQL guard (enabled by default):** rejects non-`SELECT`/`WITH` statements (`INSERT`, `UPDATE`, `DELETE`, `MERGE`, DDL, PL/SQL blocks) and multi-statement batches at the plugin layer before sending queries to Oracle (`readOnly` setting, default `true`).
- **Naive `DATE`/`TIMESTAMP` time zone interpretation:** new `naiveTimeZone` datasource setting (IANA name or fixed offset such as `Asia/Jakarta` / `+07:00`) reinterprets timezone-naive Oracle `DATE` and `TIMESTAMP` values without altering `TIMESTAMP WITH TIME ZONE` columns.
- **Migration & compatibility options (opt-in per datasource):**
  - `outputMode`: `"typed"` (default) or `"string"` (formats all columns as text and `NULL` as `"(null)"`).
  - `frameNameMode`: `"refId"` (default) or `"response"` (fixed DataFrame name for downstream `joinByField` transforms).
  - `compatTimeRangeMacro`: expands bare `$__from` / `$__to` tokens into Oracle `TIMESTAMP` expressions when enabled.
  - Fallback query payload support (`o_sql` / `o_parsed`) when `rawSql` is empty in both backend execution and the query editor.

## 1.0.0 (2026-11-29)

First stable release of CrimsonGate (`crimsongate-datasource`), Oracle Database data source plugin for Grafana **10.4.7 – 13.3.2** and Oracle Database **11gR2 – 26ai**.

- **Stability & accelerated soak validation (11 hours, commit `f3b2a86`)**:
  - Executed **785,686 queries** (~24 q/s across all 24 soak dashboard panels via `/api/ds/query`, bounded concurrency 8) with **0 clean errors**, **0 panics**, and **unchanged plugin PID** across all 649 samples.
  - Plugin RSS plateaued at **19.48–21.29 MB** (start 28.55 MB, post-warmup slope **+0.041 MB/h**, well under 1.0 MB/h); Grafana goroutines returned to baseline (**908 -> 903**); p95 latency remained flat from Hour 0 (**18.36 ms**) to Hour 10 (**18.18 ms**, ratio **0.99x**).
  - Survived **17/17 completed rotating faults** (`4x ALTER SYSTEM KILL SESSION`, `4x oracle-free container restart`, `3x 30-minute idle windows`, `3x >128 KiB CLOB/LOB queries`, `3x concurrent slow-query cancellations`) with max recovery **1.52s** (<= 60s), and delivered **44 Unified Alerting webhook notifications**.
- **Accelerated soak harness (`testdata/oracle/soak/`)**: added headless load generator & fault injector (`soak-runner.py`), trend & verdict analyzer (`analyze-soak.py`), plugin PID/panic tracking in `sample-soak.sh`, and calibrated soak alert threshold (`alerting.yml`).
- **Signing**: `v1.0.0` is published unsigned and requires `allow_loading_unsigned_plugins = crimsongate-datasource` (`GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=crimsongate-datasource`).
- **Full verification summary**: CI E2E green across Grafana `10.4.7`, `10.4.19`, `11.6.16`, `12.4.16`, `13.0.14`, `13.3.2`; live integration matrix passed on Oracle `11g XE`, `19c EE`, `21c XE`, and `26ai Free` (including TCPS, NLS, large LOBs, and resilience); Unified Alerting E2E, `v0.2.3-beta` in-place upgrade, and install-from-README checks passed.

## 0.6.0-beta (2026-11-28)

- Fix: empty long-format `time_series` queries (0 rows with a label column) now return an empty frame ("No data") instead of HTTP 400 from `LongToWideWithLimit`.
- Macros: support balanced nested parentheses inside `$__timeFilter` / `$__unixEpochFilter` / `$__timeGroup` column expressions (e.g. `TRUNC(created_at)`, `COALESCE(ts1, ts2)`) while keeping comment/semicolon/nested-macro rejection, and handle multibyte UTF-8 delimiters in Oracle `q'...'` quoting cleanly.
- Connection pool: add a 5-second idle threshold to proactive checkout pings so fresh checkouts after recent server round-trips skip redundant round-trips while idle connections are still probed before dispatch.
- Query builder: normalize string/numeric boolean values (`'false'`/`'0'` no longer truthy) across Oracle <23 (`1`/`0`) and 23ai+ (`TRUE`/`FALSE`), and emit NLS-independent ANSI `DATE '...'` / `TIMESTAMP '...'` literals for validated date/datetime filter values (with strict calendar and Oracle `-12:00..+14:00` timezone bounds, falling back to escaped string literals on invalid input).
- Release-readiness verification & harnesses:
  - Unified Alerting E2E verifier (`testdata/oracle/alerting/verify-alerting.sh`): Firing -> Resolve, NoData, and Error states + webhook delivery verified on Grafana 10.4.7 and 13.3.2.
  - In-place upgrade verifier (`testdata/oracle/upgrade/verify-upgrade.sh`): verified upgrading from `v0.2.3-beta` to `dist/` without re-saving datasource or dashboard.
  - Provisioned demo dashboard (`testdata/oracle/dashboards/crimsongate-demo.json`): time series, table, stat panels, and SQL template variables (`__text`/`__value`, `$__searchFilter`).
  - 72-hour soak test harness (`testdata/oracle/soak/`): Compose overlay, 24-panel 10s-refresh dashboard, alerting rule, and telemetry sampler (`sample-soak.sh`); short smoke run verified.
  - Install-from-README verifier (`testdata/oracle/install-check/verify-install-readme.sh`): Grafana CLI, manual unzip, Docker bind-mount, and offline bundled image verified on Grafana 10.4.7 and 13.3.2; README compatibility and offline instructions updated.

## 0.5.0-beta (2026-11-28)

- Connection resilience: broken or stale pooled connections (DB restart, reset, `ORA-03113/03114/03135`) are discarded and replaced without restarting Grafana; a paused or black-holed peer no longer hangs a query past its timeout; `ConnMaxIdleTime` is capped at 5 minutes.
- Clearer, sanitized errors for locked (`ORA-28000`) or expired (`ORA-28001`) accounts, wrong credentials, timeouts, refused or lost connections and DNS failures; no DSN, password or host details are shown. Save & test no longer retries the version query after an auth or network failure.
- Macro hardening: macro column arguments reject comments, statement separators, NUL, nested macros and alternative quoting; unterminated quotes and sub-nanosecond intervals are rejected. Native Go fuzz tests cover macro expansion and arguments.
- Query builder: number filter values are written unquoted only when they are plain decimals; exponent, hex, `Infinity`, `NaN` and empty values are sent as quoted strings (never raw `NaN`), and large integers are no longer rounded.
- Query builder: `%`, `_` and `\` in LIKE / NOT LIKE / starts with / ends with values match literally (`ESCAPE '\'`); text that looks like a bind (`:name`, `:1`, `&var`) stays inside an escaped string literal.
- Query builder: boolean filters use `1`/`0` on Oracle versions before 23ai (which have no SQL `TRUE`/`FALSE`).
- Security: npm overrides pin patched `lodash`, `immutable` 4.x, `moment` and `prismjs` (production audit 23 -> 19). Known remaining bundled advisories: `js-cookie` 2.x (via react-use) and `i18next` 23 (via @grafana/plugin-ui 0.16.1); their fixes require Grafana 13-only packages. `govulncheck`: no vulnerabilities.
- Tests: live Oracle resilience suite (wrong password, DB restart recovery, pause during query, pool exhaustion, locked/expired accounts).

## 0.4.0-beta (2026-11-27)

- Memory limits: one query result keeps at most 64 MiB of text (truncated with a notice), and a fetch batch holding more than 128 MiB of LOB content fails with a clear error.
- Fix: `$__timeGroup` fill modes (`NULL`, `previous`, value) now add missing buckets after long-to-wide conversion.
- Fix: empty `CLOB`/`BLOB` values are returned as empty instead of `NULL` (LOB columns now use locator-based fetch).
- Note: on Oracle 23ai/26ai, SQL `BOOLEAN` is returned as numeric `1`/`0`/`NULL`, because the server converts it for the driver's protocol level.
- Build frontend against Grafana 10.4.7 and plugin-ui 0.16.1; preserve Oracle variable quote escaping. Expanded Grafana compatibility validation is in progress.
- Add serial local Oracle 11g/19c/21c/26ai profiles, portable seed fixtures, and a required-target live Go integration suite (`mage integration`).
- Add test-only TCPS wallet generation with private stdin transport; Oracle mounts exclude host CA/client private keys and require a prebuilt auto-login wallet.

- E2E tests rewritten for CrimsonGate's config and query editors (connection fields, connection-type switching, Save & test validation error, builder/code modes); they no longer need an Oracle database, so they run in CI against every Grafana version in the matrix.
- go-ora: `getStrConv` returns an error instead of a nil converter; the vendored upstream `TestEncodeValue` is deterministic (fixed time zone) and its stale TIMESTAMP expectations are skipped.
- Repository hygiene: standardized source headers and excluded local tooling files from version control.

## 0.2.3-beta (2026-11-26)

- Fix: picking a column and an aggregation (e.g. COUNT) after selecting a table crashed the editor (`Cannot read properties of undefined (reading 'map')`). The default builder SQL now matches plugin-ui's shape (one empty column and one empty group-by), and queries saved by 0.2.2-beta are repaired when opened.

- Repository is now data source only: the custom Grafana image tooling (`Dockerfile`, `scripts/build-grafana-custom.sh`, catalog plugin bundling) moved to a separate repository.
- README rewritten for installing CrimsonGate in any Grafana (CLI, manual, Docker, Kubernetes/offline), Oracle read-only user, configuration, provisioning and macros.
- Release workflow publishes `-beta` tags as GitHub pre-releases.
- Development provisioning example uses real CrimsonGate settings.

## 0.2.2-beta (2026-11-26)

- Visual builder: picking a table now immediately builds `SELECT * ... FETCH FIRST 50 ROWS ONLY` (ROWNUM on 11g), like Grafana's core SQL data sources. plugin-ui clears the SQL on table change and only rebuilt it after a column edit, so 0.2.1 still showed "No data".
- `LICENSE` copyright filled in; `NOTICE` added (go-ora MIT, trademark disclaimer).

## 0.2.1-beta (2026-11-26)

- Visual builder: a picked table with no column yet now queries `SELECT *` instead of sending empty SQL (which silently showed "No data"). Image `0.2.1`.
- Plugin version set to `0.2.1-beta` (was the placeholder `1.0.0`).

## 0.2.0-beta (2026-11-26)

- Image build v2 (grafana-custom `0.2.0`): `build-grafana-custom.sh [mode] <grafana-version> [plugin[@version] ...]` bundles official catalog plugins for offline servers (`scripts/resolve-plugins.py`: compatibility check against `grafanaDependency`, SHA-256 verification, `plugins.lock`; default list `plugins/default.txt`). Fix `push`: no more nested OCI index (`crane push` without `--index`) and platform entries must be plain image manifests.

## 0.1.1-beta (2026-11-26)

- Visual builder: the Schema dropdown lists every schema the read-only user can access (it showed only the login user's schema).

## 0.1.0-beta (2026-11-26)

- Initial release of the CrimsonGate Oracle Database datasource plugin (`crimsongate-datasource`) for Grafana 13.3+.
- Add multi-arch (`linux/amd64`, `linux/arm64`) custom Grafana `13.3.2` image build (`Dockerfile`, `.dockerignore`, and `scripts/build-grafana-custom.sh`) bundling `crimsongate-datasource` under `/usr/share/grafana/data/plugins-bundled`.
- Vendored go-ora with bounded CLR/LOB reads and bad-connection handling on malformed wire data; numeric query-format fallback, Oracle identifier quoting and fail-closed visual-builder WHERE.
