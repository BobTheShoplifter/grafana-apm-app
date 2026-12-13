import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { FieldType, LoadingState, getDefaultTimeRange } from '@grafana/data';
import {
  EmbeddedScene,
  PanelBuilders,
  SceneDataTransformer,
  SceneFlexItem,
  SceneFlexLayout,
  SceneObject,
  SceneQueryRunner,
  SceneReactObject,
  SceneTimeRange,
  VizPanel,
  sceneGraph,
} from '@grafana/scenes';
import { ExplainChartAction, explainFocus, panelQueries, withExplain } from './ExplainChartAction';

const drawerProps: Array<Record<string, unknown>> = [];

jest.mock('../Investigate/InvestigateDrawer', () => ({
  InvestigateDrawer: (props: Record<string, unknown>) => {
    drawerProps.push(props);
    return <div data-testid="investigate-drawer">{String(props.focusTitle)}</div>;
  },
}));

let status: { available: boolean; model?: string } | null = { available: true, model: 'claude-opus-5-5' };
jest.mock('./useInvestigateStatus', () => ({ useInvestigateStatus: () => status }));

let mockCanRun = true;
jest.mock('../../api/investigate', () => ({ canRunInvestigation: () => mockCanRun }));

const T0 = Date.UTC(2026, 0, 5, 10, 0, 0);
const context = { namespace: 'shop', service: 'checkout', environment: 'prod', page: 'service "checkout"' };

function buildScene(headerActions?: React.ReactNode) {
  const runner = new SceneQueryRunner({
    datasource: { uid: 'tempo', type: 'tempo' },
    queries: [{ refId: 'A', queryType: 'traceql', query: '{resource.service.name="checkout"} | rate()' }],
  });
  const builder = PanelBuilders.timeseries()
    .setTitle('Requests')
    .setUnit('reqps')
    .setData(new SceneDataTransformer({ $data: runner, transformations: [] }));
  if (headerActions) {
    builder.setHeaderActions(headerActions);
  }
  const panel = builder.build();
  const other = PanelBuilders.timeseries().setTitle('Errors').build();
  const scene = new EmbeddedScene({
    $timeRange: new SceneTimeRange({ from: new Date(T0).toISOString(), to: new Date(T0 + 3 * 60_000).toISOString() }),
    body: new SceneFlexLayout({
      children: [new SceneFlexItem({ body: panel }), new SceneFlexItem({ body: other })],
    }),
  });
  return { scene, runner, panel, other };
}

function actionsOf(panel: VizPanel): SceneObject[] {
  const a = panel.state.headerActions;
  return (Array.isArray(a) ? a : [a]) as SceneObject[];
}

describe('withExplain', () => {
  it('gives every panel of the scene one Explain action, once', () => {
    const { scene, panel, other } = buildScene();
    withExplain(scene, context);
    withExplain(scene, context);
    for (const p of [panel, other]) {
      const actions = actionsOf(p);
      expect(actions).toHaveLength(1);
      expect(actions[0]).toBeInstanceOf(ExplainChartAction);
      expect(actions[0]?.parent).toBe(p);
    }
  });

  it('keeps a header action the panel already had', () => {
    const { scene, panel } = buildScene(<span>existing</span>);
    withExplain(scene, context);
    const actions = actionsOf(panel);
    expect(actions[0]).toBeInstanceOf(SceneReactObject);
    expect(actions[1]).toBeInstanceOf(ExplainChartAction);
  });
});

describe('explainFocus', () => {
  it('reads the query through the transformers and summarises the data over the time range', () => {
    const { scene, runner, panel } = buildScene();
    withExplain(scene, context);
    expect(panelQueries(panel)).toEqual([
      { datasource: 'tempo', query: '{resource.service.name="checkout"} | rate()' },
    ]);
    runner.setState({
      data: {
        state: LoadingState.Done,
        timeRange: getDefaultTimeRange(),
        series: [
          {
            length: 3,
            fields: [
              { name: 'Time', type: FieldType.time, config: {}, values: [T0, T0 + 60_000, T0 + 120_000] },
              { name: 'Value', type: FieldType.number, config: { displayName: 'Requests' }, values: [1, 4, 2] },
            ],
          },
        ],
      },
    });
    // Without activation the transformer has not run; read the runner's data as the panel's.
    jest.spyOn(sceneGraph, 'getData').mockReturnValue(runner);
    const open = explainFocus(panel, context);
    expect(open.title).toBe('Requests');
    expect(open.fromMs).toBe(T0);
    expect(open.toMs).toBe(T0 + 3 * 60_000);
    expect(open.focus).toContain('Chart "Requests" on the page of service "checkout" (environment prod).');
    expect(open.focus).toContain('Unit: reqps.');
    expect(open.focus).toMatch(/- Requests: last 2 req\/s, .*max 4 req\/s at 10:01:00/);
  });
});

describe('the Explain button', () => {
  beforeEach(() => {
    drawerProps.length = 0;
    status = { available: true, model: 'claude-opus-5-5' };
    mockCanRun = true;
  });

  it('opens the AI debugger with the chart as its focus', () => {
    const { scene, panel } = buildScene();
    withExplain(scene, { ...context, dependency: undefined });
    const action = actionsOf(panel)[0] as ExplainChartAction;
    render(<action.Component model={action} />);
    fireEvent.click(screen.getByRole('button', { name: /explain this/i }));
    expect(screen.getByTestId('investigate-drawer')).toHaveTextContent('Requests');
    const props = drawerProps[drawerProps.length - 1];
    expect(props).toMatchObject({
      service: 'checkout',
      namespace: 'shop',
      environment: 'prod',
      focusTitle: 'Requests',
    });
    expect(String(props.focus)).toContain('Chart "Requests"');
    expect(String(props.initialQuestion)).toMatch(/Explain this chart/);
  });

  it('is hidden while the AI debugger is not configured', () => {
    status = { available: false };
    const { scene, panel } = buildScene();
    withExplain(scene, context);
    const action = actionsOf(panel)[0] as ExplainChartAction;
    const { container } = render(<action.Component model={action} />);
    expect(container).toBeEmptyDOMElement();
  });

  it('is hidden for a user the backend would refuse (below Editor)', () => {
    mockCanRun = false;
    const { scene, panel } = buildScene();
    withExplain(scene, context);
    const action = actionsOf(panel)[0] as ExplainChartAction;
    const { container } = render(<action.Component model={action} />);
    expect(container).toBeEmptyDOMElement();
  });
});
