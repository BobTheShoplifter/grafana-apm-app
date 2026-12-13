import React from 'react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import * as analytics from '../../../api/analytics';
import * as client from '../../../api/client';
import * as codeApi from '../../../api/code';
import { ErrorTrackingGroup } from '../../../api/analytics';
import { resetCodeVersionCache } from '../../../utils/useCodeVersions';
import { ErrorTracking } from './ErrorTracking';
import { groupStatus, inView } from './ErrorTriage';

jest.mock('../../../api/analytics');
jest.mock('../../../api/code');
jest.mock('../../../api/client', () => ({
  ...jest.requireActual('../../../api/client'),
  getTriageStates: jest.fn(),
  postTriageAction: jest.fn(),
}));
jest.mock('@grafana/runtime', () => ({
  ...jest.requireActual('@grafana/runtime'),
  config: { ...jest.requireActual('@grafana/runtime').config, bootData: { user: { login: 'ada' } } },
}));

const now = Date.now();
const group = (fp: string, lastSeen: number, extra: Partial<ErrorTrackingGroup> = {}): ErrorTrackingGroup => ({
  fingerprint: fp,
  kind: 'exception',
  type: `Error-${fp}`,
  where: 'OrderService.get',
  count: 10,
  buckets: [1, 2],
  firstSeen: now - 3_600_000,
  lastSeen,
  new: false,
  ...extra,
});

describe('groupStatus', () => {
  const step = 60_000;
  const g = group('a', now - 60_000);
  it('is open without a state or when reopened', () => {
    expect(groupStatus(g, step)).toBe('open');
    expect(groupStatus(g, step, { status: 'active', updatedAt: now, updatedBy: 'x' })).toBe('open');
  });
  it('is resolved until the group is seen after the resolve, then regressed', () => {
    expect(groupStatus(g, step, { status: 'resolved', updatedAt: now, updatedBy: 'x' })).toBe('resolved');
    expect(groupStatus(g, step, { status: 'resolved', updatedAt: now - 180_000, updatedBy: 'x' })).toBe('regressed');
  });
  it('does not call a group regressed for errors in the bucket the resolve fell in', () => {
    // lastSeen is the end of the newest bucket: its errors may all be from before the resolve.
    const resolvedMidBucket = { status: 'resolved' as const, updatedAt: now - 90_000, updatedBy: 'x' };
    expect(groupStatus(g, step, resolvedMidBucket)).toBe('resolved');
    // A bucket that starts at or after the resolve is a new error.
    const resolvedAtBucketStart = { status: 'resolved' as const, updatedAt: now - 120_000, updatedBy: 'x' };
    expect(groupStatus(g, step, resolvedAtBucketStart)).toBe('regressed');
  });
  it('measures a regression from the status change, not a later assignment', () => {
    const state = { status: 'resolved' as const, statusAt: now - 180_000, updatedAt: now, updatedBy: 'x' };
    expect(groupStatus(g, step, state)).toBe('regressed');
  });
  it('keeps ignored groups ignored', () => {
    expect(groupStatus(g, step, { status: 'ignored', updatedAt: now - 180_000, updatedBy: 'x' })).toBe('ignored');
  });
  it('shows regressed groups among the open ones', () => {
    expect(inView('regressed', 'open')).toBe(true);
    expect(inView('resolved', 'open')).toBe(false);
    expect(inView('ignored', 'all')).toBe(true);
  });
});

describe('ErrorTracking triage', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    resetCodeVersionCache();
    (codeApi.getCodeVersions as jest.Mock).mockResolvedValue([]);
    (analytics.getServiceErrors as jest.Mock).mockResolvedValue({
      mode: 'traceql',
      groups: [
        group('open1', now - 60_000),
        group('back', now - 60_000),
        group('done', now - 600_000),
        group('quiet', now),
      ],
      errors: 40,
      bucketMs: 60_000,
      lookbackFrom: now - 7 * 86_400_000,
      deploy: { version: 'v2.1.0', at: now - 3_600_000 },
    });
    (client.getTriageStates as jest.Mock).mockResolvedValue({
      back: {
        status: 'resolved',
        statusAt: now - 300_000,
        updatedAt: now - 300_000,
        updatedBy: 'grace',
        resolvedInVersion: 'v2.0.0',
      },
      done: { status: 'resolved', statusAt: now - 300_000, updatedAt: now - 300_000, updatedBy: 'grace' },
      quiet: { status: 'ignored', updatedAt: now - 300_000, updatedBy: 'grace', assignee: 'ada' },
    });
  });

  const renderErrors = () =>
    render(
      <MemoryRouter>
        <ErrorTracking namespace="shop" service="api" tracesUid="tempo" fromMs={1000} toMs={2000} />
      </MemoryRouter>
    );

  it('puts regressed groups first among the open ones and hides resolved and ignored', async () => {
    renderErrors();
    await screen.findByText('Regressed');
    const rows = within(screen.getByRole('table')).getAllByRole('row').slice(1);
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent('Error-back');
    expect(rows[1]).toHaveTextContent('Error-open1');
    expect(screen.getByText('Open (2)')).toBeInTheDocument();
    expect(screen.getByText('1 resolved group is back')).toBeInTheDocument();

    fireEvent.click(screen.getByText('Ignored (1)'));
    const ignored = within(screen.getByRole('table')).getAllByRole('row').slice(1);
    expect(ignored).toHaveLength(1);
    expect(ignored[0]).toHaveTextContent('Error-quiet');
    expect(within(ignored[0]).getByText('@ada')).toBeInTheDocument();
  });

  it('resolves a group in the latest version and moves it out of the open view', async () => {
    (client.postTriageAction as jest.Mock).mockResolvedValue({
      status: 'resolved',
      statusAt: now + 1000,
      updatedAt: now + 1000,
      updatedBy: 'ada',
      resolvedInVersion: 'v2.1.0',
    });
    renderErrors();
    await screen.findByText('Regressed');
    // Rows: the regressed group, then open1. The button is named by its tooltip.
    fireEvent.click(screen.getAllByRole('button', { name: 'Resolve, ignore or assign' })[1]);
    fireEvent.click(await screen.findByText('Resolve in v2.1.0'));
    await waitFor(() =>
      expect(client.postTriageAction).toHaveBeenCalledWith('shop', 'api', 'open1', {
        action: 'resolve',
        resolvedInVersion: 'v2.1.0',
      })
    );
    await waitFor(() => expect(screen.getByText('Open (1)')).toBeInTheDocument());
  });
});
