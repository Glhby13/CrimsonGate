import { QueryFormat, SQLExpression, SQLQuery } from '@grafana/plugin-ui';

import { OracleFormat } from '../types';

const PLAIN_UPPER_IDENT = /^[A-Z][A-Z0-9_$#]*$/;
const QUOTED_IDENT = /^"(?:[^"]|"")*"$/;
/**
 * Strict decimal literal accepted unquoted in builder WHERE values: optional sign, digits,
 * optional fraction. Exponents (`1e5`), hex (`0x10`), `Infinity`, `NaN` and anything else are
 * emitted as quoted string literals (Oracle then converts or raises ORA-01722); never raw.
 * Surrounding whitespace is trimmed before the check (` 1 ` -> `1`).
 */
const SAFE_NUMBER_LITERAL = /^[+-]?(?:\d+(?:\.\d*)?|\.\d+)$/;

/** Escape character used for builder-generated LIKE patterns (`ESCAPE '\'`). */
const LIKE_ESCAPE_CHAR = '\\';

/** Escape LIKE wildcards (`%`, `_`) and the escape character itself in a user value. */
export function escapeLikePattern(value: string): string {
  return String(value).replace(/[\\%_]/g, (ch) => LIKE_ESCAPE_CHAR + ch);
}

/** Strict decimal literal text for a builder number value, or undefined when it must be quoted. */
export function toStrictNumberLiteral(val: unknown): string | undefined {
  let text: string;
  if (typeof val === 'number') {
    if (!Number.isFinite(val)) {
      return undefined;
    }
    text = Object.is(val, -0) ? '0' : String(val);
  } else if (typeof val === 'string') {
    text = val.trim();
  } else {
    return undefined;
  }
  if (!SAFE_NUMBER_LITERAL.test(text)) {
    return undefined;
  }
  // Keep the user's digits verbatim (no Number() round-trip: avoids precision loss on large values).
  return text.startsWith('+') ? text.slice(1) : text;
}

const SQL_WHERE_KEYWORDS = new Set([
  'ALL',
  'AND',
  'ANY',
  'AS',
  'BETWEEN',
  'CASE',
  'CAST',
  'CURRENT_DATE',
  'CURRENT_TIMESTAMP',
  'DATE',
  'ELSE',
  'END',
  'ESCAPE',
  'EXISTS',
  'FALSE',
  'FROM',
  'IN',
  'INTERVAL',
  'IS',
  'LIKE',
  'LOCAL',
  'NOT',
  'NULL',
  'OR',
  'ROWNUM',
  'SOME',
  'SYSDATE',
  'SYSTIMESTAMP',
  'THEN',
  'TIME',
  'TIMESTAMP',
  'TRUE',
  'WHEN',
  'WITH',
  'ZONE',
]);

/** Quote an Oracle identifier: "NAME", doubling embedded double quotes. */
export function quoteIdentifier(name: string): string {
  return `"${name.replace(/"/g, '""')}"`;
}

/**
 * Quote an Oracle identifier when it is mixed-case or contains special characters.
 * Plain upper-case identifiers (`[A-Z][A-Z0-9_$#]*`) and already-quoted identifiers stay as-is.
 */
export function quoteIdentifierIfNeeded(name: string): string {
  if (name === '' || QUOTED_IDENT.test(name) || PLAIN_UPPER_IDENT.test(name)) {
    return name;
  }
  return quoteIdentifier(name);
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
  if (trimmed === '' || trimmed === '*' || QUOTED_IDENT.test(trimmed) || trimmed.startsWith('$')) {
    return trimmed;
  }
  if (/[()\s,+\-*/|'.]/.test(trimmed)) {
    return trimmed;
  }
  return quoteIdentifier(trimmed);
}

/** Qualified table reference: "SCHEMA"."TABLE" (schema optional). */
export function qualifiedTable(table: string, schema?: string): string {
  const t = QUOTED_IDENT.test(table) || table.startsWith('$') ? table : quoteIdentifier(table);
  if (!schema) {
    return t;
  }
  const s = QUOTED_IDENT.test(schema) || schema.startsWith('$') ? schema : quoteIdentifier(schema);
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

interface WhereNode {
  type?: string;
  properties?: {
    conjunction?: string;
    not?: boolean;
    field?: string;
    operator?: string;
    value?: unknown[];
    valueSrc?: Array<string | null | undefined>;
    valueType?: Array<string | null | undefined>;
  };
  children1?: Record<string, WhereNode> | WhereNode[];
}

const ISO_DATE_RE = /^(\d{4})-(\d{2})-(\d{2})$/;
const ISO_DATETIME_RE = /^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d{1,9}))?)?(Z|[+-]\d{2}:\d{2})?$/i;

