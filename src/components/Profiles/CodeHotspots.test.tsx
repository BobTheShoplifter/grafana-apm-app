import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { CodeHotspots, formatProfileValue, profileShare } from './CodeHotspots';
import { ProfileHotspotsResponse } from '../../api/profiles';

const getHotspots = jest.fn();
jest.mock('../../api/profiles', () => ({
  getProfileHotspots: (...args: unknown[]) => getHotspots(...args),
}));

const getCodeVersions = jest.fn();
jest.mock('../../api/code', () => ({
  MAX_CODE_VERSIONS: 10,
  getCodeVersions: (...args: unknown[]) => getCodeVersions(...args),
}));

let pyroscopeUid = 'pyro';
jest.mock('./profileTypes', () => ({
  ...jest.requireActual('./profileTypes'),
  usePyroscopeUid: () => pyroscopeUid,
}));

// The inline flame graph is a Scenes panel; only whether it is asked for matters here.
jest.mock('@grafana/scenes', () => {
  const builder = () => {
    const b: Record<string, unknown> = {};
    for (const m of ['setTitle', 'setDisplayMode', 'setData']) {
      b[m] = () => b;
    }
    b.build = () => ({});
    return b;
  };
  return {
    SceneTimeRange: jest.fn(),
    SceneQueryRunner: jest.fn(),
    SceneFlexLayout: jest.fn(),
    SceneFlexItem: jest.fn(),
    EmbeddedScene: jest.fn().mockImplementation(() => ({ Component: () => <div data-testid="flame-graph" /> })),
    PanelBuilders: { flamegraph: builder },
  };
});

const answer: ProfileHotspotsResponse = {
  available: true,
  profileType: 'wall:cpu:nanoseconds:wall:nanoseconds',
  profileTypes: ['memory:inuse_space:bytes:inuse_space:bytes', 'wall:cpu:nanoseconds:wall:nanoseconds'],
  unit: 'nanoseconds',
  selector: '{service_name="checkout"}',
  total: 10e9,
  idle: 4e9,
  truncated: 0,
  versions: ['v41', 'v42'],
  functions: [
    { name: 'app/orders.js:priceCart:12', function: 'priceCart', file: 'app/orders.js:12', self: 2e9, total: 3e9 },
    { name: 'runtime.gc', function: 'Garbage Collection', self: 1e9, total: 1e9 },
  ],
  byTotal: [{ name: 'handle', function: 'handleRequest', self: 1e8, total: 5e9 }],
};

const renderIt = (scope?: 'endpoint') =>
  render(
    <MemoryRouter>
      <CodeHotspots namespace="shop" service="checkout" fromMs={1_000_000} toMs={4_600_000} scope={scope} />
    </MemoryRouter>
  );

describe('CodeHotspots', () => {
  beforeEach(() => {
    getHotspots.mockReset();
    pyroscopeUid = 'pyro';
  });

  it('lists the top functions by self time with their share of the total', async () => {
    getHotspots.mockResolvedValue(answer);
    renderIt();
    expect(await screen.findByText('priceCart')).toBeInTheDocument();
    expect(screen.getByText('app/orders.js:12')).toBeInTheDocument();
    expect(screen.getByText('Where the time goes in code')).toBeInTheDocument();
    expect(screen.getByText(/Idle: 40%, left out/)).toBeInTheDocument();
    expect(getHotspots).toHaveBeenCalledWith('shop', 'checkout', 1_000_000, 4_600_000, {
      version: '',
      profileType: '',
      limit: 15,
    });
  });

  it('switches to total time', async () => {
    getHotspots.mockResolvedValue(answer);
    renderIt();
    await screen.findByText('priceCart');
    fireEvent.click(screen.getByLabelText('Total'));
    expect(await screen.findByText('handleRequest')).toBeInTheDocument();
    expect(screen.queryByText('priceCart')).not.toBeInTheDocument();
  });

  it('says on the endpoint page that the numbers are the whole service', async () => {
    getHotspots.mockResolvedValue(answer);
    renderIt('endpoint');
    expect(await screen.findByText(/not only this endpoint/)).toBeInTheDocument();
  });

  it('shows the flame graph on request', async () => {
    getHotspots.mockResolvedValue(answer);
    renderIt();
    fireEvent.click(await screen.findByRole('button', { name: /flame graph/i }));
    expect(screen.getByTestId('flame-graph')).toBeInTheDocument();
  });

  it('renders nothing for a service without profiles', async () => {
    getHotspots.mockResolvedValue({ ...answer, profileTypes: [], functions: [], byTotal: [], total: 0 });
    const { container } = renderIt();
    await waitFor(() => expect(getHotspots).toHaveBeenCalled());
    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });

  it('opens a function at the commit of the only version in the window', async () => {
    const sha = '0123456789abcdef0123456789abcdef01234567';
    getHotspots.mockResolvedValue({ ...answer, versions: [sha] });
    getCodeVersions.mockResolvedValue([
      { version: sha, repository: 'https://github.com/example/checkout', commit: sha, provider: 'github' },
    ]);
    renderIt();
    expect(await screen.findByRole('link', { name: 'app/orders.js:12' })).toHaveAttribute(
      'href',
      `https://github.com/example/checkout/blob/${sha}/app/orders.js#L12`
    );
    expect(getCodeVersions.mock.calls[0][2]).toEqual([sha]);
  });

  it('asks to pick a version when the window has several, and for no commit', async () => {
    getCodeVersions.mockReset();
    getHotspots.mockResolvedValue(answer);
    renderIt();
    expect(await screen.findByText(/Pick a version to open the functions/)).toBeInTheDocument();
    expect(getCodeVersions).not.toHaveBeenCalled();
  });

  it('renders nothing and asks nothing without Pyroscope', () => {
    pyroscopeUid = '';
    const { container } = renderIt();
    expect(container).toBeEmptyDOMElement();
    expect(getHotspots).not.toHaveBeenCalled();
  });
});

describe('formatting', () => {
  it.each([
    [2.5e9, 'nanoseconds', '2.5 s'],
    [1.5e11, 'nanoseconds', '150 s'],
    [12.3e6, 'nanoseconds', '12 ms'],
    [3 * 2 ** 20, 'bytes', '3.0 MiB'],
    [1234, 'count', '1,234'],
  ])('formats %d %s as %s', (v, unit, want) => {
    expect(formatProfileValue(v, unit)).toBe(want);
  });

  it('gives shares of the total', () => {
    expect(profileShare(1, 4)).toBe('25%');
    expect(profileShare(1, 30)).toBe('3.3%');
    expect(profileShare(1, 10_000)).toBe('<0.1%');
    expect(profileShare(1, 0)).toBe('0%');
  });
});
