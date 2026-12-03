import React, { FormEvent, useEffect, useMemo, useState } from 'react';
import { DataSourcePluginOptionsEditorProps, SelectableValue } from '@grafana/data';
import { ConfigSection, ConfigSubSection, DataSourceDescription } from '@grafana/plugin-ui';
import {
  Alert,
  Divider,
  Field,
  Input,
  RadioButtonGroup,
  SecretInput,
  SecretTextArea,
  Switch,
  TextArea,
} from '@grafana/ui';

import { applyConfigDefaults, parseIntInput, validateConfig } from '../config';
import {
  ConnectionType,
  DEFAULT_OPTIONS,
  FrameNameMode,
  OracleOptions,
  OracleSecureJsonData,
  OutputMode,
  SecureKey,
  TLSMode,
} from '../types';

export type Props = DataSourcePluginOptionsEditorProps<OracleOptions, OracleSecureJsonData>;

const WIDTH = 40;

const CONNECTION_TYPES: Array<SelectableValue<ConnectionType>> = [
  {
    label: 'Service name',
    value: 'serviceName',
    description: 'Connect with host, port and service name (recommended)',
  },
  { label: 'SID', value: 'sid', description: 'Connect with host, port and Oracle SID (legacy)' },
  { label: 'TNS descriptor', value: 'tns', description: 'Provide a full (DESCRIPTION=...) connect descriptor' },
];

const TLS_MODES: Array<SelectableValue<TLSMode>> = [
  { label: 'Disabled', value: 'disable', description: 'Plain TCP' },
  { label: 'TCPS', value: 'tcps', description: 'TLS with server certificate verification' },
  {
    label: 'TCPS (skip verify)',
    value: 'tcps-skip-verify',
    description: 'TLS without verifying the server certificate — not for production',
  },
];

const OUTPUT_MODES: Array<SelectableValue<OutputMode>> = [
  { label: 'Typed (default)', value: 'typed', description: 'Native Grafana types and real nulls' },
  { label: 'String (compatibility)', value: 'string', description: 'All values as strings and (null) for nulls' },
];

const FRAME_NAME_MODES: Array<SelectableValue<FrameNameMode>> = [
  { label: 'Query RefID (default)', value: 'refId', description: 'Name each frame after its query RefID' },
  { label: 'Static "response"', value: 'response', description: 'Use a fixed frame name for legacy join transforms' },
];

