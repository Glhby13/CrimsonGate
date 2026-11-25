import { QueryFormat, SQLExpression } from '@grafana/plugin-ui';

import {
  parseMajorVersion,
  qualifiedTable,
  quoteColumn,
  quoteIdentifier,
  quoteLiteral,
  toEditorFormat,
  toOracleRawSql,
  toWireFormat,
} from './oracle';
import { parseTableName } from './completion';

const col = (name: string, fn?: string) => ({
  type: 'function',
  name: fn,
  parameters: [{ type: 'functionParameter', name }],
});
const prop = (name: string) => ({
  type: 'property',
  property: { type: 'string', name },
});
const group = (name: string) => ({
  type: 'groupBy',
  property: { type: 'string', name },
});

describe('quoting', () => {
  it('quotes identifiers and doubles embedded quotes', () => {
    expect(quoteIdentifier('EMP')).toBe('"EMP"');
    expect(quoteIdentifier('My"Tab')).toBe('"My""Tab"');
  });
  it('quotes literals and doubles single quotes', () => {
    expect(quoteLiteral("O'Brien")).toBe("'O''Brien'");
    expect(quoteLiteral('')).toBe("''");
  });
  it('qualifies schema and table', () => {
    expect(qualifiedTable('ORDERS', 'SALES')).toBe('"SALES"."ORDERS"');
    expect(qualifiedTable('Mixed Case')).toBe('"Mixed Case"');
    expect(qualifiedTable('T', '$schema')).toBe('$schema."T"');
  });
  it('leaves star, expressions and macros unquoted', () => {
    expect(quoteColumn('*')).toBe('*');
    expect(quoteColumn('AMOUNT')).toBe('"AMOUNT"');
    expect(quoteColumn('"Already"')).toBe('"Already"');
    expect(quoteColumn('TRUNC(CREATED)')).toBe('TRUNC(CREATED)');
    expect(quoteColumn('$__timeGroup(TS, 5m)')).toBe('$__timeGroup(TS, 5m)');
  });
  it('parses quoted and unquoted table names for completion', () => {
    expect(parseTableName({ value: '"HR"."EMP"' } as never)).toEqual({ schema: 'HR', table: 'EMP' });
    expect(parseTableName({ value: 'HR.EMP' } as never)).toEqual({ schema: 'HR', table: 'EMP' });
    expect(parseTableName({ value: 'EMP' } as never)).toEqual({ table: 'EMP' });
  });
});

describe('format conversion', () => {
  it('maps between plugin-ui enum and backend strings', () => {
    expect(toWireFormat(QueryFormat.Timeseries)).toBe('time_series');
    expect(toWireFormat(QueryFormat.Table)).toBe('table');
    expect(toWireFormat('time_series')).toBe('time_series');
    expect(toWireFormat(undefined)).toBe('table');
    expect(toEditorFormat('time_series')).toBe(QueryFormat.Timeseries);
    expect(toEditorFormat('table')).toBe(QueryFormat.Table);
  });
});

describe('parseMajorVersion', () => {
  it.each([
    ['19.3.0.0.0', 19],
    ['11.2.0.4', 11],
    ['23.4', 23],
    ['', undefined],
    [undefined, undefined],
  ])('%s -> %s', (v, expected) => expect(parseMajorVersion(v)).toBe(expected));
});

describe('toOracleRawSql', () => {
  const sql = {
    columns: [col('STATUS'), col('AMOUNT', 'SUM')],
    whereString: "STATUS = 'OPEN'",
    groupBy: [group('STATUS')],
    orderBy: prop('STATUS'),
    orderByDirection: 'DESC',
    limit: 50,
  };
  const query = { sql: sql as unknown as SQLExpression, dataset: 'SALES', table: 'ORDERS' };

  it('uses FETCH FIRST on 12c+', () => {
    expect(toOracleRawSql(query, 19)).toBe(
      `SELECT "STATUS", SUM("AMOUNT") FROM "SALES"."ORDERS" WHERE STATUS = 'OPEN' GROUP BY "STATUS" ORDER BY "STATUS" DESC FETCH FIRST 50 ROWS ONLY`
    );
    expect(toOracleRawSql(query, 12)).toContain('FETCH FIRST 50 ROWS ONLY');
  });

  it('wraps with ROWNUM on 11g', () => {
    expect(toOracleRawSql(query, 11)).toBe(
      `SELECT * FROM (SELECT "STATUS", SUM("AMOUNT") FROM "SALES"."ORDERS" WHERE STATUS = 'OPEN' GROUP BY "STATUS" ORDER BY "STATUS" DESC) WHERE ROWNUM <= 50`
    );
  });

  it('falls back to ROWNUM when the version is unknown', () => {
    expect(toOracleRawSql(query)).toMatch(/^SELECT \* FROM \(.*\) WHERE ROWNUM <= 50$/);
  });

  it('omits limit when unset and supports select *', () => {
    expect(
      toOracleRawSql({ sql: { columns: [col('*')] } as unknown as SQLExpression, dataset: 'HR', table: 'EMP' }, 19)
    ).toBe('SELECT * FROM "HR"."EMP"');
  });

  it('returns empty SQL without columns', () => {
    expect(toOracleRawSql({ sql: { columns: [] }, table: 'EMP' }, 19)).toBe('');
    expect(toOracleRawSql({ table: 'EMP' }, 19)).toBe('');
  });
});
