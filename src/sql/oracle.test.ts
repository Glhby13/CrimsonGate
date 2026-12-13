import { QueryFormat, SQLExpression, SQLQuery } from '@grafana/plugin-ui';

import {
  formatWhereJsonTree,
  parseMajorVersion,
  qualifiedTable,
  quoteColumn,
  quoteIdentifier,
  quoteIdentifierIfNeeded,
  quoteLiteral,
  quoteWhereStringIdentifiers,
  toEditorFormat,
  toOracleRawSql,
  ensureBuilderRawSql,
  defaultBuilderSql,
  normalizeBuilderSql,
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
    expect(parseTableName({ value: 'hr.' } as never)).toEqual({ schema: 'HR' });
    expect(parseTableName({ value: '"Mixed".' } as never)).toEqual({ schema: 'Mixed' });
    expect(parseTableName({ value: 'hr."emp"' } as never)).toEqual({ schema: 'HR', table: 'emp' });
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

  it('selects all columns when a table is picked but no column yet', () => {
    expect(toOracleRawSql({ sql: { columns: [] }, dataset: 'HR', table: 'EMP' }, 19)).toBe('SELECT * FROM "HR"."EMP"');
    expect(
      toOracleRawSql(
        { sql: { columns: [col('')], limit: 50 } as unknown as SQLExpression, dataset: 'HR', table: 'EMP' },
        19
      )
    ).toBe('SELECT * FROM "HR"."EMP" FETCH FIRST 50 ROWS ONLY');
  });

  it('returns empty SQL without a table and columns, or without a builder model', () => {
    expect(toOracleRawSql({ sql: { columns: [] } }, 19)).toBe('');
    expect(toOracleRawSql({ table: 'EMP' }, 19)).toBe('');
  });

  it('quotes mixed-case and special-char identifiers from whereJsonTree and escapes Oracle values safely', () => {
    const whereJsonTree = {
      id: 'root',
      type: 'group',
      properties: { conjunction: 'AND' },
      children1: {
        r1: {
          type: 'rule',
          properties: {
            field: 'MixedCol',
            operator: 'equal',
            value: ["O'Brien"],
            valueSrc: ['value'],
            valueType: ['text'],
          },
        },
        r2: {
          type: 'rule',
          properties: {
            field: 'Order Total',
            operator: 'greater_or_equal',
            value: [100],
            valueSrc: ['value'],
            valueType: ['number'],
          },
        },
        r3: {
          type: 'rule',
          properties: {
            field: 'My"Col',
            operator: 'like',
            value: ["' OR 1=1 --"],
            valueSrc: ['value'],
            valueType: ['text'],
          },
        },
        r4: {
          type: 'rule',
          properties: {
            field: 'STATUS',
            operator: 'select_any_in',
            value: ["OPEN,O'Brien"],
            valueSrc: ['value'],
            valueType: ['text'],
          },
        },
      },
    };
    expect(
      toOracleRawSql(
        {
          dataset: 'My"Schema',
          table: 'Mixed Table',
          sql: {
            columns: [col('"Order Total"'), col('MixedCol')],
            whereJsonTree,
            whereString: "MixedCol = 'O\\'Brien'",
          } as unknown as SQLExpression,
        },
        19
      )
    ).toBe(
      `SELECT "Order Total", "MixedCol" FROM "My""Schema"."Mixed Table" WHERE "MixedCol" = 'O''Brien' AND "Order Total" >= 100 AND "My""Col" LIKE '%'' OR 1=1 --%' ESCAPE '\\' AND STATUS IN ('OPEN', 'O''Brien')`
    );
  });

  it('quotes mixed-case identifiers in whereString fallback while keeping plain uppercase unquoted', () => {
    expect(
      toOracleRawSql(
        {
          dataset: 'SALES',
          table: 'ORDERS',
          sql: {
            columns: [col('STATUS')],
            whereString: "MixedCol = 'MixedVal' AND STATUS = 'OPEN' AND LOWER(lower_col) LIKE '%x%'",
          } as unknown as SQLExpression,
        },
        19
      )
    ).toBe(
      `SELECT "STATUS" FROM "SALES"."ORDERS" WHERE "MixedCol" = 'MixedVal' AND STATUS = 'OPEN' AND LOWER("lower_col") LIKE '%x%'`
    );
  });
});

