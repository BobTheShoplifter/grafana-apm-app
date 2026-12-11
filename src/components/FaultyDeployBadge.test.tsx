import React from 'react';
import { render, screen } from '@testing-library/react';
import { ServiceFaultyDeployBadge } from './FaultyDeployBadge';
import { getFaultyDeploys } from '../api/faultyDeploys';

jest.mock('../api/faultyDeploys', () => ({
  ...jest.requireActual('../api/faultyDeploys'),
  getFaultyDeploys: jest.fn(),
}));

describe('ServiceFaultyDeployBadge', () => {
  beforeEach(() => {
    (getFaultyDeploys as jest.Mock).mockResolvedValue({
      at: 0,
      deploys: [
        { service: 'payment', namespace: 'shop', version: '1.7.0', errorRate: 18.3, beforeRate: 0.2, requests: 412 },
      ],
    });
  });

  it('marks the service whose newest version looks faulty', async () => {
    render(<ServiceFaultyDeployBadge service="payment" namespace="shop" environment="production" />);
    expect(await screen.findByText('Faulty deploy 1.7.0')).toBeInTheDocument();
    expect(getFaultyDeploys).toHaveBeenCalledWith('production');
  });

  it('shows nothing for a service without one', async () => {
    const { container } = render(<ServiceFaultyDeployBadge service="cart" namespace="shop" />);
    await Promise.resolve();
    expect(container).toBeEmptyDOMElement();
  });
});

describe('faultyDeployIndex', () => {
  const { faultyDeployIndex } = jest.requireActual('../api/faultyDeploys');
  const f = { service: 'payment', namespace: 'shop', version: '1.7.0', errorRate: 55, beforeRate: 0.4, requests: 90 };
  const deploys = [
    { time: 1000, version: '1.6.1' },
    { time: 9000, version: '1.7.0' },
    { time: 9500, version: '1.7.0', change: 'config' },
  ];

  it('picks the newest deploy of the faulty version', () => {
    expect(faultyDeployIndex(deploys, f, 10_000)).toBe(1);
  });

  it('falls back to the newest deploy of the last hour when tags name versions differently', () => {
    expect(
      faultyDeployIndex(
        [
          { time: 1000, version: 'a' },
          { time: 9000, version: 'b' },
        ],
        f,
        10_000
      )
    ).toBe(1);
    expect(faultyDeployIndex([{ time: 1000, version: 'a' }], f, 10_000)).toBe(-1);
  });

  it('marks nothing without a faulty deploy', () => {
    expect(faultyDeployIndex(deploys, undefined, 10_000)).toBe(-1);
  });
});
