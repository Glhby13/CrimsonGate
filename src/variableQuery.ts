import { OracleQuery } from './types';

export const VARIABLE_REF_ID = 'OracleVariableQueryEditor-VariableQuery';

/** Normalise legacy string variable queries ("SELECT ...") into the query model. */
export function toVariableQuery(query: OracleQuery | string | undefined): OracleQuery {
  if (typeof query === 'string') {
    return { refId: VARIABLE_REF_ID, rawSql: query, format: 'table' };
  }
  return { refId: VARIABLE_REF_ID, format: 'table', ...query };
}
