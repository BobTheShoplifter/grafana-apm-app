import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { DeploymentComparison } from '../../../api/changes';
import { ProfileDiffResponse } from '../../../api/profiles';
import { resetCodeVersionCache } from '../../../utils/useCodeVersions';
import { CodeChanges, diffTreeFrame } from './CodeChanges';

const getProfileDiff = jest.fn();
jest.mock('../../../api/profiles', () => ({
  getProfileDiff: (...args: unknown[]) => getProfileDiff(...args),
}));

const getCodeVersions = jest.fn();
jest.mock('../../../api/code', () => ({
  MAX_CODE_VERSIONS: 10,
  getCodeVersions: (...args: unknown[]) => getCodeVersions(...args),
}));

let pyroscopeUid = 'pyro';
jest.mock('../../../components/Profiles/profileTypes', () => ({
  ...jest.requireActual('../../../components/Profiles/profileTypes'),
  usePyroscopeUid: () => pyroscopeUid,
}));

// The flame graph is a Scenes panel; only whether it is drawn matters here.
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
    SceneDataNode: jest.fn(),
    SceneQueryRunner: jest.fn(),
    SceneFlexLayout: jest.fn(),
    SceneFlexItem: jest.fn(),
    EmbeddedScene: jest.fn().mockImplementation(() => ({ Component: () => <div data-testid="diff-flame-graph" /> })),
    PanelBuilders: { flamegraph: builder },
  };
});

const SHA = '0123456789abcdef0123456789abcdef01234567';
const deployedAt = Date.UTC(2026, 0, 2, 12);

const comparison = {
  mode: 'ok',
  version: SHA,
  previous: '1.41.0',
  deployedAt,
  windowSec: 3600,
} as DeploymentComparison;

const diff: ProfileDiffResponse = {
  available: true,
  profileType: 'wall:cpu:nanoseconds:wall:nanoseconds',
  profileTypes: ['wall:cpu:nanoseconds:wall:nanoseconds'],
  unit: 'nanoseconds',
  before: { from: deployedAt - 3_600_000, to: deployedAt, version: '1.41.0', total: 100e9, idle: 25e9, busy: 75e9 },
  after: { from: deployedAt, to: deployedAt + 3_600_000, version: SHA, total: 200e9, idle: 10e9, busy: 190e9 },
  slower: [
    {
      name: './src/parse.ts:parse:12',
      function: 'parse',
      file: './src/parse.ts:12',
      selfBefore: 30e9,
      selfAfter: 120e9,
      totalBefore: 30e9,
      totalAfter: 120e9,
    },
    {
      name: './src/new.ts:newfn:7',
      function: 'newfn',
      file: './src/new.ts:7',
      selfBefore: 0,
      selfAfter: 10e9,
      totalBefore: 0,
      totalAfter: 10e9,
    },
  ],
  faster: [],
  tree: {
    names: ['total', 'handle', 'parse'],
    labels: [0, 1, 2],
    levels: [0, 1, 2],
    values: [100, 60, 30],
    self: [0, 10, 30],
    valuesRight: [200, 160, 120],
    selfRight: [0, 20, 120],
  },
};

const renderIt = () =>
  render(
    <MemoryRouter>
      <CodeChanges namespace="shop" service="orders" comparison={comparison} />
    </MemoryRouter>
  );

