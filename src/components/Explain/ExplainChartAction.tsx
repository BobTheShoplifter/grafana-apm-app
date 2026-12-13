import React, { useState } from 'react';
import { Button } from '@grafana/ui';
import {
  SceneComponentProps,
  SceneObject,
  SceneObjectBase,
  SceneObjectState,
  SceneQueryRunner,
  SceneReactObject,
  VizPanel,
  sceneGraph,
} from '@grafana/scenes';
import { canRunInvestigation } from '../../api/investigate';
import { InvestigateDrawer } from '../Investigate/InvestigateDrawer';
import { ChartQuery, summarizeChart } from './chartSummary';
import { useInvestigateStatus } from './useInvestigateStatus';

/**
 * "Explain this" on a chart: opens the AI debugger with the chart as its focus (title, queries,
 * time range, where it is, and a summary of its series). Added to every panel of a scene by
 * withExplain, so a page gives all its charts the button with one call.
 */

export interface ExplainContext {
  /** The investigation's service (route). On a dependency page, the dependency's name. */
  service: string;
  namespace?: string;
  environment?: string;
  /** Where the charts are, e.g. `endpoint "GET /cart" of service "checkout"`. */
  page: string;
  /** Set on a dependency's page: the investigation is about this dependency. */
  dependency?: string;
}

export const EXPLAIN_QUESTION =
  'Explain this chart: what does it show, is anything unusual in it (spikes, drops, changes), and why?';

interface ExplainChartActionState extends SceneObjectState {
  context: ExplainContext;
}

interface OpenExplain {
  title: string;
  focus: string;
  fromMs: number;
  toMs: number;
}

/** The queries behind a panel: its data provider chain down to the query runner. */
export function panelQueries(panel: VizPanel): ChartQuery[] {
  let provider: SceneObject | undefined = panel.state.$data;
  for (let i = 0; provider && i < 10 && !(provider instanceof SceneQueryRunner); i++) {
    provider = (provider.state as { $data?: SceneObject }).$data;
  }
  if (!(provider instanceof SceneQueryRunner)) {
    return [];
  }
  const ds = provider.state.datasource?.type;
  const out: ChartQuery[] = [];
  for (const q of provider.state.queries) {
    const r = q as Record<string, unknown>;
    const text = [r.query, r.expr, r.labelSelector].find((v): v is string => typeof v === 'string' && v.trim() !== '');
    if (text) {
      out.push({ datasource: ds, query: text });
    }
  }
  return out;
}

/** The focus text for a panel as it is now: what it shows over its time range. */
export function explainFocus(panel: VizPanel, context: ExplainContext): OpenExplain {
  const range = sceneGraph.getTimeRange(panel).state.value;
  const data = sceneGraph.getData(panel).state.data;
  const fromMs = range.from.valueOf();
  const toMs = range.to.valueOf();
  const title = panel.state.title || 'Chart';
  const focus = summarizeChart({
    title,
    description: panel.state.description,
    unit: panel.state.fieldConfig?.defaults?.unit,
    page: context.page,
    environment: context.environment,
    queries: panelQueries(panel),
    fromMs,
    toMs,
    frames: data?.series ?? [],
  });
  return { title, focus, fromMs, toMs };
}

export class ExplainChartAction extends SceneObjectBase<ExplainChartActionState> {
  static Component = ExplainChartActionRenderer;
}

function ExplainChartActionRenderer({ model }: SceneComponentProps<ExplainChartAction>) {
  const { context } = model.useState();
  const status = useInvestigateStatus();
  const [open, setOpen] = useState<OpenExplain | null>(null);
  // Hidden while the AI debugger is not configured, and for users the backend refuses (below Editor).
  if (!status?.available || !canRunInvestigation()) {
    return null;
  }
  const panel = model.parent instanceof VizPanel ? model.parent : undefined;
  if (!panel) {
    return null;
  }
  return (
    <>
      <Button
        size="sm"
        variant="secondary"
        fill="text"
        icon="ai"
        tooltip="Ask the AI debugger what this chart shows and why"
        onClick={() => setOpen(explainFocus(panel, context))}
      >
        Explain this
      </Button>
      {open && (
        <InvestigateDrawer
          namespace={context.namespace ?? ''}
          service={context.service}
          environment={context.environment}
          fromMs={open.fromMs}
          toMs={open.toMs}
          model={status.model}
          focus={open.focus}
          focusTitle={open.title}
          dependency={context.dependency}
          initialQuestion={EXPLAIN_QUESTION}
          onClose={() => setOpen(null)}
        />
      )}
    </>
  );
}

/** Adds a header action to a panel, keeping the actions it already has. */
export function addHeaderAction(panel: VizPanel, action: SceneObject): void {
  const existing = panel.state.headerActions;
  let next: SceneObject[];
  if (!existing) {
    next = [action];
  } else if (Array.isArray(existing)) {
    next = [...existing, action];
  } else if (existing instanceof SceneObjectBase) {
    next = [existing, action];
  } else {
    next = [new SceneReactObject({ reactNode: existing as React.ReactNode }), action];
  }
  panel.setState({ headerActions: next });
}

/**
 * Gives every chart of a scene an "Explain this" button (hidden while the AI debugger is not
 * configured, and for users below Editor). Returns the scene, so a page wraps its builder call: withExplain(build(...), ctx).
 */
export function withExplain<T extends SceneObject>(scene: T, context: ExplainContext): T {
  for (const obj of sceneGraph.findAllObjects(scene, (o) => o instanceof VizPanel)) {
    const panel = obj as VizPanel;
    const has = (a: unknown) => a instanceof ExplainChartAction;
    const actions = panel.state.headerActions;
    if (has(actions) || (Array.isArray(actions) && actions.some(has))) {
      continue;
    }
    addHeaderAction(panel, new ExplainChartAction({ context }));
  }
  return scene;
}
