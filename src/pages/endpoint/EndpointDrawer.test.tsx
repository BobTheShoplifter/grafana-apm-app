import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { EndpointDrawer, EndpointRef, endpointParams, stepEndpoint } from './EndpointDrawer';

jest.mock('./EndpointView', () => ({
  ...jest.requireActual('./EndpointView'),
  EndpointView: ({ name }: { name: string }) => <div data-testid="endpoint-view">{name}</div>,
}));
jest.mock('../../components/HeaderTimeControls', () => ({ HeaderTimeControls: () => null }));

const order: EndpointRef[] = [
  { name: 'GET /a', kind: 'server' },
  { name: 'POST /b', kind: 'server' },
  { name: 'orders.created', kind: 'consumer' },
];

function Location() {
  const loc = useLocation();
  return <div data-testid="search">{loc.search}</div>;
}

function renderAt(search: string, onOpenPage = jest.fn()) {
  render(
    <MemoryRouter initialEntries={[`/a/x/services/shop/checkout${search}`]}>
      <EndpointDrawer namespace="shop" service="checkout" envFilter="" order={order} onOpenPage={onOpenPage} />
      <Location />
    </MemoryRouter>
  );
  return onOpenPage;
}

describe('endpoint panel helpers', () => {
  it('steps through the list and stops at its ends', () => {
    expect(stepEndpoint(order, order[0], 1)).toEqual(order[1]);
    expect(stepEndpoint(order, order[1], 1)).toEqual(order[2]);
    expect(stepEndpoint(order, order[0], -1)).toBeNull();
    expect(stepEndpoint(order, order[2], 1)).toBeNull();
    expect(stepEndpoint(order, { name: 'GET /a', kind: 'consumer' }, 1)).toBeNull();
  });

  it('writes the endpoint into the URL, and clears it', () => {
    expect(endpointParams(order[2])).toEqual({ endpoint: 'orders.created', endpointKind: 'consumer' });
    expect(endpointParams(order[0])).toEqual({ endpoint: 'GET /a', endpointKind: null });
    expect(endpointParams(null)).toEqual({ endpoint: null, endpointKind: null });
  });
});

describe('EndpointDrawer', () => {
  it('is closed without an endpoint in the URL', () => {
    renderAt('?tab=backend');
    expect(screen.queryByTestId('endpoint-view')).toBeNull();
  });

  it('shows the endpoint and steps with the arrow keys', () => {
    renderAt('?tab=backend&endpoint=POST%20%2Fb');
    expect(screen.getByTestId('endpoint-view')).toHaveTextContent('POST /b');
    expect(screen.getByText('2 of 3')).toBeInTheDocument();

    fireEvent.keyDown(window, { key: 'ArrowDown' });
    expect(screen.getByTestId('endpoint-view')).toHaveTextContent('orders.created');
    expect(screen.getByTestId('search')).toHaveTextContent('endpointKind=consumer');

    fireEvent.keyDown(window, { key: 'ArrowUp' });
    fireEvent.keyDown(window, { key: 'ArrowUp' });
    expect(screen.getByTestId('endpoint-view')).toHaveTextContent('GET /a');
    // At the top: nothing further up.
    fireEvent.keyDown(window, { key: 'ArrowUp' });
    expect(screen.getByTestId('endpoint-view')).toHaveTextContent('GET /a');
  });

  it('leaves the arrow keys to a trace opened over it, and to fields', () => {
    renderAt('?endpoint=GET%20%2Fa&traceId=0af7651916cd43dd8448eb211c80319c');
    fireEvent.keyDown(window, { key: 'ArrowDown' });
    expect(screen.getByTestId('endpoint-view')).toHaveTextContent('GET /a');
  });

  it('opens the endpoint as a page, and closes', () => {
    const onOpenPage = renderAt('?tab=backend&endpoint=GET%20%2Fa');
    fireEvent.click(screen.getByRole('button', { name: /Open as page/ }));
    expect(onOpenPage).toHaveBeenCalledWith(order[0]);
    fireEvent.click(screen.getByRole('button', { name: /close/i }));
    expect(screen.queryByTestId('endpoint-view')).toBeNull();
    expect(screen.getByTestId('search')).toHaveTextContent('?tab=backend');
  });
});
