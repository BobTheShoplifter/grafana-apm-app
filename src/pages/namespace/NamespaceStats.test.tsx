import React from 'react';
import { render, screen } from '@testing-library/react';
import { ServiceSummary } from '../../api/client';
import { NamespaceStats } from './NamespaceStats';

function svc(name: string, environment: string, errorRate: number, isSidecar = false): ServiceSummary {
  return { name, namespace: 'shop', environment, errorRate, rate: 1, p95Duration: 10, durationUnit: 'ms', isSidecar };
}

function byKey(services: ServiceSummary[]): Map<string, ServiceSummary> {
  return new Map(services.map((s) => [`${s.namespace}/${s.name}/${s.environment ?? ''}`, s]));
}

describe('NamespaceStats', () => {
  it('compares against the previous period of the same services, not every environment and sidecar', () => {
    // Filtered to prod, sidecars removed: one healthy service now, and it was healthy before too.
    const current = [svc('api', 'prod', 0)];
    const previous = byKey([svc('api', 'prod', 0), svc('api', 'dev', 9), svc('istio-proxy', 'prod', 3, true)]);
    render(<NamespaceStats services={current} previousMap={previous} />);

    expect(screen.getAllByText('1 of 1')).toHaveLength(1);
    expect(screen.getByText('0 of 1')).toBeInTheDocument();
    expect(screen.getByText('was 0')).toBeInTheDocument();
    expect(screen.getByText('was 1')).toBeInTheDocument();
  });

  it('shows no "was" without a previous period', () => {
    render(<NamespaceStats services={[svc('api', 'prod', 2)]} />);
    expect(screen.queryByText(/^was /)).not.toBeInTheDocument();
  });
});
