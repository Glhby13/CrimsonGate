import React from 'react';
import { render, screen } from '@testing-library/react';
import { DataSourceSettings } from '@grafana/data';

import { ConfigEditor } from './ConfigEditor';
import { OracleOptions, OracleSecureJsonData } from '../types';

const baseOptions = (jsonData: OracleOptions = {}) =>
  ({
    id: 1,
    uid: 'cg',
    name: 'CrimsonGate',
    type: 'crimsongate-datasource',
    jsonData,
    secureJsonFields: {},
    secureJsonData: {},
  }) as unknown as DataSourceSettings<OracleOptions, OracleSecureJsonData>;

describe('ConfigEditor', () => {
  it('applies defaults on mount', () => {
    const onOptionsChange = jest.fn();
    render(<ConfigEditor options={baseOptions()} onOptionsChange={onOptionsChange} />);
    expect(onOptionsChange).toHaveBeenCalledTimes(1);
    expect(onOptionsChange.mock.calls[0][0].jsonData).toMatchObject({
      port: 1521,
      connectionType: 'serviceName',
      maxRows: 100000,
    });
  });

  it('shows service name fields by default', () => {
    render(<ConfigEditor options={baseOptions({ connectionType: 'serviceName' })} onOptionsChange={jest.fn()} />);
    expect(screen.getByLabelText('Host')).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Service name' })).toBeInTheDocument();
    expect(screen.queryByRole('textbox', { name: 'SID' })).not.toBeInTheDocument();
  });

  it('shows only the descriptor for TNS', () => {
    render(<ConfigEditor options={baseOptions({ connectionType: 'tns' })} onOptionsChange={jest.fn()} />);
    expect(screen.getByLabelText('TNS connect descriptor')).toBeInTheDocument();
    expect(screen.queryByLabelText('Host')).not.toBeInTheDocument();
  });

  it('shows a configured password as configured, not its value', () => {
    const options = { ...baseOptions({ user: 'u' }), secureJsonFields: { password: true } };
    render(<ConfigEditor options={options} onOptionsChange={jest.fn()} />);
    expect(screen.getByDisplayValue('configured')).toBeInTheDocument();
  });
});
