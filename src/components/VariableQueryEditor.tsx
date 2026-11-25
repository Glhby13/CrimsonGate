import React, { useCallback } from 'react';
import { QueryEditorProps } from '@grafana/data';
import { SQLEditor } from '@grafana/plugin-ui';
import { Field, Stack, Text } from '@grafana/ui';

import type { CrimsonGateDataSource } from '../datasource';
import { OracleQuery } from '../types';
import { toVariableQuery } from '../variableQuery';

type Props = QueryEditorProps<CrimsonGateDataSource, any, any, OracleQuery>;

export function VariableQueryEditor({ query, onChange, datasource }: Props) {
  const q = toVariableQuery(query as OracleQuery | string);
  const completionProvider = React.useMemo(() => datasource.getDB().getSqlCompletionProvider(), [datasource]);

  const onSqlChange = useCallback(
    (rawSql: string) => {
      if (rawSql !== q.rawSql) {
        onChange({ ...q, rawSql, editorMode: 'code' } as OracleQuery);
      }
    },
    [onChange, q]
  );

  return (
    <Stack direction="column" gap={1}>
      <Field
        label="Query"
        description={
          <Text variant="bodySmall" color="secondary">
            Return one column for values, or two columns named __text and __value. Use $__searchFilter for type-ahead
            filtering.
          </Text>
        }
      >
        <div aria-label="Variable query editor" data-testid="crimsongate-variable-query">
          <SQLEditor
            query={q.rawSql ?? ''}
            onBlur={onSqlChange}
            language={{ id: 'sql', completionProvider }}
            height={160}
          />
        </div>
      </Field>
    </Stack>
  );
}