describe('quoteIdentifierIfNeeded', () => {
  it.each([
    ['STATUS', 'STATUS'],
    ['COL_1$#', 'COL_1$#'],
    ['MixedCol', '"MixedCol"'],
    ['lowercase', '"lowercase"'],
    ['Order Total', '"Order Total"'],
    ['My"Col', '"My""Col"'],
    ['col-1', '"col-1"'],
    ['a.b', '"a.b"'],
    ['123COL', '"123COL"'],
    ['_COL', '"_COL"'],
    ['"Already"', '"Already"'],
    ['"My""Col"', '"My""Col"'],
    ['"Unclosed', '"""Unclosed"'],
    ['"A"B"', '"""A""B"""'],
    ['', ''],
  ])('%s -> %s', (input, expected) => {
    expect(quoteIdentifierIfNeeded(input)).toBe(expected);
  });

  it('escapes raw malformed leading quotes in qualifiedTable and quoteColumn', () => {
    expect(qualifiedTable('"Bad"Tab', 'My"Sch')).toBe('"My""Sch"."""Bad""Tab"');
    expect(quoteColumn('"Bad"Col')).toBe('"""Bad""Col"');
  });
});

describe('formatWhereJsonTree', () => {
  const rule = (
    field: string,
    operator: string,
    value: unknown[] = [],
    valueType: string[] = ['text'],
    valueSrc: string[] = ['value']
  ) => ({
    id: 'g1',
    type: 'group',
    children1: {
      r1: { type: 'rule', properties: { field, operator, value, valueType, valueSrc } },
    },
  });

  describe('boolean values by Oracle version', () => {
    const boolRule = (v: unknown, op = 'equal') => rule('ACTIVE', op, [v], ['boolean']);
    it.each([
      [true, undefined, 'ACTIVE = TRUE'],
      [false, 23, 'ACTIVE = FALSE'],
      [true, 26, 'ACTIVE = TRUE'],
      [true, 21, 'ACTIVE = 1'],
      [false, 19, 'ACTIVE = 0'],
      [true, 11, 'ACTIVE = 1'],
      ['false', 23, 'ACTIVE = FALSE'],
      ['FALSE', 19, 'ACTIVE = 0'],
      ['true', 19, 'ACTIVE = 1'],
      ['0', 23, 'ACTIVE = FALSE'],
      ['1', 11, 'ACTIVE = 1'],
      [0, 23, 'ACTIVE = FALSE'],
      [1, 23, 'ACTIVE = TRUE'],
      ["true' OR 1=1 --", 23, "ACTIVE = 'true'' OR 1=1 --'"],
      ['yes', 19, "ACTIVE = 'yes'"],
    ])('value %p on major %s -> %s', (v, major, expected) => {
      expect(formatWhereJsonTree(boolRule(v), major as number | undefined)).toBe(expected);
    });

    it('supports boolean not_equal and IN lists across Oracle versions', () => {
      expect(formatWhereJsonTree(boolRule(false, 'not_equal'), 19)).toBe('ACTIVE <> 0');
      expect(formatWhereJsonTree(boolRule(false, 'not_equal'), 23)).toBe('ACTIVE <> FALSE');
      expect(formatWhereJsonTree(rule('ACTIVE', 'select_any_in', [[true, 'false', 1]], ['boolean']), 19)).toBe(
        'ACTIVE IN (1, 0, 1)'
      );
      expect(formatWhereJsonTree(rule('ACTIVE', 'select_any_in', [[true, 'false']], ['boolean']), 23)).toBe(
        'ACTIVE IN (TRUE, FALSE)'
      );
    });
  });

  describe('date and datetime values (NLS-safe ANSI literals)', () => {
    it.each([
      ['ISO date string', 'date', '2026-11-28', "CREATED_AT = DATE '2026-11-28'"],
      ['trimmed ISO date string', 'date', ' 2026-01-05 ', "CREATED_AT = DATE '2026-01-05'"],
      ['Date object for date', 'date', new Date('2026-11-28T15:30:00Z'), "CREATED_AT = DATE '2026-11-28'"],
      ['ISO datetime with space', 'datetime', '2026-11-28 14:30:05', "CREATED_AT = TIMESTAMP '2026-11-28 14:30:05'"],
      [
        'ISO datetime with T and frac',
        'datetime',
        '2026-11-28T14:30:05.123456',
        "CREATED_AT = TIMESTAMP '2026-11-28 14:30:05.123456'",
      ],
      ['ISO datetime without seconds', 'datetime', '2026-11-28T14:30', "CREATED_AT = TIMESTAMP '2026-11-28 14:30:00'"],
      ['ISO datetime UTC Z', 'datetime', '2026-11-28T14:30:05Z', "CREATED_AT = TIMESTAMP '2026-11-28 14:30:05 +00:00'"],
      [
        'ISO datetime with offset',
        'datetime',
        '2026-11-28T14:30:05+07:00',
        "CREATED_AT = TIMESTAMP '2026-11-28 14:30:05 +07:00'",
      ],
      [
        'Date object for datetime',
        'datetime',
        new Date('2026-11-28T14:30:05.250Z'),
        "CREATED_AT = TIMESTAMP '2026-11-28 14:30:05.250 +00:00'",
      ],
      ['date-only in datetime field', 'datetime', '2026-11-28', "CREATED_AT = DATE '2026-11-28'"],
      ['valid leap day', 'date', '2024-02-29', "CREATED_AT = DATE '2024-02-29'"],
      ['non-leap Feb 29 falls back to quoted literal', 'date', '2025-02-29', "CREATED_AT = '2025-02-29'"],
      ['Feb 30 falls back to quoted literal', 'date', '2026-02-30', "CREATED_AT = '2026-02-30'"],
      ['Apr 31 falls back to quoted literal', 'date', '2026-04-31', "CREATED_AT = '2026-04-31'"],
      ['year 0000 falls back to quoted literal', 'date', '0000-01-01', "CREATED_AT = '0000-01-01'"],
      [
        'min negative Oracle tz -12:00 valid',
        'datetime',
        '2026-11-28T14:30:05-12:00',
        "CREATED_AT = TIMESTAMP '2026-11-28 14:30:05 -12:00'",
      ],
      [
        'tz -12:01 exceeds Oracle bound',
        'datetime',
        '2026-11-28T14:30:05-12:01',
        "CREATED_AT = '2026-11-28T14:30:05-12:01'",
      ],
      [
        'tz -13:00 exceeds Oracle bound',
        'datetime',
        '2026-11-28T14:30:05-13:00',
        "CREATED_AT = '2026-11-28T14:30:05-13:00'",
      ],
      [
        'max positive Oracle tz +14:00 valid',
        'datetime',
        '2026-11-28T14:30:05+14:00',
        "CREATED_AT = TIMESTAMP '2026-11-28 14:30:05 +14:00'",
      ],
      [
        'tz +14:01 exceeds Oracle bound',
        'datetime',
        '2026-11-28T14:30:05+14:01',
        "CREATED_AT = '2026-11-28T14:30:05+14:01'",
      ],
      ['invalid month falls back to quoted literal', 'date', '2026-13-01', "CREATED_AT = '2026-13-01'"],
      [
        'invalid hour falls back to quoted literal',
        'datetime',
        '2026-11-28 25:00:00',
        "CREATED_AT = '2026-11-28 25:00:00'",
      ],
      [
        'SQLi in date falls back to escaped literal',
        'date',
        "2026-01-01' OR 1=1 --",
        "CREATED_AT = '2026-01-01'' OR 1=1 --'",
      ],
      [
        'SQLi in datetime falls back to escaped literal',
        'datetime',
        "2026-01-01 00:00:00' OR 1=1 --",
        "CREATED_AT = '2026-01-01 00:00:00'' OR 1=1 --'",
      ],
      [
        'invalid Date object falls back to quoted literal',
        'datetime',
        new Date('not-a-date'),
        "CREATED_AT = 'Invalid Date'",
      ],
      [
        'Date year > 9999 falls back to quoted literal',
        'date',
        new Date(Date.UTC(10000, 0, 1)),
        `CREATED_AT = '${new Date(Date.UTC(10000, 0, 1))}'`,
      ],
      [
        'Date year 0 falls back to quoted literal',
        'date',
        (() => {
          const d = new Date(0);
          d.setUTCFullYear(0, 0, 1);
          return d;
        })(),
        `CREATED_AT = '${(() => {
          const d = new Date(0);
          d.setUTCFullYear(0, 0, 1);
          return d;
        })()}'`,
      ],
    ])('%s', (_label, valueType, val, expected) => {
      expect(formatWhereJsonTree(rule('CREATED_AT', 'equal', [val], [valueType]))).toBe(expected);
    });

    it('formats BETWEEN on date and datetime values', () => {
      expect(
        formatWhereJsonTree(
          rule('CREATED_AT', 'between', ['2026-11-01', '2026-11-28'], ['date', 'date'], ['value', 'value'])
        )
      ).toBe("CREATED_AT BETWEEN DATE '2026-11-01' AND DATE '2026-11-28'");
      expect(
        formatWhereJsonTree(
          rule(
            'CREATED_AT',
            'between',
            ['2026-11-01T00:00:00Z', '2026-11-28T23:59:59Z'],
            ['datetime', 'datetime'],
            ['value', 'value']
          )
        )
      ).toBe("CREATED_AT BETWEEN TIMESTAMP '2026-11-01 00:00:00 +00:00' AND TIMESTAMP '2026-11-28 23:59:59 +00:00'");
    });
  });

  it.each([
    ['plain uppercase unquoted', rule('STATUS', 'equal', ['OPEN']), "STATUS = 'OPEN'"],
    ['mixed-case quoted', rule('MixedCol', 'equal', ['val']), `"MixedCol" = 'val'`],
    ['already-quoted not double-quoted', rule('"MixedCol"', 'equal', ['val']), `"MixedCol" = 'val'`],
    ['space in column name', rule('Order Total', 'not_equal', [5], ['number']), `"Order Total" <> 5`],
    ['embedded double quote', rule('My"Col', 'equal', ['x']), `"My""Col" = 'x'`],
    [
      'SQLi in text value uses Oracle quote doubling',
      rule('MixedCol', 'equal', ["' OR 1=1 --"]),
      `"MixedCol" = ''' OR 1=1 --'`,
    ],
    [
      'SQLi in number value is quoted safely',
      rule('Order Total', 'equal', ['1 OR 1=1'], ['number']),
      `"Order Total" = '1 OR 1=1'`,
    ],
    ['starts_with escapes quotes', rule('MixedCol', 'starts_with', ["O'B"]), `"MixedCol" LIKE 'O''B%' ESCAPE '\\'`],
    ['ends_with escapes quotes', rule('MixedCol', 'ends_with', ["'end"]), `"MixedCol" LIKE '%''end' ESCAPE '\\'`],
    ['not_like escapes quotes', rule('MixedCol', 'not_like', ["a'b"]), `"MixedCol" NOT LIKE '%a''b%' ESCAPE '\\'`],
    [
      'between numbers',
      rule('col-1', 'between', [1, 10], ['number', 'number'], ['value', 'value']),
      `"col-1" BETWEEN 1 AND 10`,
    ],
    [
      'not_between strings',
      rule('a.b', 'not_between', ['a', "b'c"], ['text', 'text'], ['value', 'value']),
      `"a.b" NOT BETWEEN 'a' AND 'b''c'`,
    ],
    ['is_null', rule('MixedCol', 'is_null', [], [], []), `"MixedCol" IS NULL`],
    ['is_not_null', rule('MixedCol', 'is_not_null', [], [], []), `"MixedCol" IS NOT NULL`],
    ['is_empty maps to Oracle IS NULL', rule('MixedCol', 'is_empty', [], [], []), `"MixedCol" IS NULL`],
    ['is_not_empty maps to Oracle IS NOT NULL', rule('MixedCol', 'is_not_empty', [], [], []), `"MixedCol" IS NOT NULL`],
    [
      'select_not_any_in array',
      rule('MixedCol', 'select_not_any_in', [['a', "b'c"]]),
      `"MixedCol" NOT IN ('a', 'b''c')`,
    ],
    [
      'field comparison quotes both sides',
      rule('MixedCol', 'equal', ['Other Col'], ['text'], ['field']),
      `"MixedCol" = "Other Col"`,
    ],
  ])('%s', (_label, tree, expected) => {
    expect(formatWhereJsonTree(tree)).toBe(expected);
  });

  it('supports NOT groups and nested OR/AND groups', () => {
    const tree = {
      id: 'root',
      type: 'group',
      properties: { conjunction: 'OR', not: true },
      children1: [
        {
          type: 'rule',
          properties: { field: 'MixedCol', operator: 'equal', value: ['a'], valueType: ['text'], valueSrc: ['value'] },
        },
        {
          type: 'rule',
          properties: { field: 'STATUS', operator: 'equal', value: ['OPEN'], valueType: ['text'], valueSrc: ['value'] },
        },
      ],
    };
    expect(formatWhereJsonTree(tree)).toBe(`NOT ("MixedCol" = 'a' OR STATUS = 'OPEN')`);
  });

  describe('numeric values (strict decimal only)', () => {
    it.each([
      ['integer number', 42, '42'],
      ['negative decimal string', '-1.50', '-1.50'],
      ['leading plus stripped', '+7', '7'],
      ['trailing dot decimal', '1.', '1.'],
      ['leading dot decimal', '.5', '.5'],
      ['surrounding whitespace trimmed', ' 1 ', '1'],
      ['large integer keeps digits verbatim', '12345678901234567890', '12345678901234567890'],
      ['negative zero number', -0, '0'],
      ['exponent string quoted', '1e5', "'1e5'"],
      ['hex string quoted', '0x10', "'0x10'"],
      ['Infinity string quoted', 'Infinity', "'Infinity'"],
      ['NaN string quoted', 'NaN', "'NaN'"],
      ['NaN number quoted, never raw', NaN, "'NaN'"],
      ['Infinity number quoted', Infinity, "'Infinity'"],
      ['exponent number quoted', 1e21, "'1e+21'"],
      ['empty string quoted', '', "''"],
    ])('%s', (_label, value, rhs) => {
      expect(formatWhereJsonTree(rule('AMT', 'equal', [value], ['number']))).toBe(`AMT = ${rhs}`);
    });

    it('never emits raw NaN/Infinity in IN lists', () => {
      expect(formatWhereJsonTree(rule('AMT', 'select_any_in', [[1, NaN, '2', 'Infinity']], ['number']))).toBe(
        `AMT IN (1, 'NaN', 2, 'Infinity')`
      );
    });
  });

  describe('bind-like text stays inside escaped literals', () => {
    it.each([
      [':bind', `NAME = ':bind'`],
      [':1', `NAME = ':1'`],
      ['&var', `NAME = '&var'`],
      ["x' || :bind || '", `NAME = 'x'' || :bind || '''`],
      ["':1", `NAME = ''':1'`],
    ])('%s', (value, expected) => {
      const sql = formatWhereJsonTree(rule('NAME', 'equal', [value]));
      expect(sql).toBe(expected);
      // Everything after `= ` is exactly one Oracle string literal (no unescaped quote inside).
      expect(sql!.slice('NAME = '.length)).toMatch(/^'(?:[^']|'')*'$/);
    });

    it('keeps bind-like text literal in LIKE and IN', () => {
      expect(formatWhereJsonTree(rule('NAME', 'like', [':b1']))).toBe(`NAME LIKE '%:b1%' ESCAPE '\\'`);
      expect(formatWhereJsonTree(rule('NAME', 'select_any_in', [[':1', '&v']]))).toBe(`NAME IN (':1', '&v')`);
    });
  });

  describe('LIKE wildcard escaping', () => {
    it.each([
      ['like escapes % and _', 'like', '50%_off', `NAME LIKE '%50\\%\\_off%' ESCAPE '\\'`],
      ['not_like escapes %', 'not_like', '100%', `NAME NOT LIKE '%100\\%%' ESCAPE '\\'`],
      ['starts_with escapes _', 'starts_with', 'a_b', `NAME LIKE 'a\\_b%' ESCAPE '\\'`],
      ['ends_with escapes %', 'ends_with', '%x', `NAME LIKE '%\\%x' ESCAPE '\\'`],
      ['escape char itself doubled', 'like', 'C:\\dir', `NAME LIKE '%C:\\\\dir%' ESCAPE '\\'`],
      ['quotes and wildcards together', 'like', "it's_100%", `NAME LIKE '%it''s\\_100\\%%' ESCAPE '\\'`],
    ])('%s', (_label, operator, value, expected) => {
      expect(formatWhereJsonTree(rule('NAME', operator, [value]))).toBe(expected);
    });

    it('fail-closed: LIKE rule without value is dropped, unsupported operator rejects whole tree', () => {
      expect(formatWhereJsonTree(rule('NAME', 'like', []))).toBeUndefined();
      const tree = {
        type: 'group',
        children1: [
          { type: 'rule', properties: { field: 'NAME', operator: 'like', value: ['a%'], valueType: ['text'] } },
          { type: 'rule', properties: { field: 'NAME', operator: 'regexp', value: ['x'], valueType: ['text'] } },
        ],
      };
      expect(formatWhereJsonTree(tree)).toBeUndefined();
    });
  });

  it('returns undefined on empty tree or unsupported operator', () => {
    expect(formatWhereJsonTree({ id: 'root', type: 'group', children1: {} })).toBeUndefined();
    expect(formatWhereJsonTree(rule('STATUS', 'proximity', ['a', 'b']))).toBeUndefined();
  });
});

