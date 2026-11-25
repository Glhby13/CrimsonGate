import { CustomVariableSupport, DataQueryRequest, DataQueryResponse } from '@grafana/data';
import { Observable } from 'rxjs';

import type { CrimsonGateDataSource } from './datasource';
import { VariableQueryEditor } from './components/VariableQueryEditor';
import { OracleQuery } from './types';
import { toVariableQuery } from './variableQuery';

export class OracleVariableSupport extends CustomVariableSupport<CrimsonGateDataSource, OracleQuery> {
  editor = VariableQueryEditor;

  constructor(private readonly datasource: CrimsonGateDataSource) {
    super();
  }

  query(request: DataQueryRequest<OracleQuery>): Observable<DataQueryResponse> {
    const targets = request.targets.map((t) => toVariableQuery(t as OracleQuery | string));
    return this.datasource.runVariableQuery({ ...request, targets });
  }
}
