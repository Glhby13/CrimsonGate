import { DataSourcePlugin } from '@grafana/data';
import { SQLOptions, SQLQuery } from '@grafana/plugin-ui';

import { ConfigEditor } from './components/ConfigEditor';
import { QueryEditor } from './components/QueryEditor';
import { CrimsonGateDataSource } from './datasource';

export const plugin = new DataSourcePlugin<CrimsonGateDataSource, SQLQuery, SQLOptions>(CrimsonGateDataSource)
  // OracleOptions is a structural subset of the plugin-ui SQL options typing used by SqlDatasource.
  .setConfigEditor(ConfigEditor as unknown as React.ComponentType<any>)
  .setQueryEditor(QueryEditor);