describe('quoteWhereStringIdentifiers', () => {
  it.each([
    ["STATUS = 'OPEN'", "STATUS = 'OPEN'"],
    ["MixedCol = 'OPEN'", `"MixedCol" = 'OPEN'`],
    ["MixedCol = 'MixedVal' AND lower_col > 5", `"MixedCol" = 'MixedVal' AND "lower_col" > 5`],
    [`"Order Total" = 10 AND "My""Col" = 'x'`, `"Order Total" = 10 AND "My""Col" = 'x'`],
    ["LOWER(MixedCol) LIKE '%foo%' AND STATUS IS NOT NULL", `LOWER("MixedCol") LIKE '%foo%' AND STATUS IS NOT NULL`],
    [
      "$__timeFilter(TS) AND MixedCol = '$var' AND otherCol = ${other}",
      `$__timeFilter(TS) AND "MixedCol" = '$var' AND "otherCol" = \${other}`,
    ],
    [
      "STATUS = 'a'' OR MixedCol = 1' -- MixedCol comment\nAND _col = 2",
      `STATUS = 'a'' OR MixedCol = 1' -- MixedCol comment\nAND "_col" = 2`,
    ],
  ])('%s', (input, expected) => {
    expect(quoteWhereStringIdentifiers(input)).toBe(expected);
  });
});

