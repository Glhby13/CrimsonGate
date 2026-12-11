import { DataSourceInstanceSettings, FieldType, ScopedVars, toDataFrame } from '@grafana/data';
import { QueryFormat, SQLQuery } from '@grafana/plugin-ui';
import { TemplateSrv } from '@grafana/runtime';
import { of } from 'rxjs';

import * as runtime from '@grafana/runtime';

import { CrimsonGateDataSource, frameToMetricFindValues, oracleTypeToRaqb, quoteBareSearchFilter } from './datasource';
import { OracleOptions } from './types';

const settings = {
  id: 1,
  uid: 'cg',
  type: 'crimsongate-datasource',
  name: 'CrimsonGate',
  jsonData: { user: 'grafana_reader' },
  meta: {},
} as unknown as DataSourceInstanceSettings<OracleOptions>;

type Formatter = (value: unknown, variable: unknown) => string | number;

/** Minimal templateSrv: replaces $multi / $single / $num with fixed variable values. */
function fakeTemplateSrv(): TemplateSrv {
  const vars: Record<string, { value: unknown; multi: boolean; includeAll: boolean }> = {
    multi: { value: ['a', "b'c"], multi: true, includeAll: false },
    single: { value: "o'r", multi: false, includeAll: false },
    all: { value: ['x', 'y'], multi: false, includeAll: true },
    num: { value: 5, multi: false, includeAll: false },
  };
  return {
    replace: (target?: string, _sv?: ScopedVars, format?: Formatter) =>
      (target ?? '').replace(/\$(\w+)/g, (m, name: string) => {
        const v = vars[name];
        if (!v) {
          return m;
        }
        return String(format ? format(v.value, v) : v.value);
      }),
    containsTemplate: () => true,
    getVariables: () => [],
    updateTimeRange: () => {},
  } as unknown as TemplateSrv;
}

describe('CrimsonGateDataSource', () => {
  const ds = new CrimsonGateDataSource(settings, fakeTemplateSrv());

  it('does not preset a dataset, so the schema dropdown lists every accessible schema', () => {
    expect(ds.dataset).toBeUndefined();
  });

  it('interpolates multi-value variables as quoted, escaped lists', () => {
    const q = ds.applyTemplateVariables({ refId: 'A', rawSql: 'SELECT * FROM T WHERE C IN ($multi)' }, {});
    expect(q.rawSql).toBe("SELECT * FROM T WHERE C IN ('a','b''c')");
  });

  it('interpolates include-all variables as quoted lists', () => {
    const q = ds.applyTemplateVariables({ refId: 'A', rawSql: 'WHERE C IN ($all)' }, {});
    expect(q.rawSql).toBe("WHERE C IN ('x','y')");
  });

  it('escapes single-value variables without adding quotes', () => {
    const q = ds.applyTemplateVariables({ refId: 'A', rawSql: "WHERE C = '$single' AND N = $num" }, {});
    expect(q.rawSql).toBe("WHERE C = 'o''r' AND N = 5");
  });

  it('preserves existing Oracle doubled single-quote literals in rawSql', () => {
    const q = ds.applyTemplateVariables({ refId: 'A', rawSql: "SELECT 'O''Brien' AS NAME FROM DUAL" }, {});
    expect(q.rawSql).toBe("SELECT 'O''Brien' AS NAME FROM DUAL");
  });

  it('escapes single quotes in $__searchFilter during metricFindQuery', async () => {
    const runMetaSpy = jest.spyOn(ds as unknown as { runMeta: jest.Mock }, 'runMeta').mockResolvedValue(undefined);
    try {
      const scopedDs = new CrimsonGateDataSource(settings, {
        replace: (target?: string, sv?: ScopedVars, format?: Formatter) =>
          (target ?? '').replace(/\$(\w+)/g, (m, name: string) => {
            const v = sv?.[name];
            if (!v) {
              return m;
            }
            return String(format ? format(v.value, v) : v.value);
          }),
        containsTemplate: () => true,
        getVariables: () => [],
        updateTimeRange: () => {},
      } as unknown as TemplateSrv);
      jest.spyOn(scopedDs as unknown as { runMeta: jest.Mock }, 'runMeta').mockResolvedValue(undefined);
      await scopedDs.metricFindQuery("SELECT NAME FROM T WHERE NAME LIKE '$__searchFilter'", {
        searchFilter: "O'Brien",
      });
      expect((scopedDs as unknown as { runMeta: jest.Mock }).runMeta).toHaveBeenCalledWith(
        "SELECT NAME FROM T WHERE NAME LIKE 'O''Brien%'",
        'tempvar',
        undefined
      );
    } finally {
      runMetaSpy.mockRestore();
    }
  });

  it('sends the backend string format', () => {
    expect(ds.applyTemplateVariables({ refId: 'A', rawSql: 'x', format: QueryFormat.Timeseries }, {}).format).toBe(
      'time_series'
    );
    const stored = { refId: 'A', rawSql: 'x', format: 'table' } as unknown as SQLQuery;
    expect(ds.applyTemplateVariables(stored, {}).format).toBe('table');
  });

  it('interpolates queries for Explore', () => {
    const [q] = ds.interpolateVariablesInQueries([{ refId: 'A', rawSql: 'IN ($multi)' }], {});
    expect(q.rawSql).toBe("IN ('a','b''c')");
  });

  it('skips empty and hidden queries', () => {
    expect(ds.filterQuery({ refId: 'A', rawSql: '  ' })).toBe(false);
    expect(ds.filterQuery({ refId: 'A', rawSql: 'SELECT 1 FROM DUAL', hide: true })).toBe(false);
    expect(ds.filterQuery({ refId: 'A', rawSql: 'SELECT 1 FROM DUAL' })).toBe(true);
  });

  it('builds builder SQL with the detected version', () => {
    const db = ds.getDB();
    const query = {
      refId: 'A',
      dataset: 'HR',
      table: 'EMP',
      sql: { columns: [{ type: 'function', parameters: [{ type: 'functionParameter', name: '*' }] }], limit: 10 },
    } as unknown as SQLQuery;
    ds.majorVersion = 11;
    expect(db.toRawSql!(query)).toBe('SELECT * FROM (SELECT * FROM "HR"."EMP") WHERE ROWNUM <= 10');
    ds.majorVersion = 19;
    expect(db.toRawSql!(query)).toBe('SELECT * FROM "HR"."EMP" FETCH FIRST 10 ROWS ONLY');
  });

  it('quotes mixed-case and special-char column values in db.fields while keeping labels readable', async () => {
    const spy = jest.spyOn(ds, 'fetchColumns').mockResolvedValue([
      { name: 'STATUS', type: 'VARCHAR2' },
      { name: 'MixedCol', type: 'VARCHAR2' },
      { name: 'Order Total', type: 'NUMBER' },
      { name: 'My"Col', type: 'VARCHAR2' },
    ]);
    try {
      const fields = await ds.getDB().fields({ refId: 'A', dataset: 'SALES', table: 'ORDERS' });
      expect(fields).toEqual([
        { label: 'STATUS', value: 'STATUS', type: 'VARCHAR2', raqbFieldType: 'text' },
        { label: 'MixedCol', value: '"MixedCol"', type: 'VARCHAR2', raqbFieldType: 'text' },
        { label: 'Order Total', value: '"Order Total"', type: 'NUMBER', raqbFieldType: 'number' },
        { label: 'My"Col', value: '"My""Col"', type: 'VARCHAR2', raqbFieldType: 'text' },
      ]);
    } finally {
      spy.mockRestore();
    }
  });
});

