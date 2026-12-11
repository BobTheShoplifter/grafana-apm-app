import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { ChangeFlag, ServiceChangesResponse, getServiceChanges } from '../../../api/changes';
import { ChangeFlags, ChangeFlagsView, calmText, changeNotes, flagAction, flagTitle } from './ChangeFlags';
import { backendSectionId } from './changeLinks';

jest.mock('../../../api/changes', () => ({
  getServiceChanges: jest.fn(),
}));

const base: ServiceChangesResponse = {
  flags: [],
  lastWeekChecked: true,
  deployChecked: false,
  errorTypesChecked: true,
  windows: [],
};

const flag = (over: Partial<ChangeFlag>): ChangeFlag => ({
  kind: 'latency',
  scope: 'service',
  baseline: 'last_week',
  severity: 'warning',
  title: 'p95 is 3.1× last week',
  detail: '820ms now, 265ms the same hours last week',
  current: 820,
  previous: 265,
  ...over,
});

const deployedAt = new Date(2026, 11, 7, 14, 5).getTime();

describe('ChangeFlags', () => {
  beforeEach(() => jest.clearAllMocks());

  it('fetches the window with the traces datasource and shows each flag', async () => {
    (getServiceChanges as jest.Mock).mockResolvedValue({
      ...base,
      flags: [
        flag({ severity: 'critical' }),
        flag({ kind: 'traffic', title: 'Requests down 60% vs last week', current: 4000, previous: 10000 }),
      ],
    });
    render(
      <ChangeFlags
        service="checkout"
        namespace="shop"
        fromMs={1_000_000}
        toMs={4_600_000}
        tracesUid="tempo"
        onCompare={jest.fn()}
      />
    );
    expect(await screen.findByText('p95 is 3.1× last week')).toBeInTheDocument();
    expect(screen.getByText('Requests down 60% vs last week')).toBeInTheDocument();
    expect(getServiceChanges).toHaveBeenCalledWith('shop', 'checkout', 1_000_000, 4_600_000, 'tempo', undefined);
  });

  it('says so in one line when nothing changed, and offers the latest deploy', () => {
    const onCompare = jest.fn();
    render(
      <ChangeFlagsView
        data={{
          ...base,
          deployChecked: true,
          deploy: { version: 'sha-a1b2c3d4e5f6abc', at: deployedAt, source: 'version' },
        }}
        loading={false}
        error={null}
        onCompare={onCompare}
      />
    );
    expect(screen.getByText('No unusual changes vs last week or since sha-a1b2c3d4e5f6.')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /Deployed sha-a1b2c3d4e5f6 .* Compare/ }));
    expect(onCompare).toHaveBeenCalledWith('sha-a1b2c3d4e5f6abc');
  });

  it('names only what the window was compared with', () => {
    const deploy = { version: '1.42.0', at: deployedAt, source: 'version' as const };
    const none = { ...base, lastWeekChecked: false, errorTypesChecked: false };
    expect(calmText({ ...base, deployChecked: true, deploy })).toBe('No unusual changes vs last week or since 1.42.0.');
    expect(calmText(base)).toBe('No unusual changes vs last week.');
    expect(calmText({ ...none, deployChecked: true, deploy })).toBe('No unusual changes since 1.42.0.');
    expect(calmText({ ...none, deployChecked: true, deploy: { at: deployedAt, source: 'replicaset' } })).toBe(
      'No unusual changes since the last rollout.'
    );
    // A deploy too recent to compare is not a comparison.
    expect(calmText({ ...base, deploy })).toBe('No unusual changes vs last week.');
    expect(calmText({ ...none, errorTypesChecked: true })).toBe('No new error types.');
    expect(calmText(none)).toBeNull();
  });

  it('claims no comparison it did not make', () => {
    // Last week without span metrics, no deploy, traces too short to tell a new error type.
    render(
      <ChangeFlagsView
        data={{ ...base, lastWeekChecked: false, errorTypesChecked: false, lastWeekPartial: true, lastWeekCoverage: 0 }}
        loading={false}
        error={null}
        onCompare={jest.fn()}
      />
    );
    expect(screen.queryByText(/No unusual changes/)).not.toBeInTheDocument();
    expect(screen.queryByText(/ vs \./)).not.toBeInTheDocument();
    expect(
      screen.getByText('Not compared with last week: span metrics have no data for those hours.')
    ).toBeInTheDocument();
  });

  it('shows nothing for a quiet service', () => {
    const { container } = render(
      <ChangeFlagsView data={{ ...base, quiet: true }} loading={false} error={null} onCompare={jest.fn()} />
    );
    expect(container).toBeEmptyDOMElement();
  });

  it('names the comparisons it could not make', async () => {
    (getServiceChanges as jest.Mock).mockResolvedValue({ ...base, incomplete: ['deploys', 'latency'] });
    render(<ChangeFlags service="checkout" namespace="shop" fromMs={0} toMs={1} onCompare={jest.fn()} />);
    await waitFor(() => expect(screen.getByText('Could not check: deploys, latency.')).toBeInTheDocument());
  });

  it('opens what shows each flag', () => {
    const onOpen = jest.fn();
    const onCompare = jest.fn();
    const endpointFlag = flag({ scope: 'endpoint', endpoint: 'GET /orders', endpointKind: 'server' });
    flagAction(endpointFlag, onOpen, onCompare).run();
    expect(onOpen).toHaveBeenCalledWith('GET /orders', 'server');

    const deployFlag = flag({ kind: 'errors', baseline: 'deploy', version: '1.42.0', deployedAt });
    flagAction(deployFlag, onOpen, onCompare).run();
    expect(onCompare).toHaveBeenCalledWith('1.42.0');

    const errors = document.createElement('section');
    errors.id = backendSectionId.errors;
    errors.scrollIntoView = jest.fn();
    document.body.appendChild(errors);
    flagAction(flag({ kind: 'new_error', baseline: 'history' }), onOpen, onCompare).run();
    expect(errors.scrollIntoView).toHaveBeenCalled();
    errors.remove();
  });

  it('adds the deploy time to flags relative to a deploy', () => {
    expect(flagTitle(flag({ title: 'Errors up since 1.42.0', baseline: 'deploy', deployedAt }))).toMatch(
      /^Errors up since 1\.42\.0 \(deployed (\w{3} \d+, )?\d\d:\d\d\)$/
    );
    expect(flagTitle(flag({}))).toBe('p95 is 3.1× last week');
  });
});

