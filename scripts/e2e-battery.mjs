#!/usr/bin/env node
// End-to-end API battery for CrimsonGate against a running Grafana + Oracle demo stack
// (docker compose --profile oracle-free up -d, with the demo schema from testdata/oracle).
//
//   GRAFANA_URL=http://127.0.0.1:3000 [DS_UID=<uid>] node scripts/e2e-battery.mjs
//
// It sends queries through Grafana's /api/ds/query (the same path dashboards and alert rules use)
// and checks behaviour that unit tests with mocks cannot: real Oracle types, macros, the read-only
// guard, error messages, truncation and concurrency. It never prints credentials. Exit code 1 on failure.
// Needs Node 20+ (global fetch). Auth: anonymous Admin (the compose stack default) or GRAFANA_TOKEN.

const GRAFANA = (process.env.GRAFANA_URL || 'http://127.0.0.1:3000').replace(/\/$/, '');
const headers = { 'Content-Type': 'application/json' };
if (process.env.GRAFANA_TOKEN) {
  headers.Authorization = `Bearer ${process.env.GRAFANA_TOKEN}`;
}

async function api(path, init) {
  const res = await fetch(GRAFANA + path, { headers, ...init });
  const text = await res.text();
  try {
    return { status: res.status, json: JSON.parse(text) };
  } catch {
    return { status: res.status, json: { raw: text.slice(0, 200) } };
  }
}

async function findDatasource() {
  if (process.env.DS_UID) {
    return process.env.DS_UID;
  }
  const { json } = await api('/api/datasources');
  const ds = (Array.isArray(json) ? json : []).find((d) => d.type === 'crimsongate-datasource');
  if (!ds) {
    throw new Error('no crimsongate-datasource found; set DS_UID');
  }
  return ds.uid;
}

const DS = await findDatasource();
// The demo data is generated relative to load time, so query a wide window by default.
const FROM = process.env.FROM || 'now-60d';
const TO = process.env.TO || 'now';

async function run(sql, format = 'table', extra = {}) {
  const body = {
    queries: [{ refId: 'A', datasource: { type: 'crimsongate-datasource', uid: DS }, rawSql: sql, format, ...extra }],
    from: FROM,
    to: TO,
  };
  const { json } = await api('/api/ds/query', { method: 'POST', body: JSON.stringify(body) });
  const a = json.results?.A ?? {};
  const frame = a.frames?.[0];
  return {
    error: a.error,
    fields: frame?.schema?.fields ?? [],
    cols: frame?.data?.values ?? [],
    rows: frame?.data?.values?.[0]?.length ?? 0,
    notices: frame?.schema?.meta?.notices ?? [],
  };
}

const results = [];
function check(name, ok, detail = '') {
  results.push({ name, ok, detail });
  console.log(`${ok ? 'PASS' : 'FAIL'}  ${name}${ok ? '' : `  -> ${detail}`}`);
}
const typeOf = (r, i) => r.fields[i]?.type;

// --- read-only guard -------------------------------------------------------------------------
for (const [name, sql, expect] of [
  ['guard: DELETE', 'DELETE FROM cg_sales.orders', 'only SELECT or WITH'],
  ['guard: PL/SQL block', 'BEGIN NULL; END;', 'only SELECT or WITH'],
  ['guard: stacked statements', 'SELECT 1 FROM dual; DROP TABLE x', 'multiple SQL statements'],
  ['guard: FOR UPDATE', 'SELECT * FROM cg_sales.orders FOR UPDATE', 'FOR UPDATE'],
  ['guard: FOR /*c*/ UPDATE', 'SELECT * FROM cg_sales.orders FOR /*c*/ UPDATE', 'FOR UPDATE'],
  ['guard: DML hidden after comment', '/* SELECT */ DELETE FROM cg_sales.orders', 'only SELECT or WITH'],
]) {
  const r = await run(sql);
  check(name, !!r.error && r.error.includes(expect), r.error || 'no error');
}
{
  const r = await run('select 1 as x from dual;');
  check('guard: lower-case SELECT with trailing semicolon runs', !r.error && r.rows === 1, r.error);
}

// --- friendly, sanitized errors ----------------------------------------------------------------
for (const [name, sql, expect] of [
  ['error: missing table', 'SELECT * FROM nope.nope', 'ORA-00942'],
  ['error: bad column', 'SELECT nope FROM dual', 'ORA-00904'],
  ['error: empty IN ()', 'SELECT 1 FROM dual WHERE 1 IN ()', 'ORA-00936'],
  ['error: macro without parens', 'SELECT * FROM dual WHERE $__timeFilter', 'requires parentheses'],
]) {
  const r = await run(sql);
  check(name, !!r.error && r.error.includes(expect) && !/nope/i.test(r.error.replace(/ORA-\d+/g, '')), r.error || 'no error');
}

