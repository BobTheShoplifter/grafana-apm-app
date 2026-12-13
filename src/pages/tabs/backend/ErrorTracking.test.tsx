import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import * as analytics from '../../../api/analytics';
import * as codeApi from '../../../api/code';
import { ErrorTrackingGroup, ErrorTrackingResponse } from '../../../api/analytics';
import { resetCodeVersionCache } from '../../../utils/useCodeVersions';
import { ERROR_GROUP_ROWS, ErrorTracking, whereText } from './ErrorTracking';

jest.mock('../../../api/analytics');
jest.mock('../../../api/code');
const mockGetServiceErrors = analytics.getServiceErrors as jest.MockedFunction<typeof analytics.getServiceErrors>;
const mockGetCodeVersions = codeApi.getCodeVersions as jest.MockedFunction<typeof codeApi.getCodeVersions>;
const SHA = '0123456789abcdef0123456789abcdef01234567';

const now = Date.now();

const group = (i: number, extra: Partial<ErrorTrackingGroup> = {}): ErrorTrackingGroup => ({
  fingerprint: `fp${i}`,
  kind: 'exception',
  type: `Error${i}`,
  where: 'OrderService.get',
  count: 50 - i,
  buckets: [0, 1, 2],
  firstSeen: now - 3_600_000,
  lastSeen: now - 60_000,
  new: false,
  ...extra,
});

const response = (groups: ErrorTrackingGroup[], extra: Partial<ErrorTrackingResponse> = {}): ErrorTrackingResponse => ({
  mode: 'traceql',
  groups,
  errors: groups.reduce((n, g) => n + g.count, 0),
  bucketMs: 60_000,
  lookbackFrom: now - 7 * 86_400_000,
  ...extra,
});

const renderErrors = () =>
  render(
    <MemoryRouter>
      <ErrorTracking namespace="shop" service="api" tracesUid="tempo" fromMs={1000} toMs={2000} />
    </MemoryRouter>
  );

