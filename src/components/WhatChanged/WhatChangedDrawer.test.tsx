import React from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { TrackedChangesResponse, getNamespaceChanges, getServiceChanges } from '../../api/whatChanged';
import { setChangeKindHidden } from '../../pages/endpoint/changeMarkers';
import { WhatChangedDrawer, parseChangesAt } from './WhatChangedDrawer';
import { ChangesBar } from './ChangesBar';

jest.mock('../../api/whatChanged', () => ({
  ...jest.requireActual('../../api/whatChanged'),
  getServiceChanges: jest.fn(),
  getNamespaceChanges: jest.fn(),
}));

const at = Date.UTC(2023, 10, 14, 22, 30);
const sec = at / 1000;

const response: TrackedChangesResponse = {
  from: sec - 1800,
  to: sec + 1800,
  step: 60,
  changes: [
    {
      time: sec - 1200,
      kind: 'deploy',
      scope: 'service',
      title: 'Deploy 1.4.3',
      detail: 'New ReplicaSet checkout-7d9f8, replacing 1.4.2.',
      severity: 'info',
      source: 'replicasets',
      object: 'checkout-7d9f8',
      workload: 'checkout',
    },
    {
      time: sec - 120,
      approx: 60,
      kind: 'restart',
      scope: 'service',
      title: 'Restarted: OOMKilled',
      detail: 'Last termination: exit code 137.',
      severity: 'critical',
      source: 'kube-state-metrics',
      object: 'checkout-7d9f8-abcde',
      workload: 'checkout',
    },
    {
      time: sec + 600,
      kind: 'config',
      scope: 'namespace',
      title: 'ConfigMap changed',
      severity: 'info',
      source: 'kube-state-metrics',
      object: 'shared-flags',
    },
  ],
  sources: [
    { kind: 'sync', available: false, source: 'Argo CD metrics', note: 'Not in the metrics store.' },
    { kind: 'config', available: true, source: 'kube-state-metrics', note: 'Secret changes are not in the metrics.' },
  ],
};

function renderAt(url: string, ui: React.ReactElement) {
  return render(<MemoryRouter initialEntries={[url]}>{ui}</MemoryRouter>);
}

describe('WhatChangedDrawer', () => {
  beforeEach(() => {
    (getServiceChanges as jest.Mock).mockReset().mockResolvedValue(response);
    (getNamespaceChanges as jest.Mock).mockReset().mockResolvedValue(response);
    setChangeKindHidden('restart', false);
  });

  it('reads the moment from the URL', () => {
    expect(parseChangesAt(String(at))).toBe(at);
    expect(parseChangesAt('soon')).toBeUndefined();
    expect(parseChangesAt(null)).toBeUndefined();
  });

  it('stays closed without a moment', () => {
    renderAt('/a/x?tab=backend', <WhatChangedDrawer namespace="shop" service="checkout" />);
    expect(screen.queryByText('What changed')).not.toBeInTheDocument();
    expect(getServiceChanges).not.toHaveBeenCalled();
  });

  it('lists the changes around the moment, nearest first, with what it could not see', async () => {
    renderAt(`/a/x?changesAt=${at}`, <WhatChangedDrawer namespace="shop" service="checkout" environment="prod" />);
    const list = await screen.findByRole('list', { name: 'Changes' });
    const rows = within(list).getAllByRole('listitem');
    expect(rows[0]).toHaveTextContent('Restarted: OOMKilled');
    expect(rows[0]).toHaveTextContent('2m before');
    expect(rows[1]).toHaveTextContent('ConfigMap changed');
    expect(rows[1]).toHaveTextContent('namespace');
    expect(rows[2]).toHaveTextContent('Deploy 1.4.3');
    expect(getServiceChanges).toHaveBeenCalledWith('shop', 'checkout', at - 1800_000, expect.any(Number), 'prod');
    expect(screen.getByText(/Not available here: Argo CD/)).toBeInTheDocument();
    expect(screen.getByText('Secret changes are not in the metrics.')).toBeInTheDocument();
  });

  it('hides a kind from its legend toggle, and the namespace-wide changes from the switch', async () => {
    renderAt(`/a/x?changesAt=${at}`, <WhatChangedDrawer namespace="shop" service="checkout" />);
    await screen.findByRole('list', { name: 'Changes' });
    fireEvent.click(screen.getByRole('button', { name: /Restarts/ }));
    expect(screen.queryByText('Restarted: OOMKilled')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('switch'));
    expect(screen.queryByText('ConfigMap changed')).not.toBeInTheDocument();
    expect(screen.getByText('Deploy 1.4.3')).toBeInTheDocument();
    setChangeKindHidden('restart', false);
  });

  it('lists a namespace without a service', async () => {
    renderAt(`/a/x?changesAt=${at}`, <WhatChangedDrawer namespace="shop" />);
    await screen.findByRole('list', { name: 'Changes' });
    expect(getNamespaceChanges).toHaveBeenCalledWith('shop', at - 1800_000, expect.any(Number), undefined);
    expect(screen.queryByRole('switch')).not.toBeInTheDocument();
  });
});

describe('ChangesBar', () => {
  it('opens the list at the end of the window', () => {
    renderAt('/a/x', <ChangesBar namespace="shop" service="checkout" fromMs={at - 3600_000} toMs={at} />);
    expect(screen.getByRole('button', { name: /What changed/ })).toBeInTheDocument();
    expect(getServiceChanges).not.toHaveBeenCalled();
  });
});
