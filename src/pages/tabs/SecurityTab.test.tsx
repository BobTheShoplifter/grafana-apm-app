import React from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { SecurityTab } from './SecurityTab';
import { getServiceSecurity, SecurityImage, ServiceSecurityResponse } from '../../api/security';

jest.mock('../../api/security', () => ({
  ...jest.requireActual('../../api/security'),
  getServiceSecurity: jest.fn(),
}));

jest.mock('../../utils/timeRange', () => ({
  useTimeRange: () => ({ from: 'now-1h', to: 'now', fromMs: 1000, toMs: 3_601_000 }),
}));

const running: SecurityImage = {
  image: 'registry/shop/api:2',
  digest: 'sha256:aaaa',
  running: true,
  pods: 3,
  scanned: true,
  counts: { critical: 1, high: 4, medium: 9, low: 2, unknown: 0 },
  exposedSecrets: 0,
  fixable: 2,
};

function respond(over: Partial<ServiceSecurityResponse>) {
  (getServiceSecurity as jest.Mock).mockResolvedValue({
    sources: { vulnerabilities: true, cveDetail: true, runtimeEvents: true },
    images: [running],
    current: running,
    cves: [],
    trend: [],
    trendStep: 300,
    ...over,
  });
}

const renderTab = (namespace = 'shop') =>
  render(
    <MemoryRouter>
      <SecurityTab service="api" namespace={namespace} environment="prod" />
    </MemoryRouter>
  );

