import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { FieldType, LoadingState, PanelData, toDataFrame } from '@grafana/data';
import { TraceDrawer } from './TraceDrawer';

/**
 * The drawer's Profile tab: shown with a Pyroscope datasource, opened by `traceView=profile`,
 * and handed the loaded trace and the focused span. The scenes are mocked as in
 * TraceDrawer.test.tsx; the profile view itself is tested on its own.
 */

let traceData: PanelData | undefined;

jest.mock('@grafana/scenes', () => {
  const builder = () => {
    const options: Record<string, unknown> = {};
    const b: Record<string, unknown> = {};
    for (const m of ['setTitle', 'setDisplayMode', 'setData']) {
      b[m] = () => b;
    }
    b.setOption = (key: string, value: unknown) => ((options[key] = value), b);
    b.build = () => ({ state: { options }, onOptionsChange: jest.fn(), setState: jest.fn() });
    return b;
  };
  return {
    SceneTimeRange: jest.fn().mockImplementation((cfg: unknown) => cfg),
    SceneQueryRunner: jest.fn().mockImplementation((cfg: unknown) => ({
      ...(cfg as object),
      useState: () => ({ data: traceData }),
    })),
    SceneDataTransformer: jest.fn().mockImplementation((cfg: unknown) => cfg),
    EmbeddedScene: jest.fn().mockImplementation((cfg: unknown) => ({ ...(cfg as object), Component: () => null })),
    SceneFlexLayout: jest.fn().mockImplementation((cfg: unknown) => cfg),
    SceneFlexItem: jest.fn().mockImplementation((cfg: unknown) => cfg),
    PanelBuilders: { traces: builder, logs: builder },
  };
});

jest.mock('../../utils/timeRange', () => ({
  useTimeRange: () => ({ fromMs: 1_000_000, toMs: 2_000_000 }),
}));

let pyroscopeUid = 'pyro';
jest.mock('../Profiles/profileTypes', () => ({ usePyroscopeUid: () => pyroscopeUid }));

const profileProps: Array<Record<string, unknown>> = [];
jest.mock('../Profiles/RequestProfile', () => ({
  TraceProfileTab: (props: Record<string, unknown>) => {
    profileProps.push(props);
    return <div data-testid="trace-profile" />;
  },
}));

const TRACE = '4bf92f3577b34da6a3ce929d0e0e4736';

function Search() {
  return <div data-testid="search">{useLocation().search}</div>;
}

const renderDrawer = (search: string) =>
  render(
    <MemoryRouter initialEntries={[`/${search}`]}>
      <TraceDrawer tracesUid="tempo-uid" />
      <Search />
    </MemoryRouter>
  );

describe('TraceDrawer Profile tab', () => {
  beforeEach(() => {
    pyroscopeUid = 'pyro';
    profileProps.length = 0;
    traceData = {
      state: LoadingState.Done,
      series: [
        toDataFrame({
          fields: [
            { name: 'spanID', type: FieldType.string, values: ['aaaa'] },
            { name: 'parentSpanID', type: FieldType.string, values: [''] },
            { name: 'operationName', type: FieldType.string, values: ['GET /cart'] },
            { name: 'serviceName', type: FieldType.string, values: ['checkout'] },
            { name: 'startTime', type: FieldType.number, values: [1_500_000] },
            { name: 'duration', type: FieldType.number, values: [200] },
          ],
        }),
      ],
    } as unknown as PanelData;
  });

  it('opens on the profile from the URL, with the trace and the focused span', () => {
    renderDrawer(`?traceId=${TRACE}&spanId=aaaa&traceView=profile`);
    expect(screen.getByTestId('trace-profile')).toBeInTheDocument();
    expect(screen.getByTestId('trace-drawer-trace')).not.toBeVisible();
    const props = profileProps[profileProps.length - 1];
    expect(props).toMatchObject({ pyroscopeUid: 'pyro', spanId: 'aaaa', loading: false });
    expect(props.frame).toBe(traceData!.series[0]);
  });

  it('switches with the tabs, keeping the view in the URL', () => {
    renderDrawer(`?traceId=${TRACE}`);
    expect(screen.queryByTestId('trace-profile')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('tab', { name: /profile/i }));
    expect(screen.getByTestId('search')).toHaveTextContent('traceView=profile');
    expect(screen.getByTestId('trace-profile')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('tab', { name: /trace/i }));
    expect(screen.getByTestId('search')).not.toHaveTextContent('traceView');
    expect(screen.queryByTestId('trace-profile')).not.toBeInTheDocument();
  });

  it('has no Profile tab without Pyroscope, whatever the URL says', () => {
    pyroscopeUid = '';
    renderDrawer(`?traceId=${TRACE}&traceView=profile`);
    expect(screen.queryByRole('tab', { name: /profile/i })).not.toBeInTheDocument();
    expect(screen.queryByTestId('trace-profile')).not.toBeInTheDocument();
    expect(screen.getByTestId('trace-drawer-trace')).toBeVisible();
  });
});
