import {
  ColumnDefinition,
  getStandardSQLCompletionProvider,
  LanguageCompletionProvider,
  LinkedToken,
  MacroType,
  SchemaDefinition,
  TableDefinition,
  TableIdentifier,
} from '@grafana/plugin-ui';

import { quoteIdentifierIfNeeded } from './oracle';

export const ORACLE_FUNCTIONS: Array<{ id: string; name: string; description?: string }> = [
  // aggregates
  { id: 'AVG', name: 'AVG', description: 'Average value' },
  { id: 'COUNT', name: 'COUNT', description: 'Number of rows' },
  { id: 'MAX', name: 'MAX', description: 'Maximum value' },
  { id: 'MIN', name: 'MIN', description: 'Minimum value' },
  { id: 'SUM', name: 'SUM', description: 'Sum of values' },
  { id: 'MEDIAN', name: 'MEDIAN', description: 'Median value' },
  { id: 'STDDEV', name: 'STDDEV', description: 'Sample standard deviation' },
  { id: 'VARIANCE', name: 'VARIANCE', description: 'Variance' },
  { id: 'LISTAGG', name: 'LISTAGG', description: 'Concatenate values within a group' },
  // conversion / null handling
  { id: 'NVL', name: 'NVL', description: 'Replace NULL with a value' },
  { id: 'NVL2', name: 'NVL2' },
  { id: 'COALESCE', name: 'COALESCE' },
  { id: 'DECODE', name: 'DECODE' },
  { id: 'CAST', name: 'CAST' },
  { id: 'TO_CHAR', name: 'TO_CHAR', description: 'Convert to string' },
  { id: 'TO_DATE', name: 'TO_DATE', description: 'Convert string to DATE' },
  { id: 'TO_TIMESTAMP', name: 'TO_TIMESTAMP' },
  { id: 'TO_TIMESTAMP_TZ', name: 'TO_TIMESTAMP_TZ' },
  { id: 'TO_NUMBER', name: 'TO_NUMBER' },
  // date / time
  { id: 'TRUNC', name: 'TRUNC', description: 'Truncate date or number' },
  { id: 'ROUND', name: 'ROUND' },
  { id: 'EXTRACT', name: 'EXTRACT' },
  { id: 'ADD_MONTHS', name: 'ADD_MONTHS' },
  { id: 'MONTHS_BETWEEN', name: 'MONTHS_BETWEEN' },
  { id: 'SYS_EXTRACT_UTC', name: 'SYS_EXTRACT_UTC' },
  { id: 'FROM_TZ', name: 'FROM_TZ' },
  { id: 'NUMTODSINTERVAL', name: 'NUMTODSINTERVAL' },
  { id: 'NUMTOYMINTERVAL', name: 'NUMTOYMINTERVAL' },
  // string
  { id: 'SUBSTR', name: 'SUBSTR' },
  { id: 'INSTR', name: 'INSTR' },
  { id: 'LENGTH', name: 'LENGTH' },
  { id: 'UPPER', name: 'UPPER' },
  { id: 'LOWER', name: 'LOWER' },
  { id: 'TRIM', name: 'TRIM' },
  { id: 'REPLACE', name: 'REPLACE' },
  { id: 'REGEXP_LIKE', name: 'REGEXP_LIKE' },
  { id: 'REGEXP_SUBSTR', name: 'REGEXP_SUBSTR' },
  // numeric
  { id: 'ABS', name: 'ABS' },
  { id: 'CEIL', name: 'CEIL' },
  { id: 'FLOOR', name: 'FLOOR' },
  { id: 'MOD', name: 'MOD' },
  { id: 'POWER', name: 'POWER' },
];

export const ORACLE_FUNCTIONS_NO_ARGS = ['SYSDATE', 'SYSTIMESTAMP', 'CURRENT_DATE', 'CURRENT_TIMESTAMP', 'ROWNUM'];