describe('SecurityTab', () => {
  beforeEach(() => jest.clearAllMocks());

  it('shows the running image, its counts, the CVEs and a fixable filter', async () => {
    respond({
      cves: [
        {
          id: 'CVE-2026-1',
          severity: 'Critical',
          package: 'jsonwebtoken',
          installed: '8.0.0',
          fixed: '9.0.0',
          score: 9.8,
          url: 'https://avd.aquasec.com/nvd/cve-2026-1',
          images: [running.image],
        },
        { id: 'CVE-2026-2', severity: 'High', package: 'lodash', installed: '4.17.0', images: [running.image] },
      ],
    });
    renderTab();
    expect(await screen.findByText('registry/shop/api:2')).toBeInTheDocument();
    expect(getServiceSecurity).toHaveBeenCalledWith('shop', 'api', 1000, 3_601_000, 'prod');
    expect(screen.getByText('3 pods')).toBeInTheDocument();
    expect(screen.getByText('2 of 5')).toBeInTheDocument();
    const table = screen.getByTestId('security-cves');
    expect(within(table).getByText('CVE-2026-1').closest('a')).toHaveAttribute(
      'href',
      'https://avd.aquasec.com/nvd/cve-2026-1'
    );
    expect(within(table).getByText('no fix yet')).toBeInTheDocument();
    // Medium and Low are counted but not listed: the per-CVE series was kept for the others only.
    expect(screen.getByText(/Medium and Low CVEs are counted above but not listed/)).toBeInTheDocument();

    fireEvent.click(screen.getByText('Fixable (1)'));
    expect(within(screen.getByTestId('security-cves')).queryByText('CVE-2026-2')).not.toBeInTheDocument();
  });

  it('marks the CVEs in packages the processes load, from their reports', async () => {
    respond({
      cves: [
        {
          id: 'CVE-2026-1',
          severity: 'High',
          package: 'undici',
          installed: '6.28.0',
          images: [running.image],
          loaded: true,
        },
        {
          id: 'CVE-2026-2',
          severity: 'High',
          package: 'tar',
          installed: '7.5.22',
          images: [running.image],
          loaded: false,
        },
        // An OS package: no process reports it, so it is neither loaded nor "not loaded".
        {
          id: 'CVE-2026-3',
          severity: 'High',
          package: 'libc6',
          packageType: 'debian',
          installed: '2.36-9',
          images: [running.image],
        },
      ],
      loaded: { count: 742, pods: 2, at: 1_700_000_000_000 },
    });
    renderTab();
    expect(await screen.findByText(/1 of 3 are in packages the service's processes load/)).toBeInTheDocument();
    expect(screen.getByText(/1 sit in the image without being loaded/)).toBeInTheDocument();
    const table = screen.getByTestId('security-cves');
    expect(within(table).getByText('Loaded')).toBeInTheDocument();
    expect(within(table).getAllByText('Not loaded')).toHaveLength(1);
    expect(within(table).getByTitle("OS packages are not in the processes' reports")).toBeInTheDocument();
    fireEvent.click(screen.getByText('Loaded at runtime (1)'));
    expect(within(screen.getByTestId('security-cves')).queryByText('CVE-2026-2')).not.toBeInTheDocument();
  });

  it('says where the CVE list comes from when the per-CVE metric is off', async () => {
    respond({ sources: { vulnerabilities: true, cveDetail: false, runtimeEvents: false } });
    renderTab();
    expect(await screen.findByText(/operator.metricsVulnIdEnabled/)).toBeInTheDocument();
    expect(screen.queryByTestId('security-runtime')).not.toBeInTheDocument();
  });

  it('lists the images of the window so a deploy can be compared with the one before', async () => {
    const old: SecurityImage = {
      ...running,
      image: 'registry/shop/api:1',
      digest: 'sha256:bbbb',
      running: false,
      pods: 0,
      counts: { critical: 3, high: 9, medium: 1, low: 0, unknown: 0 },
    };
    const gone: SecurityImage = {
      ...running,
      image: 'registry/shop/api:0',
      digest: 'sha256:cccc',
      running: false,
      scanned: false,
      counts: { critical: 0, high: 0, medium: 0, low: 0, unknown: 0 },
    };
    respond({ images: [running, old, gone] });
    renderTab();
    const table = await screen.findByTestId('security-images');
    const rows = within(table).getAllByRole('row').slice(1);
    expect(rows).toHaveLength(2);
    expect(within(rows[1]).getByText('registry/shop/api:1')).toBeInTheDocument();
    expect(within(rows[1]).getAllByRole('cell')[2]).toHaveTextContent('3');
    // The old image without a report is one line under the table, not a row.
    expect(screen.getByText(/1 older image ran in the window too/)).toBeInTheDocument();
  });

  it('shows the runtime rules with their priority and MITRE tags, and the events behind them', async () => {
    respond({
      runtime: {
        total: 3,
        rules: [
          {
            rule: 'Exec into app container',
            priority: 'Critical',
            count: 2,
            lastSeen: 1_700_000_000_000,
            pods: ['api-1'],
            tags: ['T1059', 'container', 'mitre_execution'],
          },
          { rule: 'Contact K8S API Server From Container', priority: 'Notice', count: 1 },
        ],
        events: [
          {
            time: 1_700_000_000_000,
            rule: 'Exec into app container',
            priority: 'Critical',
            pod: 'api-1',
            message: 'Exec into a container',
            fields: { process: 'sh', command: 'sh -c id', k8s_pod_name: 'api-1' },
          },
        ],
      },
    });
    renderTab();
    const rules = await screen.findByTestId('security-rules');
    expect(within(rules).getAllByRole('row')).toHaveLength(3);
    expect(within(rules).getByText('execution')).toBeInTheDocument();
    expect(within(rules).getByText('T1059')).toBeInTheDocument();
    expect(screen.getByText('Warning and above').previousSibling).toHaveTextContent('2');
    const events = screen.getByTestId('security-events');
    expect(within(events).getByText('sh -c id')).toBeInTheDocument();
    expect(within(events).queryByText('k8s_pod_name')).not.toBeInTheDocument();
  });

  it('says so when the service ran no pods with its container in the window', async () => {
    respond({ images: [], current: undefined, runtime: { total: 0, rules: [], events: [] } });
    renderTab();
    expect(await screen.findByText(/No pods with a container named/)).toBeInTheDocument();
    expect(screen.getByText(/No Falco events in the service/)).toBeInTheDocument();
  });

  it('keeps the previous answer dimmed with "Updating…" while a new range loads', async () => {
    respond({});
    const { rerender } = renderTab();
    await screen.findByText('registry/shop/api:2');
    expect(screen.queryByText(/Updating/)).not.toBeInTheDocument();
    (getServiceSecurity as jest.Mock).mockReturnValue(new Promise(() => {}));
    rerender(
      <MemoryRouter>
        <SecurityTab service="api" namespace="shop" environment="dev" />
      </MemoryRouter>
    );
    expect(await screen.findByText(/Updating/)).toBeInTheDocument();
    expect(screen.getByText('registry/shop/api:2')).toBeInTheDocument();
  });

  it('needs a namespace', () => {
    renderTab('');
    expect(screen.getByText('No namespace')).toBeInTheDocument();
  });

  it('names the parts a store did not answer', async () => {
    respond({ incomplete: ['runtime events'] });
    renderTab();
    expect(await screen.findByText(/No answer for: runtime events/)).toBeInTheDocument();
  });
});