describe('changeNotes', () => {
  const base: ServiceChangesResponse = {
    flags: [],
    lastWeekChecked: false,
    deployChecked: false,
    errorTypesChecked: true,
    windows: [],
  };

  it('says plainly what a long window could not compare', () => {
    expect(
      changeNotes({ ...base, lastWeekPartial: true, lastWeekCoverage: 0.08, errorTypesWindow: 'the last 24 hours' })
    ).toEqual([
      'Not compared with last week: span metrics cover only 8% of those hours.',
      'New error types checked over the last 24 hours (they need the traces before).',
    ]);
    expect(changeNotes(base)).toEqual([]);
    expect(changeNotes({ ...base, lastWeekPartial: true, lastWeekCoverage: 0 })).toEqual([
      'Not compared with last week: span metrics have no data for those hours.',
    ]);
  });

  it('shows the notes on a window with nothing else to say', () => {
    render(
      <ChangeFlagsView
        data={{ ...base, lastWeekPartial: true, lastWeekCoverage: 0.08 }}
        loading={false}
        error={null}
        onCompare={() => {}}
      />
    );
    expect(screen.getByText(/span metrics cover only 8% of those hours/)).toBeInTheDocument();
  });
});

describe('ChangeFlagsView while a new window loads', () => {
  it('marks the previous flags as updating, and as not updated when the refetch failed', () => {
    const data = { ...base, flags: [flag({})] };
    const { rerender } = render(
      <ChangeFlagsView data={data} loading={false} error={null} status="updating" onCompare={jest.fn()} />
    );
    expect(screen.getByRole('status')).toHaveTextContent('Updating…');
    expect(screen.getByText(flagTitle(flag({})))).toBeInTheDocument();
    rerender(<ChangeFlagsView data={data} loading={false} error="down" status="outdated" onCompare={jest.fn()} />);
    expect(screen.getByRole('status')).toHaveTextContent('Not updated');
    rerender(<ChangeFlagsView data={data} loading={false} error={null} onCompare={jest.fn()} />);
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
  });
});
