import { applyConfigDefaults, parseIntInput, validateConfig } from './config';
import { DEFAULT_OPTIONS } from './types';

describe('applyConfigDefaults', () => {
  it('fills all backend defaults', () => {
    expect(applyConfigDefaults({})).toEqual({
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
    });
    expect(applyConfigDefaults(undefined)).toEqual(DEFAULT_OPTIONS);
  });
  it('keeps explicit values, including zero', () => {
    const j = { ...DEFAULT_OPTIONS, port: 2484, maxOpenConns: 0, host: 'db' };
    expect(applyConfigDefaults(j)).toBe(j);
  });
});

describe('validateConfig', () => {
  const valid = { ...DEFAULT_OPTIONS, host: 'db.example.com', serviceName: 'ORCLPDB1', user: 'grafana' };
  it('accepts a valid service name config', () => {
    expect(validateConfig(valid)).toEqual({});
  });
  it('requires fields per connection type', () => {
    expect(validateConfig({ ...valid, serviceName: '' }).serviceName).toBeDefined();
    expect(validateConfig({ ...valid, connectionType: 'sid' }).sid).toBeDefined();
    const tns = validateConfig({ connectionType: 'tns', user: 'u' });
    expect(tns.tnsDescriptor).toBeDefined();
    expect(tns.host).toBeUndefined();
  });
  it('validates host, port and pool numbers', () => {
    expect(validateConfig({ ...valid, host: 'tcp://db' }).host).toBeDefined();
    expect(validateConfig({ ...valid, port: 70000 }).port).toBeDefined();
    expect(validateConfig({ ...valid, maxIdleConns: 20 }).maxIdleConns).toBe('Cannot exceed max open connections');
    expect(validateConfig({ ...valid, maxRows: 0 }).maxRows).toBeDefined();
    expect(validateConfig({ ...valid, user: '' }).user).toBeDefined();
  });
  it('parses numeric inputs', () => {
    expect(parseIntInput('')).toBeUndefined();
    expect(parseIntInput('42')).toBe(42);
    expect(parseIntInput('x')).toBeNaN();
  });
});