describe('helpers', () => {
  it('maps Oracle types to builder field types', () => {
    expect(oracleTypeToRaqb('NUMBER')).toBe('number');
    expect(oracleTypeToRaqb('TIMESTAMP(6) WITH TIME ZONE')).toBe('datetime');
    expect(oracleTypeToRaqb('DATE')).toBe('datetime');
    expect(oracleTypeToRaqb('VARCHAR2')).toBe('text');
  });

  it('converts frames to variable values with __text/__value', () => {
    const frame = toDataFrame({
      fields: [
        { name: '__text', type: FieldType.string, values: ['One', 'Two'] },
        { name: '__value', type: FieldType.number, values: [1, 2] },
      ],
    });
    expect(frameToMetricFindValues(frame)).toEqual([
      { text: 'One', value: 1 },
      { text: 'Two', value: 2 },
    ]);
  });

  it('converts single-column frames and de-duplicates', () => {
    const frame = toDataFrame({
      fields: [{ name: 'OWNER', type: FieldType.string, values: ['HR', 'HR', 'SALES', null] }],
    });
    expect(frameToMetricFindValues(frame)).toEqual([{ text: 'HR' }, { text: 'SALES' }]);
  });

  describe('$__searchFilter', () => {
    const ds = new CrimsonGateDataSource(settings, fakeTemplateSrv());

    it('quotes a bare token and leaves one inside a literal for interpolation', () => {
      expect(quoteBareSearchFilter('WHERE host LIKE $__searchFilter ORDER BY 1', 'a%')).toBe(
        "WHERE host LIKE 'a%' ORDER BY 1"
      );
      expect(quoteBareSearchFilter('WHERE host LIKE UPPER(${__searchFilter})', "O'B%")).toBe(
        "WHERE host LIKE UPPER('O''B%')"
      );
      expect(quoteBareSearchFilter("WHERE host LIKE '$__searchFilter'", 'a%')).toBe(
        "WHERE host LIKE '$__searchFilter'"
      );
      expect(quoteBareSearchFilter("WHERE x = 'it''s' AND host LIKE $__searchFilter", '%')).toBe(
        "WHERE x = 'it''s' AND host LIKE '%'"
      );
    });

    it('sends a valid literal for a bare token in metricFindQuery', async () => {
      const runMeta = jest.spyOn(ds as unknown as { runMeta: jest.Mock }, 'runMeta').mockResolvedValue(undefined);
      await ds.metricFindQuery('SELECT h FROM T WHERE h LIKE $__searchFilter', { searchFilter: '' });
      expect(runMeta).toHaveBeenCalledWith("SELECT h FROM T WHERE h LIKE '%'", 'tempvar', undefined);
    });
  });

  it('gives every metadata/variable request its own requestId so parallel variables are not cancelled', async () => {
    const ds = new CrimsonGateDataSource(settings, fakeTemplateSrv());
    const fetch = jest.fn().mockReturnValue(of({ data: { results: {} } }));
    const spy = jest.spyOn(runtime, 'getBackendSrv').mockReturnValue({ fetch } as unknown as runtime.BackendSrv);
    try {
      await Promise.all([ds.metricFindQuery('SELECT 1 FROM DUAL'), ds.metricFindQuery('SELECT 2 FROM DUAL')]);
      const ids = fetch.mock.calls.map(([req]) => req.requestId);
      expect(ids).toHaveLength(2);
      expect(new Set(ids).size).toBe(2);
    } finally {
      spy.mockRestore();
    }
  });
});
