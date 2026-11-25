import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { QueryEditorProps } from '@grafana/data';
import { SQLOptions, SQLQuery, SqlQueryEditor } from '@grafana/plugin-ui';

import type { CrimsonGateDataSource } from '../datasource';
import { toEditorFormat, toWireFormat } from '../sql/oracle';

export type Props = QueryEditorProps<CrimsonGateDataSource, SQLQuery, SQLOptions>;

/**
 * Wraps plugin-ui's SqlQueryEditor. The editor works with plugin-ui's numeric QueryFormat,
 * while the stored query (dashboards, alerting) uses the backend's "table" / "time_series" strings.
 */
export function QueryEditor(props: Props) {
  const { datasource, query, onChange } = props;
  const [, setVersion] = useState<number | undefined>(datasource.majorVersion);

  useEffect(() => {
    let active = true;
    datasource.loadVersion().then((v) => {
      if (active) {
        setVersion(v);
      }
    });
    return () => {
      active = false;
    };
  }, [datasource]);

  const editorQuery = useMemo<SQLQuery>(
    () => ({ ...query, format: query.format === undefined ? undefined : toEditorFormat(query.format) }),
    [query]
  );

  const onEditorChange = useCallback(
    (q: SQLQuery) => {
      onChange({ ...q, format: toWireFormat(q.format) } as unknown as SQLQuery);
    },
    [onChange]
  );

  return (
    <div aria-label="CrimsonGate query editor" data-testid="crimsongate-query-editor">
      <SqlQueryEditor {...props} query={editorQuery} onChange={onEditorChange} language="plsql" />
    </div>
  );
}
