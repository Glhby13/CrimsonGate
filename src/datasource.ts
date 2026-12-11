import {
  CoreApp,
  DataFrame,
  DataFrameView,
  DataQueryRequest,
  DataQueryResponse,
  DataSourceInstanceSettings,
  MetricFindValue,
  ScopedVars,
} from '@grafana/data';
import {
  DB,
  EditorMode,
  RAQBFieldTypes,
  ResponseParser,
  SqlDatasource,
  SQLOptions,
  SQLQuery,
  SqlQueryModel,
  SQLSelectableValue,
} from '@grafana/plugin-ui';
import {
  BackendDataSourceResponse,
  DataSourceWithBackend,
  getBackendSrv,
  getTemplateSrv,
  TemplateSrv,
  toDataQueryResponse,
} from '@grafana/runtime';
import { lastValueFrom, map, Observable } from 'rxjs';

import { getOracleCompletionProvider, ORACLE_FUNCTIONS } from './sql/completion';
import {
  escapeLiteral,
  parseMajorVersion,
  quoteIdentifierIfNeeded,
  quoteLiteral,
  toOracleRawSql,
  toWireFormat,
} from './sql/oracle';
import { ColumnInfo, OracleOptions, OracleQuery } from './types';
import { OracleVariableSupport } from './variables';

const AGGREGATES = ['AVG', 'COUNT', 'MAX', 'MIN', 'SUM', 'MEDIAN', 'STDDEV', 'VARIANCE'];

export function oracleTypeToRaqb(type: string): RAQBFieldTypes {
  const t = type.toUpperCase();
  if (/^(NUMBER|FLOAT|BINARY_FLOAT|BINARY_DOUBLE|INTEGER|DECIMAL)/.test(t)) {
    return 'number';
  }
  if (t === 'DATE' || t.startsWith('TIMESTAMP')) {
    return 'datetime';
  }
  return 'text';
}

/** Turn a frame into variable options, honouring __text/__value columns like the core SQL data sources. */
export function frameToMetricFindValues(frame?: DataFrame): MetricFindValue[] {
  if (!frame || frame.fields.length === 0) {
    return [];
  }
  const textField = frame.fields.find((f) => f.name === '__text');
  const valueField = frame.fields.find((f) => f.name === '__value');
  const values: MetricFindValue[] = [];
  const seen = new Set<string>();
  if (textField && valueField) {
    for (let i = 0; i < frame.length; i++) {
      const text = String(textField.values[i]);
      const key = `${text}\u0000${String(valueField.values[i])}`;
      if (!seen.has(key)) {
        seen.add(key);
        values.push({ text, value: valueField.values[i] });
      }
    }
    return values;
  }
  for (const field of frame.fields) {
    for (const v of field.values) {
      if (v === null || v === undefined) {
        continue;
      }
      const text = String(v);
      if (!seen.has(text)) {
        seen.add(text);
        values.push({ text });
      }
    }
  }
  return values;
}

const SEARCH_FILTER_TOKEN = /\$__searchFilter\b|\$\{__searchFilter(?::\w+)?\}|\[\[__searchFilter(?::\w+)?\]\]/g;

/**
 * `$__searchFilter` is documented inside quotes (`LIKE '$__searchFilter'`). Grafana core SQL data sources also
 * accept it bare (`LIKE $__searchFilter`), so a token outside any string literal is replaced by a quoted,
 * escaped literal; a token inside a literal is left for template interpolation.
 */
export function quoteBareSearchFilter(sql: string, filter: string): string {
  const literal = `'${escapeLiteral(filter)}'`;
  let out = '';
  let last = 0;
  let inLiteral = false;
  let pos = 0;
  for (const m of sql.matchAll(SEARCH_FILTER_TOKEN)) {
    const at = m.index ?? 0;
    for (; pos < at; pos++) {
      if (sql[pos] === "'") {
        inLiteral = !inLiteral;
      }
    }
    if (!inLiteral) {
      out += sql.slice(last, at) + literal;
      last = at + m[0].length;
    }
  }
  return out + sql.slice(last);
}

export class CrimsonGateDataSource extends SqlDatasource {
  /** Oracle major version, loaded lazily from the `version` resource; undefined until known. */
  majorVersion?: number;
  private versionPromise?: Promise<number | undefined>;
  private columnCache = new Map<string, Promise<ColumnInfo[]>>();
  private userSchema?: string;
  private metaRequestSeq = 0;