describe('ErrorTracking', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    resetCodeVersionCache();
  });

  it('lists groups with message, frame, endpoints, new flag and first seen', async () => {
    mockGetServiceErrors.mockResolvedValue(
      response(
        [
          group(0, {
            type: 'OrderNotFoundError',
            message: 'No order <num>',
            frames: ['OrderService.get (/app/order.service.js)'],
            endpoints: ['GET /orders/:id', 'GET /cart'],
            statusCode: '404',
            new: true,
            traceId: 'abc',
            spanId: 'def',
          }),
          group(1, { firstSeenBeyond: true, firstSeen: now - 7 * 86_400_000 }),
        ],
        { deploy: { version: 'sha-0123456789abcdef', at: now - 7_200_000, previous: 'sha-1' } }
      )
    );
    renderErrors();

    await waitFor(() => expect(screen.getByText('OrderNotFoundError')).toBeInTheDocument());
    expect(screen.getByText('New in sha-0123456789ab')).toBeInTheDocument();
    expect(screen.getByText('No order <num>')).toBeInTheDocument();
    expect(screen.getByText('at OrderService.get (/app/order.service.js)')).toBeInTheDocument();
    expect(screen.getByText('GET /orders/:id')).toBeInTheDocument();
    expect(screen.getByText('+1')).toBeInTheDocument();
    expect(screen.getByText('404')).toBeInTheDocument();
    expect(screen.getByText(/or earlier/)).toBeInTheDocument();
    expect(screen.getByText(/latest version sha-0123456789ab started serving/)).toHaveTextContent('1 new group since');
    expect(screen.getByRole('link', { name: 'OrderNotFoundError' })).toHaveAttribute(
      'href',
      expect.stringContaining('traceId=abc')
    );
  });

  it('shows ten groups, then all on request', async () => {
    mockGetServiceErrors.mockResolvedValue(response(Array.from({ length: 14 }, (_, i) => group(i))));
    renderErrors();

    await waitFor(() => expect(screen.getByRole('table', { name: 'Error groups' })).toBeInTheDocument());
    expect(screen.getAllByRole('row')).toHaveLength(ERROR_GROUP_ROWS + 1);
    fireEvent.click(screen.getByRole('button', { name: 'Show all 14 groups' }));
    expect(screen.getAllByRole('row')).toHaveLength(15);
  });

  it('counts every group in the window, not only the ones listed', async () => {
    mockGetServiceErrors.mockResolvedValue(
      response(
        Array.from({ length: 14 }, (_, i) => group(i)),
        { errors: 160, groupCount: 80 }
      )
    );
    renderErrors();

    await waitFor(() =>
      expect(
        screen.getByText(
          (_, el) =>
            el?.tagName === 'P' && /^160 errors in 80 groups \(the 14 largest listed\)/.test(el.textContent ?? '')
        )
      ).toBeInTheDocument()
    );
  });

  it('says when nothing failed, when a deploy is older and when details are missing', async () => {
    mockGetServiceErrors.mockResolvedValue(
      response([], { deploy: { version: 'v2', at: 0 }, incomplete: ['first seen before the window'] })
    );
    renderErrors();

    await waitFor(() => expect(screen.getByText('No errors in the window.')).toBeInTheDocument());
    expect(screen.getByText(/no deploy in the last day/)).toBeInTheDocument();
    expect(screen.getByText(/first seen before the window/)).toBeInTheDocument();
  });

  it('opens each frame at the commit its version ran', async () => {
    mockGetServiceErrors.mockResolvedValue(
      response([
        group(0, {
          frames: [
            'OrderService.get (/app/src/order.service.ts)',
            'OrderController.get (/app/src/order.controller.ts)',
          ],
          stack: [
            { function: 'OrderService.get', file: '/app/src/order.service.ts', line: 38, inApp: true },
            { function: 'OrderController.get', file: '/app/src/order.controller.ts', line: 30, inApp: true },
          ],
          stackVersion: SHA,
        }),
      ])
    );
    mockGetCodeVersions.mockResolvedValue([
      {
        version: SHA,
        repository: 'https://github.com/example/orders',
        commit: SHA,
        provider: 'github',
        source: 'version',
      },
    ]);
    renderErrors();

    const link = await screen.findByRole('link', { name: 'src/order.service.ts:38' });
    expect(link).toHaveAttribute('href', `https://github.com/example/orders/blob/${SHA}/src/order.service.ts#L38`);
    expect(screen.getByRole('link', { name: 'src/order.controller.ts:30' })).toHaveAttribute(
      'href',
      `https://github.com/example/orders/blob/${SHA}/src/order.controller.ts#L30`
    );
    expect(mockGetCodeVersions).toHaveBeenCalledTimes(1);
    expect(mockGetCodeVersions.mock.calls[0][2]).toEqual([SHA]);
  });

  it('asks for no commit when the frames are compiled, and says what the app needs', async () => {
    mockGetServiceErrors.mockResolvedValue(
      response([
        group(0, {
          frames: ['OrderService.get (/app/dist/src/order.service.js)'],
          stack: [{ function: 'OrderService.get', file: '/app/dist/src/order.service.js', line: 38, inApp: true }],
          stackVersion: SHA,
        }),
      ])
    );
    renderErrors();

    await waitFor(() => expect(screen.getByText(/--enable-source-maps/)).toBeInTheDocument());
    expect(screen.getByText('/app/dist/src/order.service.js:38')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /order\.service/ })).not.toBeInTheDocument();
    expect(mockGetCodeVersions).not.toHaveBeenCalled();
  });

  it('describes failed requests and calls without an exception', () => {
    expect(whereText(group(0, { kind: 'status', spanKind: 'client', where: 'POST', peer: 'pay.example.com' }))).toBe(
      'Call POST to pay.example.com'
    );
    expect(whereText(group(0, { kind: 'status', spanKind: 'server', where: 'GET /a' }))).toBe('Request GET /a');
    expect(whereText(group(0, { frames: [] }))).toBe('in OrderService.get');
  });
});
