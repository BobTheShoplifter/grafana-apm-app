/**
 * ExceptionDrawer — section order (#69 P8), collapsed-by-default sections,
 * and the M6 user-feedback section. Session replay behavior is covered
 * separately in ExceptionDrawer.replay.test.tsx.
 */
import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { locationService } from '@grafana/runtime';
import { of, throwError } from 'rxjs';
import { ExceptionDrawer } from './ExceptionDrawer';
import * as client from '../../../../api/client';
import * as replayApi from '../replay/fetchReplay';

const mockFetch = jest.fn();

jest.mock('@grafana/runtime', () => ({
  getBackendSrv: () => ({ fetch: (options: unknown) => mockFetch(options) }),
  getAppEvents: () => ({ publish: jest.fn() }),
  locationService: {
    push: jest.fn(),
    partial: jest.fn(),
    getLocation: () => ({ pathname: '/a/nais-apm-app/services/team/api', search: '?tab=issues' }),
    getHistory: () => ({
      createHref: ({ pathname, search, hash }: { pathname: string; search?: string; hash?: string }) =>
        `${pathname}${search ?? ''}${hash ?? ''}`,
    }),
  },
}));

jest.mock('../../../../utils/datasources', () => ({
  usePluginLabelOverrides: () => ({}),
  usePluginDatasources: () => ({ tracesUid: 'tempo-uid', logsUid: 'loki-uid' }),
}));

jest.mock('../../../../api/client', () => ({
  ...jest.requireActual('../../../../api/client'),
  getTriageStates: jest.fn().mockResolvedValue({}),
  postTriageAction: jest.fn(),
  getFeedback: jest.fn().mockResolvedValue({ feedback: [] }),
  getIssueOccurrences: jest.fn(),
}));

jest.mock('../replay/fetchReplay', () => ({
  ...jest.requireActual('../replay/fetchReplay'),
  probeReplay: jest.fn().mockResolvedValue({ hasChunks: false, mode: null, chunkCount: 0 }),
  fetchReplay: jest.fn(),
}));

const getFeedback = client.getFeedback as jest.Mock;
const getIssueOccurrences = client.getIssueOccurrences as jest.Mock;
const probeReplay = replayApi.probeReplay as jest.Mock;

const exceptionLine =
  'timestamp=2026-07-03T10:00:00Z kind=exception type=TypeError value="boom" hash=abc123 ' +
  'stacktrace="at foo (bar.js:1:1)" session_id=sess-1 browser_name=Firefox browser_version=140 app_name=my-app';

// Same shape as exceptionLine but with a minified frame (deep column offset on
// a hashed cdn.nav.no bundle) — trips the #60 heuristic.
const minifiedExceptionLine =
  'timestamp=2026-07-03T10:00:00Z kind=exception type=TypeError value="boom" hash=abc123 ' +
  'stacktrace="at n (https://cdn.nav.no/team/app/1.2.3/assets/index-Bq7Za1.js:1:99213)" ' +
  'session_id=sess-1 browser_name=Firefox browser_version=140 app_name=my-app';

function minifiedFetchImpl(options: any) {
  const query: string = options?.params?.query ?? '';
  if (query.includes('hash=')) {
    return of({
      data: { data: { result: [{ stream: {}, values: [['1751536800000000000', minifiedExceptionLine]] }] } },
    });
  }
  return of({ data: { data: { result: [] } } });
}

function lokiFetchImpl(options: any) {
  const query: string = options?.params?.query ?? '';
  if (query.includes('hash=')) {
    // Occurrence query for the exception hash.
    return of({ data: { data: { result: [{ stream: {}, values: [['1751536800000000000', exceptionLine]] }] } } });
  }
  // Breadcrumbs query — empty session timeline is fine for these tests.
  return of({ data: { data: { result: [] } } });
}

function renderDrawer(environment?: string) {
  return render(
    <MemoryRouter initialEntries={['/?issueId=v1:abc123']}>
      <ExceptionDrawer
        hashes={['abc123']}
        service="my-app"
        namespace="ns"
        environment={environment}
        logsUid="loki-uid"
        selectedSessionId="sess-1"
        onSessionChange={jest.fn()}
        onClose={jest.fn()}
      />
    </MemoryRouter>
  );
}