function isValidCalendarDate(year: number, month: number, day: number): boolean {
  if (!Number.isInteger(year) || year < 1 || year > 9999) {
    return false;
  }
  if (month < 1 || month > 12 || day < 1) {
    return false;
  }
  const isLeap = (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0;
  const maxDays = [31, isLeap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][month - 1];
  return day <= maxDays;
}

function isValidTimeParts(hour: number, minute: number, second: number): boolean {
  return hour >= 0 && hour <= 23 && minute >= 0 && minute <= 59 && second >= 0 && second <= 59;
}

function isValidOracleTzOffset(sign: string, hours: number, minutes: number): boolean {
  if (minutes < 0 || minutes > 59 || hours < 0) {
    return false;
  }
  // Oracle TIMESTAMP WITH TIME ZONE offset bounds: -12:00 through +14:00.
  if (sign === '-') {
    return hours < 12 || (hours === 12 && minutes === 0);
  }
  return hours < 14 || (hours === 14 && minutes === 0);
}

/**
 * Format an NLS-independent Oracle ANSI DATE / TIMESTAMP literal for builder date/datetime values.
 * Returns undefined when the input is not a strict ISO date/datetime so callers fall back to a
 * safely escaped string literal (never raw SQL).
 */
export function toOracleDateTimeLiteral(val: unknown, kind: 'date' | 'datetime'): string | undefined {
  let text: string;
  if (val instanceof Date) {
    if (Number.isNaN(val.getTime())) {
      return undefined;
    }
    const y = val.getUTCFullYear();
    if (y < 1 || y > 9999) {
      return undefined;
    }
    const pad2 = (n: number) => String(n).padStart(2, '0');
    const pad4 = (n: number) => String(n).padStart(4, '0');
    const datePart = `${pad4(y)}-${pad2(val.getUTCMonth() + 1)}-${pad2(val.getUTCDate())}`;
    if (kind === 'date') {
      text = datePart;
    } else {
      const ms = val.getUTCMilliseconds();
      const frac = ms === 0 ? '' : `.${String(ms).padStart(3, '0')}`;
      text = `${datePart}T${pad2(val.getUTCHours())}:${pad2(val.getUTCMinutes())}:${pad2(val.getUTCSeconds())}${frac}Z`;
    }
  } else if (typeof val === 'string') {
    text = val.trim();
  } else {
    return undefined;
  }

  const dateMatch = ISO_DATE_RE.exec(text);
  if (dateMatch) {
    const [, y, mo, d] = dateMatch;
    if (!isValidCalendarDate(Number(y), Number(mo), Number(d))) {
      return undefined;
    }
    return `DATE '${y}-${mo}-${d}'`;
  }

  if (kind === 'date') {
    return undefined;
  }

  const dtMatch = ISO_DATETIME_RE.exec(text);
  if (!dtMatch) {
    return undefined;
  }
  const [, y, mo, d, hh, mm, ss = '00', frac, tz] = dtMatch;
  if (
    !isValidCalendarDate(Number(y), Number(mo), Number(d)) ||
    !isValidTimeParts(Number(hh), Number(mm), Number(ss))
  ) {
    return undefined;
  }
  let tzSuffix = '';
  if (tz) {
    if (tz.toUpperCase() === 'Z') {
      tzSuffix = ' +00:00';
    } else {
      const sign = tz[0];
      const tzH = Number(tz.slice(1, 3));
      const tzM = Number(tz.slice(4, 6));
      if (!isValidOracleTzOffset(sign, tzH, tzM)) {
        return undefined;
      }
      tzSuffix = ` ${tz}`;
    }
  }
  const fracSuffix = frac ? `.${frac}` : '';
  return `TIMESTAMP '${y}-${mo}-${d} ${hh}:${mm}:${ss}${fracSuffix}${tzSuffix}'`;
}

/** Pre-23ai Oracle has no SQL BOOLEAN literals: emit 1/0 there; TRUE/FALSE when 23+ or version unknown. */
function booleanLiteral(val: unknown, majorVersion?: number): string {
  let normalized: boolean | undefined;
  if (typeof val === 'boolean') {
    normalized = val;
  } else if (typeof val === 'number') {
    if (val === 1) {
      normalized = true;
    } else if (val === 0) {
      normalized = false;
    }
  } else if (typeof val === 'string') {
    const s = val.trim().toLowerCase();
    if (s === 'true' || s === '1') {
      normalized = true;
    } else if (s === 'false' || s === '0') {
      normalized = false;
    }
  }
  if (normalized === undefined) {
    return quoteLiteral(String(val));
  }
  if (majorVersion !== undefined && majorVersion < 23) {
    return normalized ? '1' : '0';
  }
  return normalized ? 'TRUE' : 'FALSE';
}

function formatWhereValue(
  val: unknown,
  valueType?: string | null,
  valueSrc?: string | null,
  majorVersion?: number
): string | undefined {
  if (val === undefined || val === null) {
    return undefined;
  }
  if (valueSrc === 'field') {
    const col = String(val).trim();
    return col ? quoteIdentifierIfNeeded(col) : undefined;
  }
  if (valueType === 'number') {
    const literal = toStrictNumberLiteral(val);
    return literal !== undefined ? literal : quoteLiteral(String(val));
  }
  if (valueType === 'boolean') {
    return booleanLiteral(val, majorVersion);
  }
  if (valueType === 'date' || valueType === 'datetime') {
    const literal = toOracleDateTimeLiteral(val, valueType);
    return literal !== undefined ? literal : quoteLiteral(String(val));
  }
  return quoteLiteral(String(val));
}

function formatWhereRule(
  props: NonNullable<WhereNode['properties']>,
  majorVersion?: number
): { sql?: string; supported: boolean } {
  const rawField = props.field;
  const op = props.operator;
  if (!rawField || !op) {
    return { supported: true };
  }
  const field = quoteIdentifierIfNeeded(rawField);
  const values = props.value ?? [];
  const valueSrcs = props.valueSrc ?? [];
  const valueTypes = props.valueType ?? [];

  switch (op) {
    case 'is_null':
    case 'is_empty':
      return { sql: `${field} IS NULL`, supported: true };
    case 'is_not_null':
    case 'is_not_empty':
      return { sql: `${field} IS NOT NULL`, supported: true };
    case 'equal':
    case 'select_equals':
    case 'not_equal':
    case 'select_not_equals':
    case 'less':
    case 'less_or_equal':
    case 'greater':
    case 'greater_or_equal': {
      const sqlOp: Record<string, string> = {
        equal: '=',
        select_equals: '=',
        not_equal: '<>',
        select_not_equals: '<>',
        less: '<',
        less_or_equal: '<=',
        greater: '>',
        greater_or_equal: '>=',
      };
      const rhs = formatWhereValue(values[0], valueTypes[0], valueSrcs[0], majorVersion);
      if (rhs === undefined) {
        return { supported: true };
      }
      return { sql: `${field} ${sqlOp[op]} ${rhs}`, supported: true };
    }
    case 'like':
    case 'not_like':
    case 'starts_with':
    case 'ends_with': {
      if (values[0] === undefined || values[0] === null) {
        return { supported: true };
      }
      const raw = escapeLikePattern(String(values[0]));
      const pattern = op === 'starts_with' ? `${raw}%` : op === 'ends_with' ? `%${raw}` : `%${raw}%`;
      const keyword = op === 'not_like' ? 'NOT LIKE' : 'LIKE';
      return {
        sql: `${field} ${keyword} ${quoteLiteral(pattern)} ESCAPE ${quoteLiteral(LIKE_ESCAPE_CHAR)}`,
        supported: true,
      };
    }
    case 'between':
    case 'not_between': {
      const lo = formatWhereValue(values[0], valueTypes[0], valueSrcs[0], majorVersion);
      const hi = formatWhereValue(values[1], valueTypes[1], valueSrcs[1], majorVersion);
      if (lo === undefined || hi === undefined) {
        return { supported: true };
      }
      const keyword = op === 'not_between' ? 'NOT BETWEEN' : 'BETWEEN';
      return { sql: `${field} ${keyword} ${lo} AND ${hi}`, supported: true };
    }
    case 'select_any_in':
    case 'select_not_any_in': {
      const raw = values[0];
      if (raw === undefined || raw === null) {
        return { supported: true };
      }
      const items = Array.isArray(raw) ? raw : typeof raw === 'string' ? raw.split(',') : [raw];
      const formatted = items
        .map((item) => formatWhereValue(item, valueTypes[0], valueSrcs[0], majorVersion))
        .filter((v): v is string => v !== undefined);
      if (formatted.length === 0) {
        return { supported: true };
      }
      const keyword = op === 'select_not_any_in' ? 'NOT IN' : 'IN';
      return { sql: `${field} ${keyword} (${formatted.join(', ')})`, supported: true };
    }
    default:
      return { supported: false };
  }
}

function formatWhereNode(node: WhereNode | undefined, majorVersion?: number): { sql?: string; supported: boolean } {
  if (!node || typeof node !== 'object') {
    return { supported: true };
  }
  if (node.type === 'rule') {
    return node.properties ? formatWhereRule(node.properties, majorVersion) : { supported: true };
  }
  if (node.type === 'group' || node.type === 'rule_group') {
    const rawChildren = node.children1;
    const children = Array.isArray(rawChildren)
      ? rawChildren
      : rawChildren && typeof rawChildren === 'object'
        ? Object.values(rawChildren)
        : [];
    const parts: string[] = [];
    for (const child of children) {
      const res = formatWhereNode(child, majorVersion);
      if (!res.supported) {
        return { supported: false };
      }
      if (res.sql) {
        parts.push(res.sql);
      }
    }
    if (parts.length === 0) {
      return { supported: true };
    }
    const conj = node.properties?.conjunction?.toUpperCase() === 'OR' ? 'OR' : 'AND';
    let expr = parts.length > 1 ? `(${parts.join(` ${conj} `)})` : parts[0];
    if (node.properties?.not) {
      expr = parts.length > 1 ? `NOT ${expr}` : `NOT (${expr})`;
    }
    return { sql: expr, supported: true };
  }
  return { supported: false };
}

/**
 * Format a react-awesome-query-builder JsonTree into Oracle SQL with proper
 * double-quoted identifiers (for mixed-case/special-char columns) and Oracle single-quote escaping.
 */
export function formatWhereJsonTree(tree: unknown, majorVersion?: number): string | undefined {
  if (!tree || typeof tree !== 'object') {
    return undefined;
  }
  const res = formatWhereNode(tree as WhereNode, majorVersion);
  if (!res.supported || !res.sql) {
    return undefined;
  }
  // Strip redundant outermost parentheses when there is no leading NOT.
  if (res.sql.startsWith('(') && res.sql.endsWith(')')) {
    let depth = 0;
    let wrapsWhole = true;
    for (let i = 0; i < res.sql.length; i++) {
      const ch = res.sql[i];
      if (ch === "'" || ch === '"') {
        i++;
        while (i < res.sql.length) {
          if (res.sql[i] === ch) {
            if (res.sql[i + 1] === ch) {
              i += 2;
              continue;
            }
            break;
          }
          i++;
        }
        continue;
      }
      if (ch === '(') {
        depth++;
      } else if (ch === ')') {
        depth--;
        if (depth === 0 && i < res.sql.length - 1) {
          wrapsWhole = false;
          break;
        }
      }
    }
    if (wrapsWhole) {
      return res.sql.slice(1, -1);
    }
  }
  return res.sql;
}

/**
 * Double-quote unquoted mixed-case or underscore-leading column identifiers in a raw WHERE string,
 * while preserving plain upper-case identifiers, SQL keywords, function calls, literals, comments,
 * already-quoted identifiers, macros and Grafana template variables.
 */
export function quoteWhereStringIdentifiers(where: string): string {
  let out = '';
  let i = 0;
  while (i < where.length) {
    const ch = where[i];
    // Oracle q-quoted string literal: q'[...]'
    if (i + 2 < where.length && (ch === 'q' || ch === 'Q') && where[i + 1] === "'") {
      const delim = where[i + 2];
      const closeMap: Record<string, string> = { '[': ']', '{': '}', '(': ')', '<': '>' };
      const endDelim = `${closeMap[delim] ?? delim}'`;
      const endIdx = where.indexOf(endDelim, i + 3);
      if (endIdx >= 0) {
        out += where.slice(i, endIdx + 2);
        i = endIdx + 2;
        continue;
      }
    }
    // Single-quoted literal or double-quoted identifier
    if (ch === "'" || ch === '"') {
      const start = i;
      i++;
      while (i < where.length) {
        if (where[i] === ch) {
          i++;
          if (where[i] === ch) {
            i++;
            continue;
          }
          break;
        }
        i++;
      }
      out += where.slice(start, i);
      continue;
    }
    // Line comment
    if (ch === '-' && where[i + 1] === '-') {
      const nl = where.indexOf('\n', i);
      if (nl < 0) {
        out += where.slice(i);
        break;
      }
      out += where.slice(i, nl + 1);
      i = nl + 1;
      continue;
    }
    // Block comment
    if (ch === '/' && where[i + 1] === '*') {
      const end = where.indexOf('*/', i + 2);
      if (end < 0) {
        out += where.slice(i);
        break;
      }
      out += where.slice(i, end + 2);
      i = end + 2;
      continue;
    }
    // Grafana macro ($__...) or variable ($var / ${var})
    if (ch === '$') {
      const start = i;
      i++;
      if (where[i] === '{') {
        const close = where.indexOf('}', i + 1);
        i = close >= 0 ? close + 1 : where.length;
      } else {
        while (i < where.length && /[A-Za-z0-9_]/.test(where[i])) {
          i++;
        }
      }
      out += where.slice(start, i);
      continue;
    }
    // Identifier token
    if (/[A-Za-z_]/.test(ch)) {
      const start = i;
      i++;
      while (i < where.length && /[A-Za-z0-9_$#]/.test(where[i])) {
        i++;
      }
      const token = where.slice(start, i);
      let lookahead = i;
      while (lookahead < where.length && /\s/.test(where[lookahead])) {
        lookahead++;
      }
      const isFunctionCall = where[lookahead] === '(';
      if (isFunctionCall || SQL_WHERE_KEYWORDS.has(token.toUpperCase()) || PLAIN_UPPER_IDENT.test(token)) {
        out += token;
      } else {
        out += quoteIdentifier(token);
      }
      continue;
    }
    out += ch;
    i++;
  }
  return out;
}

/** True when a RAQB JsonTree contains at least one rule node. */
export function whereTreeHasRules(node: unknown): boolean {
  if (!node || typeof node !== 'object') {
    return false;
  }
  const n = node as WhereNode;
  if (n.type === 'rule') {
    return true;
  }
  const children = n.children1 ? Object.values(n.children1) : [];
  return children.some((c) => whereTreeHasRules(c));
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
  // With a table but no column picked yet, select every column (like typing `SELECT *`)
  // instead of producing empty SQL, which silently shows "No data".
  const select = selectClause(sql) || (table ? '*' : '');
  if (!select) {
    return '';
  }
  let q = `SELECT ${select}`;
  if (table) {
    q += ` FROM ${qualifiedTable(table, dataset)}`;
  }
  let whereClause: string | undefined;
  if (sql.whereJsonTree && typeof sql.whereJsonTree === 'object') {
    // Never fall back to RAQB's whereString when a tree exists: it uses MySQL-style \' escaping,
    // which Oracle does not honour (SQL injection). Fail closed on unsupported operators.
    whereClause = formatWhereJsonTree(sql.whereJsonTree, majorVersion);
    if (whereClause === undefined && whereTreeHasRules(sql.whereJsonTree)) {
      whereClause = '1 = 0 /* unsupported filter operator */';
    }
  } else if (sql.whereString) {
    // Legacy saved queries without a tree only. UNSAFE for untrusted values (MySQL escaping);
    // kept for backward compatibility of previously saved dashboards.
    whereClause = quoteWhereStringIdentifiers(sql.whereString);
  }
  if (whereClause) {
    q += ` WHERE ${whereClause}`;
  }
  const groupBy = (sql.groupBy ?? []).map((g) => g.property.name).filter((n): n is string => !!n);
  if (groupBy.length) {
    q += ` GROUP BY ${groupBy.map(quoteColumn).join(', ')}`;
  }
  if (sql.orderBy?.property.name) {
    q += ` ORDER BY ${quoteColumn(sql.orderBy.property.name)}`;
    const dir = sql.orderByDirection?.toUpperCase();
    if (dir === 'ASC' || dir === 'DESC') {
      q += ` ${dir}`;
    }
  }
  const limit = sql.limit;
  if (limit !== undefined && limit !== null) {
    const n = Math.floor(Number(limit));
    if (Number.isFinite(n) && n >= 0) {
      if (majorVersion !== undefined && majorVersion >= 12) {
        q += ` FETCH FIRST ${n} ROWS ONLY`;
      } else {
        q = `SELECT * FROM (${q}) WHERE ROWNUM <= ${n}`;
      }
    }
  }
  return q;
}

/** Row limit plugin-ui's visual builder applies to a fresh query (same as Grafana's core SQL data sources). */
export const DEFAULT_BUILDER_LIMIT = 50;

/**
 * Same shape as plugin-ui's applyQueryDefaults(): one empty function column and one empty group-by.
 * The builder's rows (SelectRow / GroupByRow) call `.map` on these arrays, so they must exist;
 * an empty `{ columns: [] }` crashed the editor as soon as an aggregation was picked.
 */
export function defaultBuilderSql(): SQLExpression {
  return {
    columns: [{ type: 'function', parameters: [] }],
    groupBy: [{ type: 'groupBy', property: { type: 'string' } }],
    limit: DEFAULT_BUILDER_LIMIT,
  } as unknown as SQLExpression;
}

/**
 * plugin-ui resets `sql` and `rawSql` when the table changes and only regenerates SQL after a column
 * edit, so a freshly picked table would run nothing ("No data"). Fill in `SELECT * ... <limit 50>`
 * for builder queries that have a table but no SQL yet; code-mode and already-built queries are untouched.
 */
export function ensureBuilderRawSql<T extends SQLQuery>(query: T, majorVersion?: number): T {
  if (query.editorMode === 'code' || !query.table || query.rawSql?.trim()) {
    return query;
  }
  const sql: SQLExpression = query.sql ?? defaultBuilderSql();
  const rawSql = toOracleRawSql({ sql, dataset: query.dataset, table: query.table }, majorVersion);
  return rawSql ? { ...query, sql, rawSql } : query;
}

/** Fill missing builder arrays (e.g. queries saved by 0.2.2-beta with `{ columns: [] }`) so the editor cannot crash. */
export function normalizeBuilderSql<T extends SQLQuery>(query: T): T {
  const sql = query.sql;
  if (!sql) {
    return query;
  }
  const d = defaultBuilderSql();
  const columns = Array.isArray(sql.columns) && sql.columns.length > 0 ? sql.columns : d.columns;
  const groupBy = Array.isArray(sql.groupBy) && sql.groupBy.length > 0 ? sql.groupBy : d.groupBy;
  if (columns === sql.columns && groupBy === sql.groupBy) {
    return query;
  }
  return { ...query, sql: { ...sql, columns, groupBy } };
}