export const ORACLE_MACROS: Array<{ id: string; text: string; type: MacroType; args: string[]; description?: string }> =
  [
    {
      id: '$__timeFilter(dateColumn)',
      text: '$__timeFilter',
      type: MacroType.Filter,
      args: ['dateColumn'],
      description: 'Column BETWEEN dashboard time range',
    },
    {
      id: '$__timeFrom()',
      text: '$__timeFrom',
      type: MacroType.Value,
      args: [],
      description: 'Start of dashboard time range',
    },
    {
      id: '$__timeTo()',
      text: '$__timeTo',
      type: MacroType.Value,
      args: [],
      description: 'End of dashboard time range',
    },
    {
      id: '$__timeGroup(dateColumn, period)',
      text: '$__timeGroup',
      type: MacroType.Group,
      args: ['dateColumn', "'5m'"],
      description: 'Group timestamps into buckets; optional fill value as third argument',
    },
    {
      id: '$__timeGroupAlias(dateColumn, period)',
      text: '$__timeGroupAlias',
      type: MacroType.Group,
      args: ['dateColumn', "'5m'"],
      description: '$__timeGroup aliased as "time"',
    },
    {
      id: '$__unixEpochFilter(column)',
      text: '$__unixEpochFilter',
      type: MacroType.Filter,
      args: ['column'],
      description: 'Unix epoch (seconds) column in time range',
    },
    {
      id: '$__unixEpochFrom()',
      text: '$__unixEpochFrom',
      type: MacroType.Value,
      args: [],
      description: 'Start of range as Unix epoch seconds',
    },
    {
      id: '$__unixEpochTo()',
      text: '$__unixEpochTo',
      type: MacroType.Value,
      args: [],
      description: 'End of range as Unix epoch seconds',
    },
    {
      id: '$__unixEpochNanoFilter(column)',
      text: '$__unixEpochNanoFilter',
      type: MacroType.Filter,
      args: ['column'],
      description: 'Unix epoch (nanoseconds) column in time range',
    },
    {
      id: '$__unixEpochNanoFrom()',
      text: '$__unixEpochNanoFrom',
      type: MacroType.Value,
      args: [],
      description: 'Start of range as Unix epoch nanoseconds',
    },
    {
      id: '$__unixEpochNanoTo()',
      text: '$__unixEpochNanoTo',
      type: MacroType.Value,
      args: [],
      description: 'End of range as Unix epoch nanoseconds',
    },
    {
      id: '$__unixEpochGroup(column, period)',
      text: '$__unixEpochGroup',
      type: MacroType.Group,
      args: ['column', "'5m'"],
      description: 'Group Unix epoch seconds into buckets',
    },
    {
      id: '$__unixEpochGroupAlias(column, period)',
      text: '$__unixEpochGroupAlias',
      type: MacroType.Group,
      args: ['column', "'5m'"],
      description: '$__unixEpochGroup aliased as "time"',
    },
  ];

export interface CompletionSource {
  schemas: () => Promise<string[]>;
  tables: (schema?: string) => Promise<string[]>;
  columns: (schema: string | undefined, table: string) => Promise<Array<{ name: string; type: string }>>;
}

// Oracle folds unquoted identifiers to upper case; quoted ones keep their case.
const identifier = (s: string) =>
  s.startsWith('"') && s.endsWith('"') ? s.slice(1, -1).replace(/""/g, '"') : s.toUpperCase();

/** Parse "SCHEMA"."TABLE" / schema.table / "schema." tokens into an identifier. */
export function parseTableName(token: LinkedToken | null | undefined): TableIdentifier {
  const raw = token?.value ?? '';
  const parts = raw.match(/"(?:[^"]|"")*"|[^.]+/g) ?? [];
  const [first, second] = parts;
  if (first !== undefined && second !== undefined) {
    return { schema: identifier(first), table: identifier(second) };
  }
  if (first !== undefined && raw.endsWith('.')) {
    return { schema: identifier(first) }; // "HR." lists the tables of HR, not of the login user
  }
  return { table: first !== undefined ? identifier(first) : undefined };
}

const completionName = (n: string) => quoteIdentifierIfNeeded(n);

export function getOracleCompletionProvider(src: CompletionSource): LanguageCompletionProvider {
  return (monaco, language) => ({
    ...(language && getStandardSQLCompletionProvider(monaco, language)),
    triggerCharacters: ['.', ' ', '$', ',', '(', "'"],
    supportedFunctions: () => ORACLE_FUNCTIONS,
    supportedMacros: () => ORACLE_MACROS,
    schemas: {
      resolve: async (): Promise<SchemaDefinition[]> =>
        (await src.schemas()).map((s) => ({ name: s, completion: completionName(s) })),
    },
    tables: {
      resolve: async (id: TableIdentifier | null): Promise<TableDefinition[]> =>
        (await src.tables(id?.schema)).map((t) => ({ name: t, completion: completionName(t) })),
      parseName: parseTableName,
    },
    columns: {
      resolve: async (id?: TableIdentifier): Promise<ColumnDefinition[]> => {
        if (!id?.table) {
          return [];
        }
        const cols = await src.columns(id.schema, id.table);
        return cols.map((c) => ({ name: c.name, type: c.type, completion: completionName(c.name) }));
      },
    },
  });
}
