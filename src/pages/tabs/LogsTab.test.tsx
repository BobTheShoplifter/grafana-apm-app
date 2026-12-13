import React from 'react';
import { render, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { config } from '@grafana/runtime';
import { LogsTab } from './LogsTab';
import { otel } from '../../otelconfig';

/**
 * LogsTab builds its Scene inline, so @grafana/scenes is mocked to capture the
 * SceneQueryRunner query models — the load-bearing thing to verify is that
 * severity filtering compiles to a `detected_level` structured-metadata filter
 * (works on plain-text/logfmt logs) rather than a `| json | level=~"…"` filter
 * (silently drops every non-JSON log), not that a real logs panel renders in
 * jsdom.
 */

interface CapturedQuery {
  refId: string;
  datasource: { uid: string; type: string };
  queries: Array<Record<string, unknown>>;
}

const capturedRunners: CapturedQuery[] = [];

jest.mock('@grafana/scenes', () => {
  const panel = () => ({
    setTitle: () => panel(),
    setData: () => panel(),
    setOption: () => panel(),
    setCustomFieldConfig: () => panel(),
    build: () => ({}),
  });
  return {
    SceneTimeRange: jest.fn().mockImplementation((cfg: unknown) => cfg),
    SceneQueryRunner: jest.fn().mockImplementation((cfg: CapturedQuery) => {
      capturedRunners.push(cfg);
      return cfg;
    }),
    SceneDataTransformer: jest.fn().mockImplementation((cfg: unknown) => cfg),
    EmbeddedScene: jest.fn().mockImplementation((cfg: unknown) => ({ ...(cfg as object), Component: () => null })),
    SceneFlexLayout: jest.fn().mockImplementation((cfg: unknown) => cfg),
    SceneFlexItem: jest.fn().mockImplementation((cfg: unknown) => cfg),
    PanelBuilders: { timeseries: panel, logs: panel },
  };
});

jest.mock('../../utils/timeRange', () => ({
  useTimeRange: () => ({ fromMs: 1_000_000, toMs: 2_000_000 }),
}));

// PatternsPanel fetches its own data (log patterns API) — irrelevant to the
// severity-filter query model under test here, and would otherwise require
// mocking the analytics API/fetch shape too.
jest.mock('./logs/PatternsPanel', () => ({
  PatternsPanel: () => null,
}));

const renderTab = (search = '', options: { clusterFilter?: string; clusterLabel?: string } = {}) =>
  render(
    <MemoryRouter initialEntries={[`/${search}`]}>
      <LogsTab service="my-svc" namespace="team-a" logsUid="loki-uid" from="now-1h" to="now" {...options} />
    </MemoryRouter>
  );

function queryRunner(refId: string): CapturedQuery {
  const runner = capturedRunners.find((r) => r.queries[0]?.refId === refId);
  if (!runner) {
    throw new Error(`no captured query runner with refId ${refId}`);
  }
  return runner;
}

describe('LogsTab severity filter', () => {
  beforeEach(() => {
    capturedRunners.length = 0;
    global.fetch = jest
      .fn()
      .mockResolvedValue({ json: () => Promise.resolve({ data: [] }) }) as unknown as typeof fetch;
  });

  it('has no severity filter and no detected_level clause when nothing is selected', () => {
    renderTab();
    expect(queryRunner('A').queries[0].expr).not.toContain('detected_level');
    expect(queryRunner('volume').queries[0].expr).toBe(
      'sum by (detected_level) (count_over_time({service_name="my-svc", kind=""} [$__auto]))'
    );
  });

  it('filters the log query on detected_level (structured metadata) before the JSON parser, not on a body-parsed level field', () => {
    renderTab('?logSeverity=error');
    const expr = queryRunner('A').queries[0].expr as string;
    expect(expr).toContain('| detected_level=~"error"');
    expect(expr).not.toContain('| json | detected_level');
    expect(expr).not.toContain('level=~"error|ERROR|SEVERE"');
    // detected_level filter must come before the `| json` parse stage so
    // non-JSON (plain-text/logfmt) lines are still matched.
    expect(expr.indexOf('detected_level')).toBeLessThan(expr.indexOf('| json'));
  });

  it('filters the volume query on detected_level too, without needing its own json parser', () => {
    renderTab('?logSeverity=error,warn');
    const expr = queryRunner('volume').queries[0].expr as string;
    expect(expr).toBe(
      'sum by (detected_level) (count_over_time({service_name="my-svc", kind=""} | detected_level=~"error|warn" [$__auto]))'
    );
    expect(expr).not.toContain('json');
  });

  it('passes the selected severity values through unchanged (no hand-kept case-variant map)', () => {
    renderTab('?logSeverity=warn');
    const expr = queryRunner('A').queries[0].expr as string;
    expect(expr).toContain('detected_level=~"warn"');
    expect(expr).not.toContain('WARN');
  });

  it('uses the configured environment label for shared Loki log, volume and pod queries', () => {
    renderTab('', { clusterFilter: 'dev', clusterLabel: 'deployment_environment' });

    const logExpr = queryRunner('A').queries[0].expr as string;
    const volumeExpr = queryRunner('volume').queries[0].expr as string;
    expect(logExpr).toContain('{service_name="my-svc", deployment_environment="dev", kind=""}');
    expect(volumeExpr).toContain('{service_name="my-svc", deployment_environment="dev", kind=""}');
    expect(logExpr).not.toContain('k8s_cluster_name');
    expect(volumeExpr).not.toContain('k8s_cluster_name');

    const podUrl = (global.fetch as jest.Mock).mock.calls[0][0] as string;
    const podQuery = new URL(podUrl, 'http://localhost').searchParams.get('query');
    expect(podQuery).toBe('{service_name="my-svc", deployment_environment="dev"}');
  });
});

describe('LogsTab pod filter', () => {
  const lastRunner = (refId: string): CapturedQuery => {
    const runners = capturedRunners.filter((r) => r.queries[0]?.refId === refId);
    if (runners.length === 0) {
      throw new Error(`no captured query runner with refId ${refId}`);
    }
    return runners[runners.length - 1];
  };

  beforeEach(() => {
    capturedRunners.length = 0;
  });

  it('filters on k8s_pod_name when the service streams carry it', async () => {
    global.fetch = jest.fn((url: string) =>
      Promise.resolve({
        json: () => Promise.resolve({ data: url.includes('/label/k8s_pod_name/') ? ['api-1', 'api-2'] : [] }),
      })
    ) as unknown as typeof fetch;
    renderTab('?logPod=api-1');
    await waitFor(() => expect(lastRunner('A').queries[0].expr).toContain('k8s_pod_name="api-1"'));
  });

  it('falls back to the `pod` label that Alloy and Promtail attach', async () => {
    global.fetch = jest.fn((url: string) =>
      Promise.resolve({
        json: () => Promise.resolve({ data: url.includes('/label/pod/') ? ['api-1', 'api-2'] : [] }),
      })
    ) as unknown as typeof fetch;
    renderTab('?logPod=api-1');
    await waitFor(() => expect(lastRunner('A').queries[0].expr).toContain(', pod="api-1"'));
    expect(lastRunner('A').queries[0].expr).not.toContain('k8s_pod_name');
  });

  it('lists the pods of the picked window, not of the Loki default (the last 6h)', async () => {
    global.fetch = jest.fn(() =>
      Promise.resolve({ json: () => Promise.resolve({ data: [] }) })
    ) as unknown as typeof fetch;
    renderTab();
    await waitFor(() => expect(global.fetch).toHaveBeenCalled());
    const params = new URL((global.fetch as jest.Mock).mock.calls[0][0] as string, 'http://localhost').searchParams;
    expect(params.get('start')).toBe('1000000000000');
    expect(params.get('end')).toBe('2000000000000');
  });

  it("asks for the pods under Grafana's sub-path", async () => {
    const subUrl = config.appSubUrl;
    config.appSubUrl = '/grafana';
    try {
      global.fetch = jest.fn(() =>
        Promise.resolve({ json: () => Promise.resolve({ data: [] }) })
      ) as unknown as typeof fetch;
      renderTab();
      await waitFor(() => expect(global.fetch).toHaveBeenCalled());
      expect((global.fetch as jest.Mock).mock.calls[0][0]).toMatch(
        /^\/grafana\/api\/datasources\/proxy\/uid\/loki-uid\/loki\/api\/v1\/label\//
      );
    } finally {
      config.appSubUrl = subUrl;
    }
  });
});

describe('LogsTab environment scope', () => {
  beforeEach(() => {
    capturedRunners.length = 0;
    global.fetch = jest
      .fn()
      .mockResolvedValue({ json: () => Promise.resolve({ data: [] }) }) as unknown as typeof fetch;
  });

  const renderScoped = (deploymentEnvLabel?: string) =>
    render(
      <MemoryRouter>
        <LogsTab
          service="cdn"
          namespace="staging"
          logsUid="loki-uid"
          from="now-1h"
          to="now"
          clusterFilter="stagingk8s"
          clusterLabel={deploymentEnvLabel}
        />
      </MemoryRouter>
    );

  const drilldownFilters = (link: HTMLElement) =>
    new URLSearchParams((link.closest('a')?.getAttribute('href') ?? '').split('?')[1]).getAll('var-filters');

  it('scopes the queries, the pod list and the drilldown link with the configured environment label', async () => {
    const { getByText } = renderScoped('deployment_environment');

    // The built-in k8s_cluster_name matched nothing on a Loki that labels streams by
    // deployment_environment, and the tab showed no logs.
    expect(queryRunner('A').queries[0].expr).toContain('service_name="cdn", deployment_environment="stagingk8s"');
    await waitFor(() =>
      expect(decodeURIComponent((global.fetch as jest.Mock).mock.calls[0][0])).toContain(
        'deployment_environment="stagingk8s"'
      )
    );
    // The tab's own scope, without the namespace: a service_namespace filter matched nothing
    // on a Loki whose streams do not carry it.
    expect(drilldownFilters(getByText('Open in Logs Drilldown'))).toEqual([
      'service_name|=|cdn',
      'deployment_environment|=|stagingk8s',
    ]);
  });

  it('falls back to the built-in environment label when none is configured', () => {
    const { getByText } = renderScoped();
    const env = otel.labels.deploymentEnv;
    expect(queryRunner('A').queries[0].expr).toContain(`service_name="cdn", ${env}="stagingk8s"`);
    expect(drilldownFilters(getByText('Open in Logs Drilldown'))).toEqual([
      'service_name|=|cdn',
      `${env}|=|stagingk8s`,
    ]);
  });
});
