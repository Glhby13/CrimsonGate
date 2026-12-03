import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { QueryEditorProps } from '@grafana/data';
import { EditorMode, SQLOptions, SQLQuery, SqlQueryEditor } from '@grafana/plugin-ui';

import type { CrimsonGateDataSource } from '../datasource';
import { ensureBuilderRawSql, normalizeBuilderSql, toEditorFormat, toWireFormat } from '../sql/oracle';
import { OracleQuery } from '../types';

export type Props = QueryEditorProps<CrimsonGateDataSource, SQLQuery, SQLOptions>;

/**
 * Wraps plugin-ui's SqlQueryEditor. The editor works with plugin-ui's numeric QueryFormat,
 * while the stored query (dashboards, alerting) uses the backend's "table" / "time_series" strings.
 */
export function QueryEditor(props: Props) {
  const { datasource, query, onChange } = props;
  const [version, setVersion] = useState<number | undefined>(datasource.majorVersion);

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

  const editorQuery = useMemo<SQLQuery>(() => {
    const legacy = query as unknown as OracleQuery;
    const legacySql = !query.rawSql?.trim() ? (legacy.o_sql?.trim() ? legacy.o_sql : legacy.o_parsed) : undefined;
    return normalizeBuilderSql({
      ...query,
      ...(legacySql ? { rawSql: legacySql, editorMode: EditorMode.Code } : {}),
      format: query.format === undefined ? undefined : toEditorFormat(query.format),
    });
  }, [query]);

  const onEditorChange = useCallback(
    (q: SQLQuery) => {
      const built = ensureBuilderRawSql(q, datasource.majorVersion);
      onChange({ ...built, format: toWireFormat(built.format) } as unknown as SQLQuery);
    },
    [onChange, datasource]
  );

  // A query restored from a URL/dashboard with a table but empty SQL (e.g. saved by an older version).
  useEffect(() => {
    const built = ensureBuilderRawSql(query, version);
    if (built !== query) {
      onChange(built);
    }
  }, [query, version, onChange]);

  return (
    <div aria-label="CrimsonGate query editor" data-testid="crimsongate-query-editor">
      <SqlQueryEditor {...props} query={editorQuery} onChange={onEditorChange} language="plsql" />
    </div>
  );
}