describe('toOracleRawSql fail-closed filters', () => {
  const tree = {
    id: 'g',
    type: 'group',
    children1: [
      {
        type: 'rule',
        properties: {
          field: 'NAME',
          operator: 'equal',
          value: ["x' OR 1=1 --"],
          valueType: ['text'],
          valueSrc: ['value'],
        },
      },
      {
        type: 'rule',
        properties: {
          field: 'NAME',
          operator: 'proximity',
          value: ['a', 'b'],
          valueType: ['text'],
          valueSrc: ['value'],
        },
      },
    ],
  };
  it('never uses RAQB whereString when an unsupported operator is present', () => {
    const sql = toOracleRawSql({
      table: 'T',
      sql: {
        columns: [col('NAME')],
        whereJsonTree: tree,
        whereString: "(NAME = 'x\\' OR 1=1 --' AND CONTAINS(NAME, 'NEAR((a, b), 2)'))",
      },
    } as any);
    expect(sql).not.toContain("\\'");
    expect(sql).not.toContain('OR 1=1');
    expect(sql).toContain('WHERE 1 = 0');
  });
  it('empty tree yields no WHERE and ignores whereString', () => {
    const sql = toOracleRawSql({
      table: 'T',
      sql: {
        columns: [col('NAME')],
        whereJsonTree: { id: 'g', type: 'group', children1: {} },
        whereString: "X = 'y'",
      },
    } as any);
    expect(sql).not.toContain('WHERE');
  });
  it.each([
    ['freshly added rule', { field: null, operator: null, value: [], valueSrc: [] }],
    ['field picked, no operator', { field: 'NAME', operator: null, value: [] }],
    ['operator picked, no value', { field: 'NAME', operator: 'equal', value: [undefined], valueSrc: ['value'] }],
    ['between with one bound', { field: 'ID', operator: 'between', value: [1, undefined], valueType: ['number'] }],
  ])('incomplete rule adds no WHERE: %s', (_label, properties) => {
    const out = toOracleRawSql({
      table: 'T',
      sql: { columns: [col('NAME')], whereJsonTree: { type: 'group', children1: [{ type: 'rule', properties }] } },
    } as any);
    expect(out).not.toContain('WHERE');
  });
});