// --- types -------------------------------------------------------------------------------------
{
  const r = await run(
    `SELECT TO_BINARY_FLOAT(3.25) bf, BINARY_FLOAT_NAN n, BINARY_DOUBLE_INFINITY i, CAST(42 AS NUMBER(10)) i42,
            CAST(-9007199254740993 AS NUMBER(18)) big, 12345.678901 decv, SYSDATE d, SYSTIMESTAMP t,
            INTERVAL '2' DAY itv, '😀 héllo 中文' u, HEXTORAW('00FF') rawv, CAST(NULL AS NUMBER) nul FROM dual`
  );
  check('types: query ok', !r.error, r.error);
  check('types: BINARY_FLOAT/NaN/Inf stay numeric (regression: used to become strings)', [0, 1, 2].every((i) => typeOf(r, i) === 'number'), r.fields.map((f) => f.type).join(','));
  check('types: NUMBER(10) is numeric', typeOf(r, 3) === 'number');
  check('types: integer beyond 2^53 is an exact string', typeOf(r, 4) === 'string' && r.cols[4][0] === '-9007199254740993', JSON.stringify(r.cols[4]));
  check('types: DATE/TIMESTAMP are time fields', typeOf(r, 6) === 'time' && typeOf(r, 7) === 'time');
  check('types: unicode survives', r.cols[9]?.[0] === '😀 héllo 中文', r.cols[9]?.[0]);
  check('types: RAW is hex text', r.cols[10]?.[0] === 'hex:00ff', r.cols[10]?.[0]);
}
{
  const r = await run('SELECT * FROM dual WHERE 1 = 0');
  check('empty result keeps its columns', !r.error && r.rows === 0 && r.fields.length === 1);
}

// --- limits ------------------------------------------------------------------------------------
{
  const r = await run('SELECT level AS n FROM dual CONNECT BY level <= 1500000');
  check('maxRows truncation adds a notice and does not fail', !r.error && r.rows > 0 && r.notices.length > 0, r.error || `rows=${r.rows}`);
}

// --- macros and time series --------------------------------------------------------------------
{
  const r = await run('SELECT $__timeFrom() a, $__timeTo() b, $__unixEpochFrom() c, $__interval_ms d FROM dual');
  check('macros: timeFrom/timeTo/unixEpochFrom/interval_ms', !r.error && r.rows === 1 && typeOf(r, 0) === 'time' && typeOf(r, 2) === 'number', r.error);
}
{
  const sql = `SELECT $__timeGroupAlias(ts, 1h), host, AVG(cpu) cpu FROM CG_METRICS.SERVER_METRICS
               WHERE $__timeFilter(ts) GROUP BY $__timeGroup(ts, 1h), host ORDER BY 1`;
  const r = await run(sql, 'time_series');
  check('time_series: timeGroupAlias + long-to-wide', !r.error && r.fields.length >= 3 && typeOf(r, 0) === 'time', r.error || r.fields.length);
  const filled = await run(sql.replace('1h)', '1h, null)').replace('1h)', '1h, null)'), 'time_series');
  check('time_series: fill null', !filled.error, filled.error);
}
{
  const r = await run('SELECT 1700000000 AS "time", 5 AS v FROM dual', 'time_series');
  check('time_series: epoch seconds accepted', !r.error && r.rows === 1, r.error);
  const ms = await run('SELECT 1700000000000 AS "time", 5 AS v FROM dual', 'time_series');
  check('time_series: epoch milliseconds rejected with a clear error (regression: silent wrong date)', !!ms.error && ms.error.includes('out of range'), ms.error || 'accepted');
}
{
  const r = await run('SELECT ts AS "time", host FROM CG_METRICS.SERVER_METRICS', 'time_series');
  check('time_series without numeric values explains itself', !!r.error && r.error.includes('numeric'), r.error || 'no error');
}

// --- concurrency -------------------------------------------------------------------------------
{
  const t0 = Date.now();
  const burst = await Promise.all(Array.from({ length: 120 }, (_, i) => run(`SELECT ${i} AS n FROM dual`)));
  check(`concurrency: 120 parallel queries (${Date.now() - t0} ms)`, burst.every((r) => !r.error && r.rows === 1), burst.find((r) => r.error)?.error);
}
{
  const body = {
    queries: ['A', 'B', 'C', 'D'].map((refId) => ({ refId, datasource: { type: 'crimsongate-datasource', uid: DS }, rawSql: `SELECT '${refId}' AS id FROM dual`, format: 'table' })),
    from: FROM,
    to: TO,
  };
  const { json } = await api('/api/ds/query', { method: 'POST', body: JSON.stringify(body) });
  const ok = ['A', 'B', 'C', 'D'].every((id) => json.results?.[id]?.frames?.[0]?.data?.values?.[0]?.[0] === id);
  check('multi-query request returns every refId with its own data', ok, JSON.stringify(Object.keys(json.results ?? {})));
}

// --- resource endpoints ------------------------------------------------------------------------
{
  const get = async (p) => api(`/api/datasources/uid/${DS}/resources/${p}`);
  const schemas = await get('schemas');
  check('resources: schemas lists demo schemas', Array.isArray(schemas.json) && schemas.json.includes('CG_SALES'), JSON.stringify(schemas.json).slice(0, 100));
  const tables = await get('tables?schema=CG_SALES');
  check('resources: tables', Array.isArray(tables.json) && tables.json.includes('ORDERS'));
  const cols = await get('columns?schema=CG_SALES&table=ORDERS');
  check('resources: columns', Array.isArray(cols.json) && cols.json.some((c) => c.name === 'AMOUNT'));
  const inj = await get(`tables?schema=${encodeURIComponent("X' OR 1=1 --")}`);
  check('resources: injection attempt returns no tables (bind variables)', Array.isArray(inj.json) && inj.json.length === 0, JSON.stringify(inj.json).slice(0, 100));
  const unknown = await get('nope');
  check('resources: unknown path is a 404', unknown.status === 404 || unknown.json?.error, String(unknown.status));
}

const failed = results.filter((r) => !r.ok);
console.log(`\n${results.length - failed.length}/${results.length} checks passed`);
process.exit(failed.length ? 1 : 0);
