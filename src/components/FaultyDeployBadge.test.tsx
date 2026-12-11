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