describe('ensureBuilderRawSql', () => {
  it('fills SELECT * with the default limit when a table is picked but SQL is empty', () => {
    const q = {
      refId: 'A',
      editorMode: 'builder',
      dataset: 'CG_HR',
      table: 'DEPARTMENTS',
      rawSql: '',
    } as unknown as SQLQuery;
    const r = ensureBuilderRawSql(q, 23);
    expect(r.rawSql).toBe('SELECT * FROM "CG_HR"."DEPARTMENTS" FETCH FIRST 50 ROWS ONLY');
    expect(r.sql?.limit).toBe(50);
    // plugin-ui's builder rows map over these arrays; they must match applyQueryDefaults().
    expect(r.sql).toEqual(defaultBuilderSql());
    expect(Array.isArray(r.sql?.columns) && r.sql?.columns.length).toBe(1);
    expect(Array.isArray(r.sql?.groupBy) && r.sql?.groupBy.length).toBe(1);
    expect(ensureBuilderRawSql(q, 11).rawSql).toBe(
      'SELECT * FROM (SELECT * FROM "CG_HR"."DEPARTMENTS") WHERE ROWNUM <= 50'
    );
  });

  it('leaves code mode, queries without a table and already built SQL untouched', () => {
    const code = { refId: 'A', editorMode: 'code', table: 'T', rawSql: '' } as unknown as SQLQuery;
    const noTable = { refId: 'A', editorMode: 'builder', rawSql: '' } as unknown as SQLQuery;
    const built = {
      refId: 'A',
      editorMode: 'builder',
      table: 'T',
      rawSql: 'SELECT 1 FROM DUAL',
    } as unknown as SQLQuery;
    expect(ensureBuilderRawSql(code)).toBe(code);
    expect(ensureBuilderRawSql(noTable)).toBe(noTable);
    expect(ensureBuilderRawSql(built)).toBe(built);
  });
});

