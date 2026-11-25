import { DEFAULT_OPTIONS, OracleOptions } from './types';

/** Fill unset jsonData fields with backend defaults. Returns the same object when nothing changes. */
export function applyConfigDefaults(jsonData: OracleOptions | undefined): OracleOptions {
  const current = jsonData ?? {};
  let changed = jsonData === undefined;
  const next: OracleOptions = { ...current };
  (Object.keys(DEFAULT_OPTIONS) as Array<keyof typeof DEFAULT_OPTIONS>).forEach((key) => {
    if (next[key] === undefined || next[key] === null || (next[key] as unknown) === '') {
      (next as Record<string, unknown>)[key] = DEFAULT_OPTIONS[key];
      changed = true;
    }
  });
  return changed ? next : current;
}

export type ConfigErrors = Partial<Record<keyof OracleOptions, string>>;

const isPositiveInt = (v: unknown) => Number.isInteger(v) && (v as number) > 0;
const isNonNegativeInt = (v: unknown) => Number.isInteger(v) && (v as number) >= 0;

/** Client-side validation; the backend performs the authoritative checks. */
export function validateConfig(j: OracleOptions): ConfigErrors {
  const errors: ConfigErrors = {};
  const type = j.connectionType ?? DEFAULT_OPTIONS.connectionType;
  if (type !== 'tns') {
    if (!j.host?.trim()) {
      errors.host = 'Host is required';
    } else if (/[\s/]/.test(j.host.trim())) {
      errors.host = 'Enter a host name or IP address only (no protocol or path)';
    }
    const port = j.port ?? DEFAULT_OPTIONS.port;
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      errors.port = 'Port must be between 1 and 65535';
    }
  }
  if (type === 'serviceName' && !j.serviceName?.trim()) {
    errors.serviceName = 'Service name is required';
  }
  if (type === 'sid' && !j.sid?.trim()) {
    errors.sid = 'SID is required';
  }
  if (type === 'tns' && !j.tnsDescriptor?.trim()) {
    errors.tnsDescriptor = 'TNS connect descriptor is required';
  }
  if (!j.user?.trim()) {
    errors.user = 'User is required';
  }
  if (j.maxOpenConns !== undefined && !isNonNegativeInt(j.maxOpenConns)) {
    errors.maxOpenConns = 'Must be a whole number (0 = unlimited)';
  }
  if (j.maxIdleConns !== undefined) {
    if (!isNonNegativeInt(j.maxIdleConns)) {
      errors.maxIdleConns = 'Must be a whole number';
    } else if (j.maxOpenConns && j.maxIdleConns > j.maxOpenConns) {
      errors.maxIdleConns = 'Cannot exceed max open connections';
    }
  }
  if (j.connMaxLifetimeSeconds !== undefined && !isNonNegativeInt(j.connMaxLifetimeSeconds)) {
    errors.connMaxLifetimeSeconds = 'Must be a whole number of seconds (0 = no limit)';
  }
  if (j.queryTimeoutSeconds !== undefined && !isPositiveInt(j.queryTimeoutSeconds)) {
    errors.queryTimeoutSeconds = 'Must be a positive whole number of seconds';
  }
  if (j.maxRows !== undefined && !isPositiveInt(j.maxRows)) {
    errors.maxRows = 'Must be a positive whole number';
  }
  return errors;
}

/** Parse a numeric input; empty input clears the value so defaults apply. */
export function parseIntInput(value: string): number | undefined {
  const t = value.trim();
  if (t === '') {
    return undefined;
  }
  const n = Number(t);
  return Number.isFinite(n) ? n : NaN;
}
