import React from 'react';
import { render, screen, act, fireEvent } from '@testing-library/react';
import { PluginType } from '@grafana/data';
import { config } from '@grafana/runtime';
import AppConfig, { AppConfigProps } from './AppConfig';
import { testIds } from '../testIds';

const mockGet = jest.fn();
const mockFetch = jest.fn();

jest.mock('@grafana/runtime', () => ({
  ...jest.requireActual('@grafana/runtime'),
  getBackendSrv: () => ({
    get: mockGet,
    fetch: mockFetch,
  }),
}));

// Extract the settings payload the component POSTs on submit.
const submittedPayload = () => {
  const call = mockFetch.mock.calls.find((c) => String(c[0]?.url).endsWith('/settings'));
  if (!call) {
    throw new Error('settings POST was never issued');
  }
  return call[0].data as {
    jsonData: Record<string, unknown>;
    secureJsonData?: Record<string, unknown>;
  };
};

describe('Components/AppConfig', () => {
  let props: AppConfigProps;

  beforeEach(() => {
    jest.resetAllMocks();
    mockGet.mockResolvedValue([
      { uid: 'mimir', name: 'Mimir', type: 'prometheus', isDefault: true },
      { uid: 'tempo', name: 'Tempo', type: 'tempo', isDefault: true },
      { uid: 'loki', name: 'Loki', type: 'loki', isDefault: true },
    ]);
    // fetch returns undefined; lastValueFrom rejects and is swallowed by the
    // component's catch, so window.location.reload is never reached in tests.
    mockFetch.mockReturnValue(undefined);
    jest.spyOn(console, 'error').mockImplementation(() => {});

    props = {
      plugin: {
        meta: {
          id: 'nais-apm-app',
          name: 'Nais APM',
          type: PluginType.app,
          enabled: true,
          jsonData: {
            metricsDataSource: { uid: 'mimir', type: 'prometheus' },
            tracesDataSource: { uid: 'tempo', type: 'tempo' },
            logsDataSource: { uid: 'loki', type: 'loki' },
          },
        },
      },
      query: {},
    } as unknown as AppConfigProps;
  });

  test('renders data source and detection fieldsets', async () => {
    const plugin = { meta: { ...props.plugin.meta, enabled: true } };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });

    expect(screen.queryByRole('group', { name: /data sources/i })).toBeInTheDocument();
    expect(screen.queryByRole('group', { name: /detection & overrides/i })).toBeInTheDocument();
    expect(screen.queryByTestId(testIds.appConfig.submit)).toBeInTheDocument();
  });

  test('updates deployment environment label without synthetic event errors', async () => {
    const plugin = { meta: { ...props.plugin.meta, enabled: true } };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });

    const input = screen.getByPlaceholderText('k8s_cluster_name') as HTMLInputElement;

    await act(async () => {
      fireEvent.change(input, { target: { value: 'cluster' } });
    });

    expect(input.value).toBe('cluster');
  });

  test('renders the nais API fieldset and round-trips the URL into jsonData on submit', async () => {
    const plugin = { meta: { ...props.plugin.meta, enabled: true } };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });

    expect(screen.queryByRole('group', { name: /nais api/i })).toBeInTheDocument();

    const urlInput = screen.getByPlaceholderText(/graphql/i) as HTMLInputElement;
    await act(async () => {
      fireEvent.change(urlInput, { target: { value: 'https://console.example/graphql' } });
    });

    await act(async () => {
      fireEvent.click(screen.getByTestId(testIds.appConfig.submit));
    });

    const payload = submittedPayload();
    expect(payload.jsonData.naisApiUrl).toBe('https://console.example/graphql');
    // No secret was typed, so nothing secure should be sent.
    expect(payload.secureJsonData).toBeUndefined();
  });

  test('preserves and edits alert routing environment overrides', async () => {
    const plugin = {
      meta: {
        ...props.plugin.meta,
        jsonData: { ...props.plugin.meta.jsonData, alertRoutingEnvironments: { prod: 'prod-gcp' } },
      },
    };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });

    const routingInput = screen.getByPlaceholderText('e.g., prod-gcp') as HTMLInputElement;
    expect(routingInput.value).toBe('prod-gcp');

    await act(async () => {
      fireEvent.click(screen.getByTestId(testIds.appConfig.submit));
    });
    expect(submittedPayload().jsonData.alertRoutingEnvironments).toEqual({ prod: 'prod-gcp' });
  });

  test('auto-detects datasource overrides alongside routing-only environments', async () => {
    mockGet.mockResolvedValue([
      { uid: 'dev-tempo', name: 'dev-tempo', type: 'tempo', isDefault: false },
      { uid: 'prod-tempo', name: 'prod-tempo', type: 'tempo', isDefault: false },
    ]);
    const plugin = props.plugin;
    plugin.meta = {
      ...plugin.meta,
      jsonData: {
        ...plugin.meta.jsonData,
        alertRoutingEnvironments: { prod: 'prod-gcp', staging: 'staging-gcp' },
      },
    };

    await act(async () => {
      render(<AppConfig plugin={plugin} query={props.query} />);
    });
    await act(async () => {
      fireEvent.click(screen.getByTestId(testIds.appConfig.submit));
    });

    const { jsonData } = submittedPayload();
    expect(jsonData.tracesDataSource).toEqual({
      uid: 'tempo',
      type: 'tempo',
      byEnvironment: {
        dev: { uid: 'dev-tempo', type: 'tempo' },
        prod: { uid: 'prod-tempo', type: 'tempo' },
      },
    });
    expect(jsonData.alertRoutingEnvironments).toEqual({ prod: 'prod-gcp', staging: 'staging-gcp' });
  });

  test('does not auto-detect over existing datasource overrides', async () => {
    mockGet.mockResolvedValue([
      { uid: 'dev-tempo', name: 'dev-tempo', type: 'tempo', isDefault: false },
      { uid: 'prod-tempo', name: 'prod-tempo', type: 'tempo', isDefault: false },
    ]);
    const plugin = props.plugin;
    plugin.meta = {
      ...plugin.meta,
      jsonData: {
        ...plugin.meta.jsonData,
        tracesDataSource: {
          uid: 'tempo',
          type: 'tempo',
          byEnvironment: { prod: { uid: 'custom-prod-tempo', type: 'tempo' } },
        },
        alertRoutingEnvironments: { prod: 'prod-gcp' },
      },
    };

    await act(async () => {
      render(<AppConfig plugin={plugin} query={props.query} />);
    });
    await act(async () => {
      fireEvent.click(screen.getByTestId(testIds.appConfig.submit));
    });

    const { jsonData } = submittedPayload();
    expect(jsonData.tracesDataSource).toEqual({
      uid: 'tempo',
      type: 'tempo',
      byEnvironment: { prod: { uid: 'custom-prod-tempo', type: 'tempo' } },
    });
    expect(jsonData.alertRoutingEnvironments).toEqual({ prod: 'prod-gcp' });
  });

  test('saves the AI investigation key and settings', async () => {
    const plugin = { meta: { ...props.plugin.meta, enabled: true } };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });

    await act(async () => {
      fireEvent.change(screen.getByPlaceholderText('Anthropic API key'), { target: { value: 'sk-test' } });
      fireEvent.change(screen.getByPlaceholderText('claude-opus-5-5'), { target: { value: 'claude-sonnet-5-5' } });
      fireEvent.change(screen.getByPlaceholderText('12'), { target: { value: '8' } });
    });

    await act(async () => {
      fireEvent.click(screen.getByTestId(testIds.appConfig.submit));
    });

    const payload = submittedPayload();
    expect(payload.secureJsonData?.anthropicApiKey).toBe('sk-test');
    expect(payload.jsonData.investigation).toEqual({ model: 'claude-sonnet-5-5', maxRounds: 8 });
  });

  test('keeps the jsonData keys the form has no field for, and drops a field it clears', async () => {
    const plugin = {
      meta: {
        ...props.plugin.meta,
        enabled: true,
        jsonData: {
          ...props.plugin.meta.jsonData,
          naisApiUrl: 'https://console.example/graphql',
          queueBrokerSelectors: { prod: 'cluster="prod-eu"' },
          clusterSelectors: { prod: 'cluster="prod-eu"' },
          labelOverrides: { logsServiceNameLabel: 'app' },
        },
      },
    };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });
    await act(async () => {
      fireEvent.change(screen.getByDisplayValue('https://console.example/graphql'), { target: { value: '' } });
    });
    await act(async () => {
      fireEvent.click(screen.getByTestId(testIds.appConfig.submit));
    });

    const { jsonData } = submittedPayload();
    expect(jsonData.queueBrokerSelectors).toEqual({ prod: 'cluster="prod-eu"' });
    expect(jsonData.clusterSelectors).toEqual({ prod: 'cluster="prod-eu"' });
    expect(jsonData.labelOverrides).toEqual({ logsServiceNameLabel: 'app' });
    expect(jsonData.metricsDataSource).toEqual({ uid: 'mimir', type: 'prometheus' });
    // A field the form owns and the user emptied is still removed (undefined is not serialized).
    expect(jsonData.naisApiUrl).toBeUndefined();
  });

  test("links to Grafana pages under Grafana's sub-path", async () => {
    const before = config.appSubUrl;
    config.appSubUrl = '/grafana';
    try {
      await act(async () => {
        // @ts-ignore
        render(<AppConfig plugin={props.plugin} query={props.query} />);
      });
      expect(screen.getByRole('link', { name: 'service account' })).toHaveAttribute(
        'href',
        '/grafana/org/serviceaccounts'
      );
      expect(screen.getByRole('link', { name: 'Ops Status Board' })).toHaveAttribute(
        'href',
        '/grafana/a/nais-apm-app/ops'
      );
    } finally {
      config.appSubUrl = before;
    }
  });

  test('leaves investigation settings out when none are set', async () => {
    const plugin = { meta: { ...props.plugin.meta, enabled: true } };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });
    await act(async () => {
      fireEvent.click(screen.getByTestId(testIds.appConfig.submit));
    });

    const payload = submittedPayload();
    expect(payload.jsonData.investigation).toBeUndefined();
    expect(payload.secureJsonData?.anthropicApiKey).toBeUndefined();
  });

  test('sends the nais API token via secureJsonData only when a new value is entered', async () => {
    const plugin = { meta: { ...props.plugin.meta, enabled: true } };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });

    const tokenInput = screen.getByPlaceholderText('nais API token') as HTMLInputElement;
    await act(async () => {
      fireEvent.change(tokenInput, { target: { value: 'secret-token' } });
    });

    await act(async () => {
      fireEvent.click(screen.getByTestId(testIds.appConfig.submit));
    });

    const payload = submittedPayload();
    expect(payload.secureJsonData?.naisApiToken).toBe('secret-token');
    // The unrelated service-account token must not be sent.
    expect(payload.secureJsonData?.serviceAccountToken).toBeUndefined();
  });

  test('clears a configured service account token via reset + save (sends empty string)', async () => {
    const plugin = {
      meta: {
        ...props.plugin.meta,
        enabled: true,
        secureJsonFields: { serviceAccountToken: true },
      },
    };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });

    // A configured SecretInput renders a Reset button; clicking it signals intent
    // to clear the secret rather than leaving the stored value untouched.
    const resetButtons = screen.getAllByText('Reset');
    await act(async () => {
      fireEvent.click(resetButtons[0]);
    });

    await act(async () => {
      fireEvent.click(screen.getByTestId(testIds.appConfig.submit));
    });

    const payload = submittedPayload();
    // Explicit reset must send an empty string so Grafana overwrites/clears it.
    expect(payload.secureJsonData?.serviceAccountToken).toBe('');
    // The untouched nais token must not be sent at all.
    expect(payload.secureJsonData?.naisApiToken).toBeUndefined();
  });

  test('does not send a configured secret that was left untouched', async () => {
    const plugin = {
      meta: {
        ...props.plugin.meta,
        enabled: true,
        secureJsonFields: { serviceAccountToken: true, naisApiToken: true },
      },
    };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });

    await act(async () => {
      fireEvent.click(screen.getByTestId(testIds.appConfig.submit));
    });

    const payload = submittedPayload();
    // Nothing was touched, so no secure payload should be sent (secrets preserved).
    expect(payload.secureJsonData).toBeUndefined();
  });

  test('shows the nais API token as configured and round-trips a provisioned URL', async () => {
    const plugin = {
      meta: {
        ...props.plugin.meta,
        enabled: true,
        jsonData: { ...props.plugin.meta.jsonData, naisApiUrl: 'https://console.provisioned/graphql' },
        secureJsonFields: { naisApiToken: true },
      },
    };

    await act(async () => {
      // @ts-ignore
      render(<AppConfig plugin={plugin} query={props.query} />);
    });

    // SecretInput in its configured state renders a disabled "configured" field.
    expect(screen.getByDisplayValue('configured')).toBeInTheDocument();
    // The provisioned URL is read back from jsonData.
    expect(screen.getByDisplayValue('https://console.provisioned/graphql')).toBeInTheDocument();
  });
});