  constructor(
    instanceSettings: DataSourceInstanceSettings<OracleOptions>,
    templateSrv: TemplateSrv = getTemplateSrv()
  ) {
    super(instanceSettings as unknown as DataSourceInstanceSettings<SQLOptions>, templateSrv);
    // Override plugin-ui@0.16.1's interpolateVariable so single-value strings escape embedded quotes (`'` -> `''`).
    this.interpolateVariable = (value, variable) => {
      if (typeof value === 'string') {
        return variable?.multi || variable?.includeAll
          ? this.getQueryModel().quoteLiteral(value)
          : escapeLiteral(value);
      }
      if (typeof value === 'number') {
        return value;
      }
      if (Array.isArray(value)) {
        return value.map((v) => this.getQueryModel().quoteLiteral(String(v))).join(',');
      }
      return value;
    };
    const user = instanceSettings.jsonData?.user;
    // Oracle's default schema is the connecting user's schema (unquoted names are upper case).
    // Kept separate from `this.dataset`: plugin-ui treats a preset dataset as the ONLY selectable
    // schema, which hides every other schema the read-only user can access.
    this.userSchema = user ? user.toUpperCase() : undefined;
    this.variables = new OracleVariableSupport(this);
  }

  getDefaultQuery(_app: CoreApp): Partial<SQLQuery> {
    return { editorMode: EditorMode.Builder, format: toWireFormat('table') } as unknown as Partial<SQLQuery>;
  }

  loadVersion(): Promise<number | undefined> {
    if (!this.versionPromise) {
      this.versionPromise = this.getResource<{ version?: string }>('version')
        .then((r) => {
          this.majorVersion = parseMajorVersion(r?.version);
          return this.majorVersion;
        })
        .catch(() => {
          this.versionPromise = undefined;
          return undefined;
        });
    }
    return this.versionPromise;
  }

  async fetchSchemas(): Promise<string[]> {
    return (await this.getResource<string[]>('schemas')) ?? [];
  }

  async fetchTables(schema?: string): Promise<string[]> {
    if (!schema) {
      return [];
    }
    return (await this.getResource<string[]>('tables', { schema })) ?? [];
  }

  fetchColumns(schema: string | undefined, table: string): Promise<ColumnInfo[]> {
    const s = schema || this.userSchema || '';
    const key = `${s}\u0000${table}`;
    let p = this.columnCache.get(key);
    if (!p) {
      p = this.getResource<ColumnInfo[]>('columns', { schema: s, table }).then((r) => r ?? []);
      p.catch(() => this.columnCache.delete(key));
      this.columnCache.set(key, p);
    }
    return p;
  }

  getDB(): DB {
    if (this.db !== undefined) {
      return this.db;
    }
    return {
      init: async () => {
        await this.loadVersion();
        return true;
      },
      datasets: () => this.fetchSchemas(),
      tables: (dataset?: string) => this.fetchTables(dataset),
      fields: async (query: SQLQuery): Promise<SQLSelectableValue[]> => {
        if (!query.table) {
          return [];
        }
        const cols = await this.fetchColumns(query.dataset, query.table);
        return cols.map((c) => ({
          label: c.name,
          value: quoteIdentifierIfNeeded(c.name),
          type: c.type,
          raqbFieldType: oracleTypeToRaqb(c.type),
        }));
      },
      validateQuery: (query: SQLQuery) => Promise.resolve({ query, error: '', isError: false, isValid: true }),
      dsID: () => this.id,
      lookup: async (path?: string) => {
        if (!path) {
          return (await this.fetchSchemas()).map((s) => ({ name: s, completion: quoteIdentifierIfNeeded(s) }));
        }
        return (await this.fetchTables(path)).map((t) => ({ name: t, completion: quoteIdentifierIfNeeded(t) }));
      },
      getSqlCompletionProvider: () =>
        getOracleCompletionProvider({
          schemas: () => this.fetchSchemas(),
          tables: (schema) => this.fetchTables(schema || this.userSchema),
          columns: (schema, table) => this.fetchColumns(schema, table),
        }),
      toRawSql: (query: SQLQuery) => toOracleRawSql(query, this.majorVersion),
      functions: () =>
        Promise.resolve(
          ORACLE_FUNCTIONS.filter((f) => AGGREGATES.includes(f.id)).map((f) => ({
            id: f.id,
            name: f.name,
            description: f.description,
          }))
        ),
      labels: new Map([['dataset', 'Schema']]),
    };
  }

