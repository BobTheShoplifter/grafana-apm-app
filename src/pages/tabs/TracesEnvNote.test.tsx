import React from 'react';
import { render, screen } from '@testing-library/react';
import { usePluginDatasources } from '../../utils/datasources';
import { TracesEnvNote } from './TracesEnvNote';

jest.mock('../../utils/datasources', () => ({ usePluginDatasources: jest.fn() }));

const ds = (isTracesEnvSpecific: boolean) =>
  (usePluginDatasources as jest.Mock).mockReturnValue({
    metricsUid: 'mimir',
    tracesUid: isTracesEnvSpecific ? 'prod-tempo' : 'tempo',
    logsUid: 'loki',
    isEnvSpecific: isTracesEnvSpecific,
    isLogsEnvSpecific: false,
    isTracesEnvSpecific,
  });

describe('TracesEnvNote', () => {
  it('says the traces are every environment when the picked one shares Tempo', () => {
    ds(false);
    render(<TracesEnvNote environment="prod" />);
    expect(screen.getByText('Traces from every environment')).toBeInTheDocument();
    expect(screen.getByText(/not only prod's/)).toBeInTheDocument();
    expect(usePluginDatasources).toHaveBeenCalledWith('prod');
  });

  it('stays out of the way when the environment has a Tempo of its own', () => {
    ds(true);
    const { container } = render(<TracesEnvNote environment="prod" />);
    expect(container).toBeEmptyDOMElement();
  });

  it('stays out of the way when no environment is picked', () => {
    ds(false);
    const { container } = render(<TracesEnvNote />);
    expect(container).toBeEmptyDOMElement();
  });
});