describe('CodeChanges', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    resetCodeVersionCache();
    pyroscopeUid = 'pyro';
  });

  it('asks Pyroscope only when opened, then ranks the functions and links them at the commit', async () => {
    getProfileDiff.mockResolvedValue(diff);
    getCodeVersions.mockResolvedValue([
      {
        version: SHA,
        repository: 'https://github.com/example/orders',
        commit: SHA,
        provider: 'github',
        source: 'version',
      },
      { version: '1.41.0', missing: 'service.version is not a commit sha' },
    ]);
    renderIt();
    expect(screen.getByText('What changed in the code')).toBeInTheDocument();
    expect(getProfileDiff).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', { name: /Compare the profiles/ }));
    expect(getProfileDiff).toHaveBeenCalledWith('shop', 'orders', {
      version: SHA,
      previous: '1.41.0',
      deployedAtMs: deployedAt,
      windowSec: 3600,
    });
    const table = await screen.findByRole('table', { name: 'Functions that got more expensive' });
    expect(table).toHaveTextContent('parse');
    expect(table).toHaveTextContent('40% → 63%');
    expect(table).toHaveTextContent('30.0 s → 120 s');
    expect(table).toHaveTextContent('– → 10.0 s');
    expect(table).toHaveTextContent('new');
    expect(await screen.findByRole('link', { name: 'src/parse.ts:12' })).toHaveAttribute(
      'href',
      `https://github.com/example/orders/blob/${SHA}/src/parse.ts#L12`
    );
    expect(screen.getByText(/1.41.0's processes/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Flame graph diff/ }));
    expect(screen.getByTestId('diff-flame-graph')).toBeInTheDocument();
  });

  it('says what the app needs when the functions are compiled JavaScript', async () => {
    getProfileDiff.mockResolvedValue({
      ...diff,
      slower: [{ ...diff.slower[0], name: './dist/src/parse.js:parse:12', file: './dist/src/parse.js:12' }],
    });
    renderIt();
    fireEvent.click(screen.getByRole('button', { name: /Compare the profiles/ }));
    expect(await screen.findByText(/source mapper/)).toBeInTheDocument();
    expect(getCodeVersions).not.toHaveBeenCalled();
  });

  it('shows the note when there is nothing to compare', async () => {
    getProfileDiff.mockResolvedValue({
      ...diff,
      profileType: undefined,
      note: 'No profiles of this service after the deploy.',
      slower: [],
    });
    renderIt();
    fireEvent.click(screen.getByRole('button', { name: /Compare the profiles/ }));
    expect(await screen.findByText('No profiles of this service after the deploy.')).toBeInTheDocument();
  });

  it('renders nothing without Pyroscope', () => {
    pyroscopeUid = '';
    const { container } = renderIt();
    expect(container).toBeEmptyDOMElement();
  });
});

describe('diffTreeFrame', () => {
  it("is Grafana's flame graph diff frame: both sides in value/self, comparison in valueRight/selfRight", () => {
    const frame = diffTreeFrame(diff.tree!, 'nanoseconds');
    const field = (name: string) => frame.fields.find((f) => f.name === name)!;
    expect(frame.fields.map((f) => f.name)).toEqual(['level', 'label', 'value', 'self', 'valueRight', 'selfRight']);
    expect(field('label').values).toEqual(['total', 'handle', 'parse']);
    // Grafana takes the baseline as value - valueRight: 100, 60 and 30 before.
    expect(field('value').values).toEqual([300, 220, 150]);
    expect(field('self').values).toEqual([0, 30, 150]);
    expect(field('valueRight').values).toEqual([200, 160, 120]);
    expect(field('selfRight').values).toEqual([0, 20, 120]);
    expect(field('value').config.unit).toBe('ns');
    expect(diffTreeFrame(diff.tree!, 'bytes').fields[2].config.unit).toBe('bytes');
  });

  it('gives a function that is new after the deploy its width and nothing before', () => {
    const frame = diffTreeFrame({
      names: ['total', 'old', 'fresh'],
      labels: [0, 1, 2],
      levels: [0, 1, 1],
      values: [50, 50, 0],
      self: [0, 50, 0],
      valuesRight: [90, 40, 50],
      selfRight: [0, 40, 50],
    });
    const field = (name: string) => frame.fields.find((f) => f.name === name)!.values;
    const before = field('value').map((v: number, i: number) => v - field('valueRight')[i]);
    expect(field('value')[2]).toBe(50);
    expect(before).toEqual([50, 50, 0]);
  });
});
