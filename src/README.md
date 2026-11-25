# CrimsonGate

Grafana data source for Oracle Database, with a backend for alerting, plus a visual query builder and a SQL code editor.

## Features

- Connects with a service name, a SID or a full TNS connect descriptor; supports TCPS with PEM certificates or an Oracle wallet.
- Query builder: schema, table and column pickers, aggregations, filters, group by, order by and row limit. On Oracle 12c+ the limit uses `FETCH FIRST n ROWS ONLY`; on 11g it uses a `ROWNUM` wrapper.
- Code editor with autocomplete for schemas, tables, columns, Oracle functions and Grafana macros.
- Table and time-series formats, template variables (multi-value and include-all), annotations and alerting.

## Macros

`$__timeFilter(col)`, `$__timeFrom()`, `$__timeTo()`, `$__timeGroup(col, '5m'[, fill])`, `$__timeGroupAlias(...)`,
`$__unixEpochFilter(col)`, `$__unixEpochFrom()`, `$__unixEpochTo()`, `$__unixEpochNanoFilter(col)`, `$__unixEpochNanoFrom()`,
`$__unixEpochNanoTo()`, `$__unixEpochGroup(col, '5m')`, `$__unixEpochGroupAlias(...)`.

## Requirements

Grafana 13.0 or later. Use a read-only Oracle account.

Source and issues: https://github.com/Glhby13/CrimsonGate