beforeEach(() => {
  mockFetch.mockReset().mockImplementation(lokiFetchImpl);
  getFeedback.mockReset().mockResolvedValue({ feedback: [] });
  getIssueOccurrences.mockReset();
  probeReplay.mockReset().mockResolvedValue({ hasChunks: false, mode: null, chunkCount: 0 });
});

describe('opening effect (fetch-once regression)', () => {
  // Regression test: the main occurrence-fetch effect used to list the raw
  // `labelOverrides` object as a dependency even though the effect body only
  // ever reads the already-derived `clusterStream` string. `usePluginLabelOverrides`
  // is mocked here (as in the rest of this file) to return a fresh object on
  // every call — exactly what happens if the memoization it normally relies on
  // ever lapses. With the object in the deps array, every state update from the
  // fetch's own `.then()` produced a new render, which produced a new
  // `labelOverrides` reference, which re-triggered the effect — a
  // self-sustaining refetch loop (observed as 4+ calls before the fix, exactly
  // 1 after). Asserting call count here (not just eventual UI state) is the
  // only way to catch a loop like this, since every extra fetch resolves to
  // the same data and the UI looks correct regardless.
  it('fetches the exception occurrence query exactly once for a given issueId', async () => {
    renderDrawer();
    await screen.findByText(/boom/);

    // Give any spurious extra effect run a chance to fire and resolve before asserting.
    await new Promise((resolve) => setTimeout(resolve, 20));

    const occurrenceCalls = mockFetch.mock.calls.filter(([opts]: [any]) =>
      (opts?.params?.query ?? '').includes('hash=')
    );
    expect(occurrenceCalls).toHaveLength(1);
  });

  describe('alert routing context', () => {
    it('requires a single environment to enable the exception alert template', async () => {
      renderDrawer();
      expect(await screen.findByRole('button', { name: 'Create alert' })).toBeDisabled();
      expect(screen.getByText(/Select a team and exactly one environment/)).toBeInTheDocument();
    });

    it('enables the exception alert template for a scoped team and environment', async () => {
      renderDrawer('prod-gcp');
      expect(await screen.findByRole('button', { name: 'Create alert' })).toBeEnabled();
    });
  });
});

describe('section order (P8 drawer internal reorder)', () => {
  it('renders the stack trace above the collapsed context and breadcrumb sections', async () => {
    renderDrawer();
    await screen.findByText(/boom/);

    const stackHeading = screen.getByText('Stack Trace');
    const contextLabel = screen.getByText(/Occurrence context/);
    const breadcrumbLabel = screen.getByText(/Session timeline/);

    // DOCUMENT_POSITION_FOLLOWING means the compared node comes after `stackHeading`.
    expect(stackHeading.compareDocumentPosition(contextLabel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(stackHeading.compareDocumentPosition(breadcrumbLabel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it('shows a compact impact strip above the stack trace', async () => {
    renderDrawer();
    await screen.findByText(/boom/);

    const impactStrip = screen.getByText(/^1 occurrence$/);
    const stackHeading = screen.getByText('Stack Trace');
    expect(impactStrip.compareDocumentPosition(stackHeading) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByText(/^1 session$/)).toBeInTheDocument();
  });
});

describe('collapsed-by-default sections', () => {
  it('keeps occurrence context collapsed until toggled', async () => {
    renderDrawer();
    await screen.findByText(/boom/);

    expect(screen.queryByText('Aggregate Impact')).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Occurrence context/ }));

    expect(await screen.findByText('Aggregate Impact')).toBeInTheDocument();
    expect(screen.getByText('Most Recent Occurrence')).toBeInTheDocument();
  });

  it('keeps the session timeline collapsed until toggled', async () => {
    renderDrawer();
    await screen.findByText(/boom/);

    expect(screen.queryByText('No session events found.')).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Session timeline/ }));

    expect(await screen.findByText('No session events found.')).toBeInTheDocument();
  });
});