describe('defaultBuilderSql', () => {
  it('yields SELECT * until a column is picked, then a normal aggregate query', () => {
    const sql = defaultBuilderSql();
    expect(toOracleRawSql({ sql, dataset: 'CG_HR', table: 'EMPLOYEES' }, 23)).toBe(
      'SELECT * FROM "CG_HR"."EMPLOYEES" FETCH FIRST 50 ROWS ONLY'
    );
    const counted = { ...sql, columns: [col('EMPLOYEE_ID', 'COUNT')] } as unknown as SQLExpression;
    expect(toOracleRawSql({ sql: counted, dataset: 'CG_HR', table: 'EMPLOYEES' }, 23)).toBe(
      'SELECT COUNT("EMPLOYEE_ID") FROM "CG_HR"."EMPLOYEES" FETCH FIRST 50 ROWS ONLY'
    );
  });
});

describe('normalizeBuilderSql', () => {
  it('repairs builder SQL saved without groupBy/columns', () => {
    const old = { refId: 'A', table: 'T', sql: { columns: [], limit: 50 } } as unknown as SQLQuery;
    const fixed = normalizeBuilderSql(old);
    expect(fixed.sql?.groupBy).toEqual(defaultBuilderSql().groupBy);
    expect(fixed.sql?.columns).toEqual(defaultBuilderSql().columns);
    expect(fixed.sql?.limit).toBe(50);
  });

  it('keeps complete or missing SQL as-is', () => {
    const none = { refId: 'A' } as unknown as SQLQuery;
    const full = { refId: 'A', sql: defaultBuilderSql() } as unknown as SQLQuery;
    expect(normalizeBuilderSql(none)).toBe(none);
    expect(normalizeBuilderSql(full)).toBe(full);
  });
});