export function ConfigEditor({ options, onOptionsChange }: Props) {
  const jsonData = options.jsonData;
  const secureJsonFields = options.secureJsonFields ?? {};
  const secureJsonData = (options.secureJsonData ?? {}) as OracleSecureJsonData;
  const [touched, setTouched] = useState<Partial<Record<keyof OracleOptions, boolean>>>({});

  // Apply backend defaults once, so the saved settings are explicit.
  useEffect(() => {
    const withDefaults = applyConfigDefaults(options.jsonData);
    if (withDefaults !== options.jsonData) {
      onOptionsChange({ ...options, jsonData: withDefaults });
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const errors = useMemo(() => validateConfig(jsonData ?? {}), [jsonData]);
  const errorFor = (key: keyof OracleOptions) => (touched[key] ? errors[key] : undefined);
  const touch = (key: keyof OracleOptions) => () => setTouched((t) => ({ ...t, [key]: true }));

  const setJson = <K extends keyof OracleOptions>(key: K, value: OracleOptions[K]) =>
    onOptionsChange({ ...options, jsonData: { ...options.jsonData, [key]: value } });

  const onText = (key: keyof OracleOptions) => (e: FormEvent<HTMLInputElement | HTMLTextAreaElement>) =>
    setJson(key, e.currentTarget.value as never);

  const onNumber = (key: keyof OracleOptions) => (e: FormEvent<HTMLInputElement>) =>
    setJson(key, parseIntInput(e.currentTarget.value) as never);

  const setSecret = (key: SecureKey) => (e: FormEvent<HTMLInputElement | HTMLTextAreaElement>) =>
    onOptionsChange({ ...options, secureJsonData: { ...secureJsonData, [key]: e.currentTarget.value } });

  const resetSecret = (key: SecureKey) => () =>
    onOptionsChange({
      ...options,
      secureJsonFields: { ...secureJsonFields, [key]: false },
      secureJsonData: { ...secureJsonData, [key]: '' },
    });

  const connectionType = jsonData.connectionType ?? DEFAULT_OPTIONS.connectionType;
  const tlsMode = jsonData.tlsMode ?? DEFAULT_OPTIONS.tlsMode;
  const numValue = (v?: number) => (v === undefined || Number.isNaN(v) ? '' : String(v));

  return (
    <>
      <DataSourceDescription
        dataSourceName="CrimsonGate"
        docsLink="https://github.com/Glhby13/CrimsonGate"
        hasRequiredFields={true}
      />
      <Divider />

      <ConfigSection title="Connection" description="How Grafana reaches the Oracle listener.">
        <Field label="Connection type" description="Choose how the database is addressed.">
          <RadioButtonGroup
            aria-label="Connection type"
            options={CONNECTION_TYPES}
            value={connectionType}
            onChange={(v) => setJson('connectionType', v)}
          />
        </Field>

        {connectionType !== 'tns' && (
          <>
            <Field
              label="Host"
              required
              invalid={!!errorFor('host')}
              error={errorFor('host')}
              description="Host name or IP address of the Oracle listener."
            >
              <Input
                id="crimsongate-host"
                aria-label="Host"
                width={WIDTH}
                value={jsonData.host ?? ''}
                placeholder="db.example.com"
                onChange={onText('host')}
                onBlur={touch('host')}
              />
            </Field>
            <Field
              label="Port"
              invalid={!!errorFor('port')}
              error={errorFor('port')}
              description="Listener port. Default 1521 (2484 is common for TCPS)."
            >
              <Input
                id="crimsongate-port"
                aria-label="Port"
                type="number"
                width={WIDTH / 2}
                value={numValue(jsonData.port)}
                placeholder={String(DEFAULT_OPTIONS.port)}
                onChange={onNumber('port')}
                onBlur={touch('port')}
              />
            </Field>
          </>
        )}

        {connectionType === 'serviceName' && (
          <Field
            label="Service name"
            required
            invalid={!!errorFor('serviceName')}
            error={errorFor('serviceName')}
            description="Database service, for example ORCLPDB1 or FREEPDB1."
          >
            <Input
              id="crimsongate-service-name"
              aria-label="Service name"
              width={WIDTH}
              value={jsonData.serviceName ?? ''}
              placeholder="ORCLPDB1"
              onChange={onText('serviceName')}
              onBlur={touch('serviceName')}
            />
          </Field>
        )}

        {connectionType === 'sid' && (
          <Field
            label="SID"
            required
            invalid={!!errorFor('sid')}
            error={errorFor('sid')}
            description="Oracle system identifier of the instance."
          >
            <Input
              id="crimsongate-sid"
              aria-label="SID"
              width={WIDTH}
              value={jsonData.sid ?? ''}
              placeholder="ORCL"
              onChange={onText('sid')}
              onBlur={touch('sid')}
            />
          </Field>
        )}

        {connectionType === 'tns' && (
          <Field
            label="TNS connect descriptor"
            required
            invalid={!!errorFor('tnsDescriptor')}
            error={errorFor('tnsDescriptor')}
            description="Full descriptor as in tnsnames.ora (without the alias). Host and port are taken from the descriptor."
          >
            <TextArea
              id="crimsongate-tns"
              aria-label="TNS connect descriptor"
              rows={5}
              value={jsonData.tnsDescriptor ?? ''}
              placeholder="(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=db.example.com)(PORT=1521))(CONNECT_DATA=(SERVICE_NAME=ORCLPDB1)))"
              onChange={onText('tnsDescriptor')}
              onBlur={touch('tnsDescriptor')}
            />
          </Field>
        )}
      </ConfigSection>

      <Divider />

      <ConfigSection
        title="Authentication"
        description="Database account used for all queries. Grant it read-only access."
      >
        <Field
          label="User"
          required
          invalid={!!errorFor('user')}
          error={errorFor('user')}
          description="Its schema is the default schema in the query editor."
        >
          <Input
            id="crimsongate-user"
            aria-label="User"
            width={WIDTH}
            value={jsonData.user ?? ''}
            placeholder="grafana_reader"
            autoComplete="off"
            onChange={onText('user')}
            onBlur={touch('user')}
          />
        </Field>
        <Field label="Password">
          <SecretInput
            id="crimsongate-password"
            aria-label="Password"
            width={WIDTH}
            placeholder="Password"
            autoComplete="new-password"
            isConfigured={!!secureJsonFields.password}
            value={secureJsonData.password ?? ''}
            onReset={resetSecret('password')}
            onChange={setSecret('password')}
          />
        </Field>
      </ConfigSection>

      <Divider />

      <ConfigSection
        title="TLS / TCPS"
        description="Encrypt the connection to Oracle. Use either PEM certificates or an Oracle wallet."
        isCollapsible
        isInitiallyOpen={tlsMode !== 'disable'}
      >
        <Field label="TLS mode">
          <RadioButtonGroup
            aria-label="TLS mode"
            options={TLS_MODES}
            value={tlsMode}
            onChange={(v) => setJson('tlsMode', v)}
          />
        </Field>
        {tlsMode === 'tcps-skip-verify' && (
          <Alert severity="warning" title="Server certificate is not verified">
            The connection is encrypted but vulnerable to man-in-the-middle attacks. Use TCPS with a CA certificate in
            production.
          </Alert>
        )}
        {tlsMode !== 'disable' && (
          <>
            <ConfigSubSection title="Certificates (PEM)" description="Leave empty to use the system trust store.">
              <Field label="CA certificate" description="PEM CA bundle used to verify the server certificate.">
                <SecretTextArea
                  id="crimsongate-tls-ca"
                  aria-label="CA certificate"
                  rows={5}
                  cols={60}
                  placeholder="-----BEGIN CERTIFICATE-----"
                  isConfigured={!!secureJsonFields.tlsCACert}
                  onReset={resetSecret('tlsCACert')}
                  onChange={setSecret('tlsCACert')}
                />
              </Field>
              <Field label="Client certificate" description="Only for mutual TLS.">
                <SecretTextArea
                  id="crimsongate-tls-client-cert"
                  aria-label="Client certificate"
                  rows={5}
                  cols={60}
                  placeholder="-----BEGIN CERTIFICATE-----"
                  isConfigured={!!secureJsonFields.tlsClientCert}
                  onReset={resetSecret('tlsClientCert')}
                  onChange={setSecret('tlsClientCert')}
                />
              </Field>
              <Field label="Client key" description="Only for mutual TLS.">
                <SecretTextArea
                  id="crimsongate-tls-client-key"
                  aria-label="Client key"
                  rows={5}
                  cols={60}
                  placeholder="-----BEGIN PRIVATE KEY-----"
                  isConfigured={!!secureJsonFields.tlsClientKey}
                  onReset={resetSecret('tlsClientKey')}
                  onChange={setSecret('tlsClientKey')}
                />
              </Field>
            </ConfigSubSection>
            <ConfigSubSection title="Oracle wallet" description="Alternative to PEM certificates.">
              <Field
                label="Wallet path"
                description="Directory on the Grafana server containing ewallet.p12 / cwallet.sso."
              >
                <Input
                  id="crimsongate-wallet-path"
                  aria-label="Wallet path"
                  width={WIDTH}
                  value={jsonData.walletPath ?? ''}
                  placeholder="/var/lib/grafana/oracle-wallet"
                  onChange={onText('walletPath')}
                />
              </Field>
              <Field label="Wallet password" description="Not needed for auto-login (cwallet.sso) wallets.">
                <SecretInput
                  id="crimsongate-wallet-password"
                  aria-label="Wallet password"
                  width={WIDTH}
                  autoComplete="new-password"
                  isConfigured={!!secureJsonFields.walletPassword}
                  value={secureJsonData.walletPassword ?? ''}
                  onReset={resetSecret('walletPassword')}
                  onChange={setSecret('walletPassword')}
                />
              </Field>
            </ConfigSubSection>
          </>
        )}
      </ConfigSection>

      <Divider />

      <ConfigSection
        title="Additional settings"
        description="Connection pool, timeouts and session options."
        isCollapsible
        isInitiallyOpen={false}
      >
        <ConfigSubSection title="Connection limits">
          <Field
            label="Max open connections"
            invalid={!!errors.maxOpenConns}
            error={errors.maxOpenConns}
            description="Maximum open connections to the database (0 = unlimited)."
          >
            <Input
              id="crimsongate-max-open"
              aria-label="Max open connections"
              type="number"
              width={WIDTH / 2}
              value={numValue(jsonData.maxOpenConns)}
              placeholder={String(DEFAULT_OPTIONS.maxOpenConns)}
              onChange={onNumber('maxOpenConns')}
            />
          </Field>
          <Field
            label="Max idle connections"
            invalid={!!errors.maxIdleConns}
            error={errors.maxIdleConns}
            description="Idle connections kept in the pool."
          >
            <Input
              id="crimsongate-max-idle"
              aria-label="Max idle connections"
              type="number"
              width={WIDTH / 2}
              value={numValue(jsonData.maxIdleConns)}
              placeholder={String(DEFAULT_OPTIONS.maxIdleConns)}
              onChange={onNumber('maxIdleConns')}
            />
          </Field>
          <Field
            label="Max connection lifetime (seconds)"
            invalid={!!errors.connMaxLifetimeSeconds}
            error={errors.connMaxLifetimeSeconds}
            description="Connections older than this are recycled (0 = forever)."
          >
            <Input
              id="crimsongate-max-lifetime"
              aria-label="Max connection lifetime"
              type="number"
              width={WIDTH / 2}
              value={numValue(jsonData.connMaxLifetimeSeconds)}
              placeholder={String(DEFAULT_OPTIONS.connMaxLifetimeSeconds)}
              onChange={onNumber('connMaxLifetimeSeconds')}
            />
          </Field>
        </ConfigSubSection>
        <ConfigSubSection title="Query limits">
          <Field
            label="Query timeout (seconds)"
            invalid={!!errors.queryTimeoutSeconds}
            error={errors.queryTimeoutSeconds}
            description="Queries running longer are cancelled."
          >
            <Input
              id="crimsongate-query-timeout"
              aria-label="Query timeout"
              type="number"
              width={WIDTH / 2}
              value={numValue(jsonData.queryTimeoutSeconds)}
              placeholder={String(DEFAULT_OPTIONS.queryTimeoutSeconds)}
              onChange={onNumber('queryTimeoutSeconds')}
            />
          </Field>
          <Field
            label="Max rows"
            invalid={!!errors.maxRows}
            error={errors.maxRows}
            description="Result sets are truncated after this many rows."
          >
            <Input
              id="crimsongate-max-rows"
              aria-label="Max rows"
              type="number"
              width={WIDTH / 2}
              value={numValue(jsonData.maxRows)}
              placeholder={String(DEFAULT_OPTIONS.maxRows)}
              onChange={onNumber('maxRows')}
            />
          </Field>
        </ConfigSubSection>
        <ConfigSubSection title="Session">
          <Field
            label="Session time zone"
            description="ALTER SESSION SET TIME_ZONE value, e.g. UTC, +07:00 or Asia/Jakarta. Empty keeps the database default."
          >
            <Input
              id="crimsongate-session-tz"
              aria-label="Session time zone"
              width={WIDTH / 2}
              value={jsonData.sessionTimeZone ?? ''}
              placeholder="UTC"
              onChange={onText('sessionTimeZone')}
            />
          </Field>
          <Field
            label="Naive DATE/TIMESTAMP time zone"
            description="Interpret timezone-naive DATE and TIMESTAMP result columns in this zone (e.g. Asia/Jakarta or +07:00). Does not shift $__timeFilter predicates. Empty keeps UTC."
          >
            <Input
              id="crimsongate-naive-tz"
              aria-label="Naive DATE/TIMESTAMP time zone"
              width={WIDTH / 2}
              value={jsonData.naiveTimeZone ?? ''}
              placeholder="UTC"
              onChange={onText('naiveTimeZone')}
            />
          </Field>
        </ConfigSubSection>
        <ConfigSubSection title="Safety & compatibility">
          <Field
            label="Read-only SQL guard"
            description="Reject non-SELECT/WITH statements and multi-statement queries before sending them to Oracle."
          >
            <Switch
              id="crimsongate-read-only"
              aria-label="Read-only SQL guard"
              value={jsonData.readOnly ?? DEFAULT_OPTIONS.readOnly}
              onChange={(e) => setJson('readOnly', e.currentTarget.checked)}
            />
          </Field>
          <Field
            label="Output mode"
            description="Typed mode returns native numbers/timestamps/nulls. String mode formats every column as text for legacy dashboards."
          >
            <RadioButtonGroup
              aria-label="Output mode"
              options={OUTPUT_MODES}
              value={jsonData.outputMode ?? DEFAULT_OPTIONS.outputMode}
              onChange={(v) => setJson('outputMode', v)}
            />
          </Field>
          <Field
            label="Frame name"
            description="Controls the DataFrame name used by joinByField and downstream transforms."
          >
            <RadioButtonGroup
              aria-label="Frame name"
              options={FRAME_NAME_MODES}
              value={jsonData.frameNameMode ?? DEFAULT_OPTIONS.frameNameMode}
              onChange={(v) => setJson('frameNameMode', v)}
            />
          </Field>
          <Field
            label="Expand bare $__from / $__to"
            description="Expand bare $__from and $__to tokens into Oracle TIMESTAMP expressions for legacy queries."
          >
            <Switch
              id="crimsongate-compat-time-macro"
              aria-label="Expand bare $__from / $__to"
              value={jsonData.compatTimeRangeMacro ?? DEFAULT_OPTIONS.compatTimeRangeMacro}
              onChange={(e) => setJson('compatTimeRangeMacro', e.currentTarget.checked)}
            />
          </Field>
        </ConfigSubSection>
      </ConfigSection>
    </>
  );
}
