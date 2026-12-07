import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { DeploymentComparison, getDeploymentComparison } from '../../../api/changes';
import {
  DeploymentCompareDrawer,
  DeploymentComparisonView,
  pointsChange,
  relativeChange,
  windowLabel,
} from './DeploymentCompare';

jest.mock('../../../api/changes', () => ({
  getDeploymentComparison: jest.fn(),
}));

const side = (rate: number, errorRate: number, p95Ms: number) => ({
  from: 0,
  to: 0,
  requests: rate * 3600,
  rate,
  errors: (rate * 3600 * errorRate) / 100,
  errorRate,
  p50Ms: p95Ms / 4,
  p95Ms,
  p99Ms: p95Ms * 2,
});

const comparison: DeploymentComparison = {
  mode: 'ok',
  version: '1.42.0',
  previous: '1.41.0',
  deployedAt: Date.now() - 3 * 3600 * 1000,
  windowSec: 3600,
  versionShare: 0.6,
  before: side(3, 0.3, 120),
  after: side(3.3, 4.2, 360),
  regressions: [
    {
      name: 'POST /pay',
      kind: 'server',
      beforeRequests: 900,
      afterRequests: 950,
      beforeErrorRate: 0.1,
      afterErrorRate: 9.5,
      beforeP95Ms: 200,
      afterP95Ms: 210,
    },
  ],
  improvements: [],
  errorTypes: [{ type: 'TimeoutError', where: 'PaymentClient.charge', before: 0, after: 37, new: true }],
  errorTypesChecked: true,
};

describe('DeploymentComparisonView', () => {
  it('shows before and after with deltas, the rollout share, regressions and new error types', () => {
    const onOpen = jest.fn();
    render(<DeploymentComparisonView data={comparison} onOpenEndpoint={onOpen} />);
    expect(screen.getAllByText('1h before')).toHaveLength(1);
    expect(screen.getByText(/1\.42\.0 served 60% of the requests after it/)).toBeInTheDocument();
    expect(screen.getByText('+3.90 pts')).toBeInTheDocument();
    // p50, p95 and p99 all tripled.
    expect(screen.getAllByText('3.0×')).toHaveLength(3);
    expect(screen.getByText('No endpoint got clearly faster or less error-prone.')).toBeInTheDocument();
    expect(screen.getByText('TimeoutError')).toBeInTheDocument();
    expect(screen.getByText('New')).toBeInTheDocument();
    fireEvent.click(screen.getByText('POST /pay'));
    expect(onOpen).toHaveBeenCalledWith('POST /pay', 'server');
  });

  it('explains why a deploy cannot be compared', () => {
    render(
      <DeploymentComparisonView
        data={{ ...comparison, mode: 'unavailable', note: 'This version was already running when the traces begin.' }}
      />
    );
    expect(screen.getByText('This version was already running when the traces begin.')).toBeInTheDocument();
  });

  it('says when error types could not be compared', () => {
    render(<DeploymentComparisonView data={{ ...comparison, errorTypesChecked: false, errorTypes: [] }} />);
    expect(screen.getByText(/do not reach back before the deploy/)).toBeInTheDocument();
  });
});

describe('DeploymentCompareDrawer', () => {
  beforeEach(() => jest.clearAllMocks());

  it('opens from the deploy URL param and compares that version', async () => {
    (getDeploymentComparison as jest.Mock).mockResolvedValue(comparison);
    render(
      <MemoryRouter initialEntries={['/svc?tab=backend&deploy=1.42.0']}>
        <DeploymentCompareDrawer service="checkout" namespace="shop" tracesUid="tempo" />
      </MemoryRouter>
    );
    expect(await screen.findByText('Deployment 1.42.0')).toBeInTheDocument();
    expect(getDeploymentComparison).toHaveBeenCalledWith('shop', 'checkout', '1.42.0', 3600, 'tempo', undefined);
    fireEvent.click(screen.getByLabelText('6h'));
    expect(getDeploymentComparison).toHaveBeenLastCalledWith('shop', 'checkout', '1.42.0', 21600, 'tempo', undefined);
  });

  it('stays closed without the param', () => {
    const { container } = render(
      <MemoryRouter initialEntries={['/svc?tab=backend']}>
        <DeploymentCompareDrawer service="checkout" namespace="shop" tracesUid="tempo" />
      </MemoryRouter>
    );
    expect(container).toBeEmptyDOMElement();
    expect(getDeploymentComparison).not.toHaveBeenCalled();
  });
});

describe('formatting', () => {
  it('formats windows and changes', () => {
    expect(windowLabel(3600)).toBe('1h');
    expect(windowLabel(900)).toBe('15m');
    expect(windowLabel(5400)).toBe('1h 30m');
    expect(relativeChange(100, 142)).toBe('+42%');
    expect(relativeChange(100, 88)).toBe('-12%');
    expect(relativeChange(100, 310)).toBe('3.1×');
    expect(relativeChange(0, 0)).toBe('no change');
    expect(pointsChange(0.3, 4.2)).toBe('+3.90 pts');
    expect(pointsChange(1, 1)).toBe('no change');
  });
});
