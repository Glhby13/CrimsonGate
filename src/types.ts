import { DataSourceJsonData } from '@grafana/data';
import { SQLQuery } from '@grafana/plugin-ui';

export type ConnectionType = 'serviceName' | 'sid' | 'tns';
export type TLSMode = 'disable' | 'tcps' | 'tcps-skip-verify';
export type OutputMode = 'typed' | 'string';
export type FrameNameMode = 'refId' | 'response';

/** Non-sensitive settings stored in jsonData. Names are shared with pkg/models/settings.go. */
export interface OracleOptions extends DataSourceJsonData {
  host?: string;
  port?: number;
  connectionType?: ConnectionType;
  serviceName?: string;
  sid?: string;
  tnsDescriptor?: string;
  user?: string;
  tlsMode?: TLSMode;
  walletPath?: string;
  maxOpenConns?: number;
  maxIdleConns?: number;
  connMaxLifetimeSeconds?: number;
  queryTimeoutSeconds?: number;
  maxRows?: number;
  sessionTimeZone?: string;
  naiveTimeZone?: string;
  readOnly?: boolean;
  outputMode?: OutputMode;
  frameNameMode?: FrameNameMode;
  compatTimeRangeMacro?: boolean;
}

/** Sensitive settings, write-only from the frontend. */
export interface OracleSecureJsonData {
  password?: string;
  walletPassword?: string;
  tlsCACert?: string;
  tlsClientCert?: string;
  tlsClientKey?: string;
}

export type SecureKey = keyof OracleSecureJsonData;

/** Wire/storage format understood by the backend. */
export type OracleFormat = 'table' | 'time_series';

/**
 * Query as stored in dashboards and sent to the backend.
 * plugin-ui's SQLQuery uses a numeric QueryFormat; we store the backend's string form.
 */
export type OracleQuery = Omit<SQLQuery, 'format'> & {
  format?: OracleFormat;
  o_sql?: string;
  o_parsed?: string;
};

export interface ColumnInfo {
  name: string;
  type: string;
}

export const DEFAULT_OPTIONS: Required<
  Pick<
    OracleOptions,
    | 'port'
    | 'connectionType'
    | 'tlsMode'
    | 'maxOpenConns'
    | 'maxIdleConns'
    | 'connMaxLifetimeSeconds'
    | 'queryTimeoutSeconds'
    | 'maxRows'
    | 'readOnly'
    | 'outputMode'
    | 'frameNameMode'
    | 'compatTimeRangeMacro'
  >
> = {
  port: 1521,
  connectionType: 'serviceName',
  tlsMode: 'disable',
  maxOpenConns: 10,
  maxIdleConns: 2,
  connMaxLifetimeSeconds: 14400,
  queryTimeoutSeconds: 60,
  maxRows: 100000,
  readOnly: true,
  outputMode: 'typed',
  frameNameMode: 'refId',
  compatTimeRangeMacro: false,
};