  getQueryModel(target?: SQLQuery, templateSrv?: TemplateSrv, scopedVars?: ScopedVars): SqlQueryModel {
    const srv = templateSrv ?? this.templateSrv;
    return {
      interpolate: () => srv.replace(target?.rawSql ?? '', scopedVars, this.interpolateVariable),
      quoteLiteral,
    };
  }

  getResponseParser(): ResponseParser {
    return { transformMetricFindResponse: frameToMetricFindValues };
  }

  filterQuery(query: SQLQuery): boolean {
    return !query.hide && !!query.rawSql?.trim();
  }

  /** Preserve Oracle doubled single-quote escapes (`''`); plugin-ui@0.16.1's base `clean` strips `''` -> `'`. */
  clean(value: string): string {
    return value;
  }

  applyTemplateVariables(target: SQLQuery, scopedVars: ScopedVars): SQLQuery {
    const legacy = target as unknown as OracleQuery;
    const normalized: SQLQuery =
      !target.rawSql?.trim() && (legacy.o_sql?.trim() || legacy.o_parsed?.trim())
        ? { ...target, rawSql: legacy.o_sql?.trim() ? legacy.o_sql : legacy.o_parsed }
        : target;
    const q = super.applyTemplateVariables(normalized, scopedVars);
    return { ...q, format: toWireFormat(target.format) } as unknown as SQLQuery;
  }

  /** Uses the backend health check (the inherited SQL check runs `SELECT 1`, which is invalid in Oracle). */
  testDatasource() {
    return DataSourceWithBackend.prototype.testDatasource.call(this);
  }

  async metricFindQuery(
    query: string,
    options?: { range?: DataQueryRequest['range']; searchFilter?: string }
  ): Promise<MetricFindValue[]> {
    const scoped: ScopedVars = {};
    let sql = query;
    if (query.includes('__searchFilter')) {
      const filter = `${options?.searchFilter ?? ''}%`;
      scoped.__searchFilter = { value: filter, text: '' };
      sql = quoteBareSearchFilter(query, filter);
    }
    const rawSql = this.templateSrv.replace(sql, scoped, this.interpolateVariable);
    const frame = await this.runMeta(rawSql, 'tempvar', options?.range);
    return frameToMetricFindValues(frame);
  }

  async runSql<T extends object>(
    query: string,
    options?: { range?: DataQueryRequest['range']; refId?: string }
  ): Promise<DataFrameView<T>> {
    const frame = await this.runMeta(query, options?.refId ?? 'meta', options?.range);
    return new DataFrameView<T>(frame ?? { fields: [], length: 0 });
  }

  private runMeta(rawSql: string, refId: string, range?: DataQueryRequest['range']): Promise<DataFrame | undefined> {
    const queries = [{ refId, rawSql, format: 'table', datasource: this.getRef() }];
    // backendSrv cancels an in-flight request that shares a requestId. Variables load in parallel and all use
    // the same refId, so each call needs its own id or every variable but the last one is cancelled.
    const requestId = `${refId}-${++this.metaRequestSeq}`;
    return lastValueFrom(
      getBackendSrv()
        .fetch<BackendDataSourceResponse>({
          url: '/api/ds/query',
          method: 'POST',
          data: { from: range?.from.valueOf().toString(), to: range?.to.valueOf().toString(), queries },
          requestId,
        })
        .pipe(map((res) => toDataQueryResponse(res, queries as unknown as SQLQuery[]).data[0] as DataFrame | undefined))
    );
  }

  /** Runs variable queries (used by OracleVariableSupport). */
  runVariableQuery(request: DataQueryRequest<OracleQuery>): Observable<DataQueryResponse> {
    const target = request.targets[0];
    return new Observable<DataQueryResponse>((sub) => {
      this.metricFindQuery(target?.rawSql ?? '', { range: request.range })
        .then((data) => {
          sub.next({ data });
          sub.complete();
        })
        .catch((e) => sub.error(e));
    });
  }
}