describe('user feedback section (M6)', () => {
  it('renders entries newest-first with category badge, message, email and page URL', async () => {
    const now = Date.now();
    getFeedback.mockResolvedValue({
      feedback: [
        { timeMs: now - 3 * 60_000, category: 'idea', message: 'Add dark mode' },
        {
          timeMs: now - 60_000,
          category: 'bug',
          message: 'Broken button',
          email: 'user@example.com',
          pageUrl: 'https://example.com/page.',
        },
        { timeMs: now - 2 * 60_000, category: 'other', message: 'Something else' },
      ],
    });

    renderDrawer();
    await screen.findByText(/boom/);

    const heading = await screen.findByText('User Feedback (3)');
    expect(heading).toBeInTheDocument();
    expect(screen.getByText('Broken button')).toBeInTheDocument();
    expect(screen.getByText('user@example.com')).toBeInTheDocument();
    expect(screen.getByText('https://example.com/page')).toBeInTheDocument(); // trailing "." stripped
    expect(screen.getByText('Add dark mode')).toBeInTheDocument();
    expect(screen.getByText('Something else')).toBeInTheDocument();
    expect(screen.getByText('bug')).toBeInTheDocument();
    expect(screen.getByText('idea')).toBeInTheDocument();
    expect(screen.getByText('other')).toBeInTheDocument();

    // Newest-first ordering: "Broken button" (1m ago) before "Something else" (2m ago) before "Add dark mode" (3m ago).
    const brokenButton = screen.getByText('Broken button');
    const somethingElse = screen.getByText('Something else');
    const addDarkMode = screen.getByText('Add dark mode');
    expect(brokenButton.compareDocumentPosition(somethingElse) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(somethingElse.compareDocumentPosition(addDarkMode) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it('caps display at 20 entries and notes how many more', async () => {
    const now = Date.now();
    const entries = Array.from({ length: 25 }, (_, i) => ({
      timeMs: now - i * 1000,
      category: 'bug',
      message: `Feedback ${i}`,
    }));
    getFeedback.mockResolvedValue({ feedback: entries });

    renderDrawer();
    await screen.findByText(/boom/);

    await screen.findByText('User Feedback (25)');
    expect(screen.getByText('+5 more')).toBeInTheDocument();
    expect(screen.getByText('Feedback 0')).toBeInTheDocument();
    expect(screen.queryByText('Feedback 20')).not.toBeInTheDocument();
  });

  it('hides the section entirely when there is no feedback', async () => {
    getFeedback.mockResolvedValue({ feedback: [] });
    renderDrawer();
    await screen.findByText(/boom/);

    await waitFor(() => expect(getFeedback).toHaveBeenCalled());
    expect(screen.queryByText(/User Feedback/)).not.toBeInTheDocument();
  });

  it('hides the section when the backend reports feedback unavailable', async () => {
    getFeedback.mockResolvedValue({
      feedback: [{ timeMs: Date.now(), category: 'bug', message: 'ignored' }],
      unavailable: true,
    });
    renderDrawer();
    await screen.findByText(/boom/);

    await waitFor(() => expect(getFeedback).toHaveBeenCalled());
    expect(screen.queryByText(/User Feedback/)).not.toBeInTheDocument();
  });

  it('hides the section when getFeedback rejects', async () => {
    getFeedback.mockRejectedValue(new Error('network error'));
    renderDrawer();
    await screen.findByText(/boom/);

    await waitFor(() => expect(getFeedback).toHaveBeenCalled());
    expect(screen.queryByText(/User Feedback/)).not.toBeInTheDocument();
  });

  it('calls getFeedback with the issue fingerprint and time range, no session filter', async () => {
    renderDrawer();
    await screen.findByText(/boom/);

    await waitFor(() =>
      expect(getFeedback).toHaveBeenCalledWith(
        'ns',
        'my-app',
        expect.any(Number),
        expect.any(Number),
        undefined,
        undefined,
        'v1:abc123'
      )
    );
  });
});

describe('server issues (#84)', () => {
  function renderServerDrawer(extraProps: Partial<React.ComponentProps<typeof ExceptionDrawer>> = {}) {
    return render(
      <MemoryRouter initialEntries={['/?issueId=v1:server1']}>
        <ExceptionDrawer
          hashes={[]}
          source="server"
          service="my-app"
          namespace="ns"
          logsUid="loki-uid"
          selectedSessionId=""
          onSessionChange={jest.fn()}
          onClose={jest.fn()}
          {...extraProps}
        />
      </MemoryRouter>
    );
  }

  const serverResponse = {
    fingerprint: 'v1:server1',
    shape: 'otlp',
    occurrences: [
      {
        timeMs: 1751536800000,
        pod: 'app-abc',
        level: 'error',
        message: 'connection refused',
        stacktrace: 'at Foo.bar(Foo.java:10)',
        version: '1.4.2',
        type: 'ConnectException',
        traceId: '4bf92f3577b34da6a3ce929d0e0e4736',
        spanId: 'span-9',
        attributes: { k8s_container_name: 'main', logger: 'com.example.Db' },
      },
      {
        timeMs: 1751536700000,
        pod: 'app-def',
        level: 'error',
        message: 'connection refused',
        type: 'ConnectException',
      },
    ],
    stats: { total: 2, pods: 2, firstSeenMs: 1751536700000, lastSeenMs: 1751536800000, versions: ['1.4.2'] },
  };

  it('fetches occurrences from the backend endpoint, not Loki directly', async () => {
    getIssueOccurrences.mockResolvedValue(serverResponse);
    renderServerDrawer();

    await screen.findByText(/^2 occurrences$/);
    expect(screen.getByText('Stack Trace')).toBeInTheDocument();
    expect(getIssueOccurrences).toHaveBeenCalledWith(
      'ns',
      'my-app',
      'v1:server1',
      expect.any(Number),
      expect.any(Number),
      undefined,
      // Narrowing hints: this drawer is rendered without title/type props, so
      // both are undefined — the backend then runs the unanchored scan.
      { title: undefined, type: undefined }
    );
    // Server path must not touch the browser hash→Loki query.
    const hashCalls = mockFetch.mock.calls.filter(([opts]: [any]) => (opts?.params?.query ?? '').includes('hash='));
    expect(hashCalls).toHaveLength(0);
  });

  it('forwards the group title and type as scan-narrowing hints', async () => {
    getIssueOccurrences.mockResolvedValue(serverResponse);
    renderServerDrawer({ title: 'ConnectException: connection refused', issueType: 'ConnectException' });

    await screen.findByText(/^2 occurrences$/);
    expect(getIssueOccurrences).toHaveBeenCalledWith(
      'ns',
      'my-app',
      'v1:server1',
      expect.any(Number),
      expect.any(Number),
      undefined,
      { title: 'ConnectException: connection refused', type: 'ConnectException' }
    );
  });

  it('shows the stack trace and a pod-based impact strip (not sessions)', async () => {
    getIssueOccurrences.mockResolvedValue(serverResponse);
    renderServerDrawer();

    await screen.findByText(/^2 occurrences$/);
    expect(screen.getByText('Stack Trace')).toBeInTheDocument();
    expect(screen.getByText(/^2 pods$/)).toBeInTheDocument();
    // No "sessions" wording for a server issue.
    expect(screen.queryByText(/session/i)).not.toBeInTheDocument();
  });

  it('renders pod / version / level in the occurrence context, no feedback fetch', async () => {
    getIssueOccurrences.mockResolvedValue(serverResponse);
    renderServerDrawer();
    await screen.findByText(/^2 occurrences$/);

    fireEvent.click(screen.getByRole('button', { name: /Occurrence context/ }));
    expect(await screen.findByText('Aggregate Impact')).toBeInTheDocument();
    expect(screen.getByText(/Distinct Pods/)).toBeInTheDocument();
    expect(screen.getAllByText('2 pods').length).toBeGreaterThan(0);
    // Feedback is a browser-only fetch — never called for server issues.
    expect(getFeedback).not.toHaveBeenCalled();
  });

  it('deep-links the occurrence to its exact trace (footer + context)', async () => {
    getIssueOccurrences.mockResolvedValue(serverResponse);
    renderServerDrawer();
    await screen.findByText(/^2 occurrences$/);

    // Footer "View this trace" opens the occurrence's trace in the trace drawer over
    // this one; its href is the same page with the drawer open, for a new tab.
    const traceLink = screen.getByRole('link', { name: /View this trace/ });
    expect(traceLink).toHaveAttribute(
      'href',
      '/a/nais-apm-app/services/team/api?tab=issues&traceId=4bf92f3577b34da6a3ce929d0e0e4736'
    );
    fireEvent.click(traceLink);
    expect(locationService.partial).toHaveBeenCalledWith({ traceId: '4bf92f3577b34da6a3ce929d0e0e4736', spanId: null });

    // The same trace is linked from the occurrence-context meta list.
    fireEvent.click(screen.getByRole('button', { name: /Occurrence context/ }));
    expect(await screen.findByText(/Trace:/)).toBeInTheDocument();
  });

  it('renders the structured-metadata attributes in the occurrence context', async () => {
    getIssueOccurrences.mockResolvedValue(serverResponse);
    renderServerDrawer();
    await screen.findByText(/^2 occurrences$/);

    fireEvent.click(screen.getByRole('button', { name: /Occurrence context/ }));
    expect(await screen.findByText(/k8s_container_name:/)).toBeInTheDocument();
    expect(screen.getByText('main')).toBeInTheDocument();
    expect(screen.getByText(/logger:/)).toBeInTheDocument();
    expect(screen.getByText('com.example.Db')).toBeInTheDocument();
  });

  it('shows the limited-detail hint for json/plaintext shapes, linking the backend-exceptions guide', async () => {
    getIssueOccurrences.mockResolvedValue({
      fingerprint: 'v1:server1',
      shape: 'json',
      occurrences: [{ timeMs: 1751536800000, pod: 'app-abc', level: 'warn', message: 'Failed to fetch decorator' }],
      stats: { total: 1, pods: 1, versions: [] },
    });
    renderServerDrawer();
    await screen.findByText(/^1 occurrence$/);

    expect(screen.getByText('Limited detail')).toBeInTheDocument();
    const link = screen.getByRole('link', { name: /Backend exceptions as issues/ });
    expect(link).toHaveAttribute('href', 'https://doc.nais.io/observability/apm/how-to/backend-exceptions-as-issues/');
  });

  it('does not show the limited-detail hint for the otlp (semconv) shape', async () => {
    getIssueOccurrences.mockResolvedValue(serverResponse);
    renderServerDrawer();
    await screen.findByText(/^2 occurrences$/);

    expect(screen.queryByText('Limited detail')).not.toBeInTheDocument();
  });

  it('surfaces an empty-result message when no occurrences match', async () => {
    getIssueOccurrences.mockResolvedValue({
      fingerprint: 'v1:server1',
      occurrences: [],
      stats: { total: 0, pods: 0, versions: [] },
    });
    renderServerDrawer();

    expect(await screen.findByText(/No matching server-log occurrences/)).toBeInTheDocument();
  });
});

describe('minified-stack hint (#60)', () => {
  it('shows a dismissible info alert with a diagnosis button and source-maps link on a minified stack', async () => {
    mockFetch.mockImplementation(minifiedFetchImpl);
    renderDrawer();
    await screen.findByText(/boom/);

    expect(await screen.findByText('This stack looks minified')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Run diagnosis/ })).toBeInTheDocument();

    const link = screen.getByRole('link', { name: /About source maps/ });
    expect(link).toHaveAttribute('href', 'https://doc.nais.io/observability/frontend/how-to/sourcemaps/');
  });

  it('does not show the minified alert for a clean, source-mapped stack', async () => {
    // Default lokiFetchImpl serves "at foo (bar.js:1:1)" — a clean frame.
    renderDrawer();
    await screen.findByText(/boom/);

    expect(screen.queryByText('This stack looks minified')).not.toBeInTheDocument();
  });
});

describe('contextual docs links', () => {
  it('links the triage controls to the triage-an-issue how-to', async () => {
    renderDrawer();
    await screen.findByText(/boom/);

    const link = screen.getByRole('link', { name: /How triage works/ });
    expect(link).toHaveAttribute('href', 'https://doc.nais.io/observability/apm/how-to/triage-an-issue/');
  });

  it('links the alert action to the create-alerts how-to', async () => {
    renderDrawer();
    await screen.findByText(/boom/);

    const link = screen.getByRole('link', { name: /About alert templates/ });
    expect(link).toHaveAttribute('href', 'https://doc.nais.io/observability/apm/how-to/create-alerts/');
  });

  it('links the feedback section to the collect-user-feedback how-to', async () => {
    getFeedback.mockResolvedValue({
      feedback: [{ timeMs: Date.now(), category: 'bug', message: 'Broken button' }],
    });
    renderDrawer();
    await screen.findByText(/boom/);

    const link = await screen.findByRole('link', { name: /Collect user feedback/ });
    expect(link).toHaveAttribute('href', 'https://doc.nais.io/observability/apm/how-to/collect-user-feedback/');
  });
});

describe('browser occurrence counts past the newest lines', () => {
  const oldestLine = exceptionLine.replace('2026-07-03T10:00:00Z', '2026-07-01T08:00:00Z');
  // The line query returns a full page (the newest 100), so more occurrences exist.
  function cappedFetchImpl(exact: 'ok' | 'fail') {
    return (options: any) => {
      const query: string = options?.params?.query ?? '';
      const url: string = options?.url ?? '';
      if (!query.includes('hash=')) {
        return of({ data: { data: { result: [] } } });
      }
      if (url.endsWith('/loki/api/v1/query')) {
        if (exact === 'fail') {
          return throwError(() => new Error('Loki said no'));
        }
        const series = (rows: Array<[Record<string, string>, string]>) =>
          of({ data: { data: { result: rows.map(([metric, v]) => ({ metric, value: [1751536800, v] })) } } });
        if (query.startsWith('sum by (app_version)')) {
          return series([
            [{ app_version: '1.9.0' }, '1234'],
            [{ app_version: '2.0.0' }, '4000'],
          ]);
        }
        if (query.startsWith('count(sum by (session_id)')) {
          return series([[{}, '321']]);
        }
        if (query.startsWith('count(sum by (user_email, user_username, user_id)')) {
          return series([[{}, '42']]);
        }
        if (query.startsWith('sum by (browser_name, browser_version)')) {
          return series([[{ browser_name: 'Firefox', browser_version: '140' }, '5234']]);
        }
        throw new Error(`unexpected metric query ${query}`);
      }
      if (options.params.direction === 'forward') {
        return of({ data: { data: { result: [{ stream: {}, values: [['1751356800000000000', oldestLine]] }] } } });
      }
      const values = Array.from({ length: 100 }, (_, i) => [`${1751536800000 - i * 1000}000000`, exceptionLine]);
      return of({ data: { data: { result: [{ stream: {}, values }] } } });
    };
  }

  it('counts the whole window with metric queries when the newest lines are a full page', async () => {
    mockFetch.mockImplementation(cappedFetchImpl('ok'));
    renderDrawer();
    expect(await screen.findByText(/^5234 occurrences$/)).toBeInTheDocument();
    expect(screen.getByText(/^321 sessions$/)).toBeInTheDocument();
    const metricQueries = mockFetch.mock.calls
      .map(([opts]: [any]) => opts)
      .filter((opts: any) => opts.url.endsWith('/loki/api/v1/query'));
    expect(metricQueries).toHaveLength(4);
    // The oldest line gives first seen.
    expect(mockFetch).toHaveBeenCalledWith(
      expect.objectContaining({ params: expect.objectContaining({ direction: 'forward', limit: '1' }) })
    );
    fireEvent.click(screen.getByRole('button', { name: /Occurrence context \(5234 occurrences\)/ }));
    expect(screen.getByText('42 identified')).toBeInTheDocument();
    expect(screen.getByText(/2\.0\.0, 1\.9\.0/)).toBeInTheDocument();
  });

  it('marks the counts as a lower bound when the window cannot be counted', async () => {
    mockFetch.mockImplementation(cappedFetchImpl('fail'));
    renderDrawer();
    expect(await screen.findByText(/^100\+ occurrences$/)).toBeInTheDocument();
    expect(screen.getByText(/^1\+ sessions$/)).toBeInTheDocument();
  });

  it('asks for no metric queries when the lines hold every occurrence', async () => {
    renderDrawer();
    await screen.findByText(/^1 occurrence$/);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(mockFetch.mock.calls.some(([opts]: [any]) => opts.url.endsWith('/loki/api/v1/query'))).toBe(false);
  });
});

describe('links out keep the page window', () => {
  it('opens the logs over the picked range, not the last 6h', async () => {
    render(
      <MemoryRouter initialEntries={['/?issueId=v1:abc123&from=now-7d&to=now-1d']}>
        <ExceptionDrawer
          hashes={['abc123']}
          service="my-app"
          namespace="ns"
          logsUid="loki-uid"
          selectedSessionId="sess-1"
          onSessionChange={jest.fn()}
          onClose={jest.fn()}
        />
      </MemoryRouter>
    );
    await screen.findByText(/boom/);

    const hrefs = screen
      .getAllByRole('link')
      .map((a) => a.getAttribute('href') ?? '')
      .filter((href) => href.includes('tab=logs'));
    expect(hrefs.length).toBeGreaterThan(0);
    for (const href of hrefs) {
      const params = new URLSearchParams(href.split('?')[1]);
      expect(params.get('from')).toBe('now-7d');
      expect(params.get('to')).toBe('now-1d');
    }
  });

  it('opens the logs and traces of a server issue over the picked range', async () => {
    getIssueOccurrences.mockResolvedValue({
      fingerprint: 'v1:server1',
      shape: 'otlp',
      occurrences: [{ timeMs: 1751536800000, pod: 'app-abc', type: 'IOException', message: 'disk full' }],
      stats: { total: 1, pods: 1, versions: [] },
    });
    render(
      <MemoryRouter initialEntries={['/?issueId=v1:server1&from=now-7d&to=now-1d']}>
        <ExceptionDrawer
          hashes={[]}
          source="server"
          service="my-app"
          namespace="ns"
          logsUid="loki-uid"
          selectedSessionId=""
          onSessionChange={jest.fn()}
          onClose={jest.fn()}
        />
      </MemoryRouter>
    );
    const logs = await screen.findByRole('link', { name: /View Raw Loki Log/ });
    expect(new URLSearchParams(logs.getAttribute('href')!.split('?')[1]).get('from')).toBe('now-7d');
    const traces = screen.getByRole('link', { name: /View traces with this exception/ });
    expect(decodeURIComponent(traces.getAttribute('href')!)).toContain('"from":"now-7d","to":"now-1d"');
  });
});

describe('page URL sent by the browser', () => {
  const lineWithPage = (pageUrl: string) => exceptionLine + ` page_url="${pageUrl}"`;
  const renderWithPage = async (pageUrl: string) => {
    mockFetch.mockImplementation((options: any) =>
      (options?.params?.query ?? '').includes('hash=')
        ? of({ data: { data: { result: [{ stream: {}, values: [['1751536800000000000', lineWithPage(pageUrl)]] }] } } })
        : of({ data: { data: { result: [] } } })
    );
    renderDrawer();
    await screen.findByText(/boom/);
    fireEvent.click(screen.getByRole('button', { name: /Occurrence context/ }));
  };

  it('links an http(s) page', async () => {
    await renderWithPage('https://shop.example.com/cart');
    expect(screen.getByRole('link', { name: 'https://shop.example.com/cart' })).toHaveAttribute(
      'href',
      'https://shop.example.com/cart'
    );
  });

  it('shows any other URL as text, never as a link', async () => {
    await renderWithPage('javascript:alert(1)');
    expect(screen.getByText('javascript:alert(1)')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'javascript:alert(1)' })).not.toBeInTheDocument();
  });
});
