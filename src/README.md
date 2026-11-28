# CrimsonGate — Oracle Database Data Source for Grafana

Query Oracle Database directly from Grafana dashboards, Explore, template variables, and Unified Alerting — powered by a pure-Go backend driver with **no Oracle Instant Client** required.

## Highlights

- **Flexible connectivity**: connect via service name, SID, or full TNS descriptor, with optional TCPS (TLS) using PEM certificates or an Oracle wallet.
- **Visual Query Builder & SQL Editor**: pick schemas, tables, columns, aggregations, filters, grouping, ordering, and row limits (`FETCH FIRST` on Oracle 12c+, `ROWNUM` on 11g), or write raw SQL with schema/table/column/function autocomplete.
- **Full Grafana integration**: Table and Time Series formats, SQL template variables (`__text` / `__value`, multi-value, `$__searchFilter`), annotations, and backend Unified Alerting.
- **Built-in guardrails**: encrypted credential storage (`secureJsonData`), connection pooling, query timeouts, row limits, and sanitized error messages.

## Macros

`$__timeFilter(col)`, `$__timeFrom()`, `$__timeTo()`, `$__timeGroup(col, interval[, fill])`, `$__timeGroupAlias(...)`, `$__unixEpochFilter(col)`, `$__unixEpochFrom()`, `$__unixEpochTo()`, `$__unixEpochGroup(...)`, `$__unixEpochGroupAlias(...)`, `$__unixEpochNanoFilter(col)`, `$__unixEpochNanoFrom()`, `$__unixEpochNanoTo()`, `$__interval`.

## Compatibility

- **Grafana**: 10.4.7 – 13.3.2 (`>= 10.4.7`)
- **Oracle Database**: 11gR2 – 26ai (11g, 12c, 18c, 19c, 21c, 23ai / 26ai)
- **Server platforms**: Linux `amd64` and `arm64`

Use a dedicated read-only Oracle account. Documentation, releases, and issue tracker: <https://github.com/Glhby13/CrimsonGate>
