import React from 'react';
import { act, render, screen, waitFor } from '@testing-library/react';
import { DataSourceInstanceSettings } from '@grafana/data';
import { SQLQuery } from '@grafana/plugin-ui';
import { TemplateSrv } from '@grafana/runtime';

import { CrimsonGateDataSource } from '../datasource';
import { OracleOptions, OracleQuery } from '../types';
import { QueryEditor } from './QueryEditor';
import { VariableQueryEditor } from './VariableQueryEditor';

function createTestDatasource(): CrimsonGateDataSource {
  const settings = {
    id: 1,
    uid: 'cg',
    type: 'crimsongate-datasource',
    name: 'CrimsonGate',
    jsonData: { user: 'GRAFANA_RO' },
    meta: {},
  } as unknown as DataSourceInstanceSettings<OracleOptions>;

  const templateSrv = {
    replace: (target?: string) => target ?? '',
    containsTemplate: () => false,
    getVariables: () => [],
    updateTimeRange: () => {},
  } as unknown as TemplateSrv;

  const ds = new CrimsonGateDataSource(settings, templateSrv);
  jest.spyOn(ds, 'loadVersion').mockResolvedValue(19);
  jest.spyOn(ds, 'fetchSchemas').mockResolvedValue(['CG_HR']);
  jest.spyOn(ds, 'fetchTables').mockResolvedValue(['EMPLOYEES']);
  jest.spyOn(ds, 'fetchColumns').mockResolvedValue([{ name: 'EMPLOYEE_ID', type: 'NUMBER' }]);
  return ds;
}

describe('QueryEditor & VariableQueryEditor (Grafana 10.4+ baseline)', () => {
  it('renders QueryEditor in builder mode and normalizes empty table SQL', async () => {
    const ds = createTestDatasource();
    const onChange = jest.fn();
    const onRunQuery = jest.fn();
    const query = {
      refId: 'A',
      editorMode: 'builder',
      dataset: 'CG_HR',
      table: 'EMPLOYEES',
      rawSql: '',
    } as unknown as SQLQuery;

    render(<QueryEditor datasource={ds} query={query} onChange={onChange} onRunQuery={onRunQuery} />);

    expect(screen.getByTestId('crimsongate-query-editor')).toBeInTheDocument();
    expect(await screen.findByRole('radio', { name: 'Builder' })).toBeChecked();
    expect(screen.getByRole('radio', { name: 'Code' })).toBeInTheDocument();

    await waitFor(() => {
      expect(onChange).toHaveBeenCalledWith(
        expect.objectContaining({
          rawSql: 'SELECT * FROM "CG_HR"."EMPLOYEES" FETCH FIRST 50 ROWS ONLY',
        })
      );
    });
  });

  it('renders VariableQueryEditor with legacy string query', async () => {
    const ds = createTestDatasource();
    const onChange = jest.fn();
    const onRunQuery = jest.fn();

    render(
      <VariableQueryEditor
        datasource={ds}
        query={'SELECT DEPARTMENT_NAME FROM CG_HR.DEPARTMENTS' as unknown as OracleQuery}
        onChange={onChange}
        onRunQuery={onRunQuery}
      />
    );

    expect(screen.getByTestId('crimsongate-variable-query')).toBeInTheDocument();
    expect(screen.getByText(/Return one column for values/i)).toBeInTheDocument();
    await act(async () => {
      await Promise.resolve();
    });
  });
});
