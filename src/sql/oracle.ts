import { QueryFormat, SQLExpression, SQLQuery } from '@grafana/plugin-ui';

import { OracleFormat } from '../types';

/** Quote an Oracle identifier: "NAME", doubling embedded double quotes. */
export function quoteIdentifier(name: string): string {
  return `"${name.replace(/"/g, '""')}"`;
}

/** Quote an Oracle string literal: 'value', doubling embedded single quotes. */
export function quoteLiteral(value: string): string {
  return `'${String(value).replace(/'/g, "''")}'`;
}

/** Escape a value for use inside an existing single-quoted literal. */
export function escapeLiteral(value: string): string {
  return String(value).replace(/'/g, "''");
}

/**
 * Quote a column reference coming from the builder. Plain names (as returned by
 * ALL_TAB_COLUMNS) are quoted so case and special characters are preserved; `*`,
 * already-quoted names, expressions, macros and template variables are kept verbatim.
 */
export function quoteColumn(name: string): string {
  const trimmed = name.trim();
  if (trimmed === '' || trimmed === '*' || trimmed.startsWith('"') || trimmed.startsWith('$')) {
    return trimmed;
  }
  if (/[()\s,+\-*/|'.]/.test(trimmed)) {
    return trimmed;
  }
  return quoteIdentifier(trimmed);
}

/** Qualified table reference: "SCHEMA"."TABLE" (schema optional). */
export function qualifiedTable(table: string, schema?: string): string {
  const t = table.startsWith('"') || table.startsWith('$') ? table : quoteIdentifier(table);
  if (!schema) {
    return t;
  }
  const s = schema.startsWith('"') || schema.startsWith('$') ? schema : quoteIdentifier(schema);
  return `${s}.${t}`;
}

/** Convert any stored/editor format (string or plugin-ui numeric enum) to the backend string. */
export function toWireFormat(format: unknown): OracleFormat {
  if (format === 'time_series' || format === QueryFormat.Timeseries) {
    return 'time_series';
  }
  return 'table';
}

/** Convert a stored format to plugin-ui's numeric QueryFormat for the editor. */
export function toEditorFormat(format: unknown): QueryFormat {
  return toWireFormat(format) === 'time_series' ? QueryFormat.Timeseries : QueryFormat.Table;
}

/** Parse the major version from strings like "19.3.0.0.0" or "11.2.0.4". Returns undefined when unknown. */
export function parseMajorVersion(version?: string): number | undefined {
  if (!version) {
    return undefined;
  }
  const m = /^(\d+)/.exec(version.trim());
  return m ? parseInt(m[1], 10) : undefined;
}

function selectClause(sql: SQLExpression): string {
  const cols = (sql.columns ?? [])
    .map((c) => {
      const params = (c.parameters ?? []).map((p) => p.name).filter((n): n is string => !!n);
      if (params.length === 0) {
        return '';
      }
      const args = params.map(quoteColumn).join(', ');
      return c.name ? `${c.name}(${args})` : args;
    })
    .filter((c) => c !== '');
  return cols.length ? cols.join(', ') : '';
}

/**
 * Build Oracle SQL from the visual builder model.
 * Row limiting uses `FETCH FIRST n ROWS ONLY` on Oracle 12c+, otherwise a ROWNUM wrapper
 * (also used when the version is unknown, since it works everywhere).
 */
export function toOracleRawSql(query: Pick<SQLQuery, 'sql' | 'dataset' | 'table'>, majorVersion?: number): string {
  const { sql, dataset, table } = query;
  if (!sql) {
    return '';
  }
  const select = selectClause(sql);
  if (!select) {
    return '';
  }
  let q = `SELECT ${select}`;
  if (table) {
    q += ` FROM ${qualifiedTable(table, dataset)}`;
  }
  if (sql.whereString) {
    q += ` WHERE ${sql.whereString}`;
  }
  const groupBy = (sql.groupBy ?? []).map((g) => g.property.name).filter((n): n is string => !!n);
  if (groupBy.length) {
    q += ` GROUP BY ${groupBy.map(quoteColumn).join(', ')}`;
  }
  if (sql.orderBy?.property.name) {
    q += ` ORDER BY ${quoteColumn(sql.orderBy.property.name)}`;
    if (sql.orderByDirection) {
      q += ` ${sql.orderByDirection}`;
    }
  }
  const limit = sql.limit;
  if (limit !== undefined && limit !== null && limit >= 0) {
    const n = Math.floor(Number(limit));
    if (majorVersion !== undefined && majorVersion >= 12) {
      q += ` FETCH FIRST ${n} ROWS ONLY`;
    } else {
      q = `SELECT * FROM (${q}) WHERE ROWNUM <= ${n}`;
    }
  }
  return q;
}
