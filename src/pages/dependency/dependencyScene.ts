import { FieldColorModeId, Labels } from '@grafana/data';
import {
  CustomTransformOperator,
  EmbeddedScene,
  PanelBuilders,
  SceneDataProvider,
  SceneDataTransformer,
  SceneFlexItem,
  SceneFlexLayout,
  SceneQueryRunner,
  SceneTimeRange,
  behaviors,
} from '@grafana/scenes';
import { DashboardCursorSync, GraphDrawStyle, StackingMode } from '@grafana/schema';
import { map } from 'rxjs';
import { traceDrawerData } from '../../components/TraceDrawer/traceDrawerData';
import { labelValue, nameSeries, percentileName, traceQLString } from '../endpoint/endpointScene';

/**
 * The dependency page's charts, from TraceQL metrics over every client and producer span that
 * calls the dependency. Mirrors dependencySelector in depanalysis.go.
 */
export function dependencySelector(name: string): string {
  const host = name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const re = traceQLString(name.includes(':') ? `^${host}$` : `^${host}(:(443|80))?$`);
  const q = traceQLString(name);
  return (
    `(span:kind=client || span:kind=producer) && ` +
    `(span.server.address=~${re} || span.http.host=~${re} || span.net.peer.name=~${re} || span.db.name=${q} || span.peer.service=${q})`
  );
}

function tempoQuery(refId: string, query: string) {
  return { refId, queryType: 'traceql', query, metricsQueryType: 'range' };
}

function runner(tracesUid: string, queries: Array<ReturnType<typeof tempoQuery>>): SceneQueryRunner {
  return new SceneQueryRunner({ datasource: { uid: tracesUid, type: 'tempo' }, maxDataPoints: 120, queries });
}

const named =
  (name: (labels: Labels | undefined, refId?: string) => string): CustomTransformOperator =>
  () =>
  (source) =>
    source.pipe(map((frames) => nameSeries(frames, (l, f) => name(l, f.refId))));

function transformed($data: SceneDataProvider, op: CustomTransformOperator): SceneDataProvider {
  return traceDrawerData(new SceneDataTransformer({ $data, transformations: [op] }));
}

function bars() {
  return PanelBuilders.timeseries()
    .setCustomFieldConfig('drawStyle', GraphDrawStyle.Bars)
    .setCustomFieldConfig('fillOpacity', 85)
    .setCustomFieldConfig('lineWidth', 0)
    .setCustomFieldConfig('stacking', { mode: StackingMode.Normal, group: 'A' });
}

const fixed = (fixedColor: string) => ({ mode: FieldColorModeId.Fixed, fixedColor });
const palette = { mode: FieldColorModeId.PaletteClassic };

const row = (children: SceneFlexItem[]) => new SceneFlexLayout({ direction: 'row', children });

export interface DependencySceneInput {
  name: string;
  tracesUid: string;
  from: string;
  to: string;
}

/** Calls and errors, errors by type, latency percentiles, time spent per calling service. */
export function buildDependencySummaryScene({ name, tracesUid, from, to }: DependencySceneInput): EmbeddedScene {
  const sel = dependencySelector(name);
  const d = `{${sel}}`;
  const dErr = `{${sel} && status=error}`;
  const calls = runner(tracesUid, [
    tempoQuery('A', `{${sel} && status!=error} | rate()`),
    tempoQuery('B', `${dErr} | rate()`),
  ]);
  const errorsByType = runner(tracesUid, [
    tempoQuery('A', `${dErr} | rate() by (event.exception.type, span.error.type, span.http.response.status_code)`),
  ]);
  const latency = runner(tracesUid, [
    tempoQuery('A', `${d} | quantile_over_time(span:duration, .5, .75, .9, .95, .99)`),
    tempoQuery('B', `${d} | max_over_time(span:duration)`),
  ]);
  const timeByCaller = runner(tracesUid, [
    tempoQuery('A', `${d} | sum_over_time(span:duration) by (resource.service.name)`),
  ]);

  const errorName = (l: Labels | undefined) =>
    [
      labelValue(l, 'event.exception.type') || labelValue(l, 'span.error.type'),
      labelValue(l, 'span.http.response.status_code'),
    ]
      .filter(Boolean)
      .join(' · ') || 'error';

  return new EmbeddedScene({
    $timeRange: new SceneTimeRange({ from, to }),
    $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
    body: new SceneFlexLayout({
      direction: 'column',
      children: [
        row([
          new SceneFlexItem({
            height: 230,
            body: bars()
              .setTitle('Requests and errors')
              .setDescription('Every call to this dependency from every service, counted from all spans.')
              .setData(
                transformed(
                  calls,
                  named((_, refId) => (refId === 'B' ? 'Errors' : 'Requests'))
                )
              )
              .setUnit('reqps')
              .setOverrides((b) =>
                b
                  .matchFieldsWithName('Requests')
                  .overrideColor(fixed('blue'))
                  .matchFieldsWithName('Errors')
                  .overrideColor(fixed('red'))
              )
              .build(),
          }),
          new SceneFlexItem({
            height: 230,
            body: bars()
              .setTitle('Errors by type')
              .setData(transformed(errorsByType, named(errorName)))
              .setUnit('reqps')
              .setColor(palette)
              .build(),
          }),
        ]),
        row([
          new SceneFlexItem({
            height: 250,
            body: PanelBuilders.timeseries()
              .setTitle('Latency')
              .setDescription('Percentiles of every call in each interval, and the slowest one (max).')
              .setData(
                transformed(
                  latency,
                  named((l, refId) => (refId === 'B' ? 'max' : percentileName(labelValue(l, 'p'))))
                )
              )
              .setUnit('s')
              .setOverrides((b) =>
                b.matchFieldsWithName('max').overrideCustomFieldConfig('lineStyle', { fill: 'dash', dash: [4, 4] })
              )
              .build(),
          }),
          new SceneFlexItem({
            height: 250,
            body: PanelBuilders.timeseries()
              .setTitle('Total time spent by caller')
              .setDescription('Time the calling services spent waiting on this dependency, per interval.')
              .setData(
                transformed(
                  timeByCaller,
                  named((l) => labelValue(l, 'resource.service.name') || 'unknown')
                )
              )
              .setUnit('s')
              .setColor(palette)
              .setCustomFieldConfig('fillOpacity', 70)
              .setCustomFieldConfig('lineWidth', 0)
              .setCustomFieldConfig('stacking', { mode: StackingMode.Normal, group: 'A' })
              .build(),
          }),
        ]),
      ],
    }),
  });
}

/** Calls, p95 and errors for the busiest operations. */
export function buildDependencyOperationsScene({ name, tracesUid, from, to }: DependencySceneInput): EmbeddedScene {
  const sel = dependencySelector(name);
  const by = 'by (resource.service.name, span:name)';
  const opName = (l: Labels | undefined) =>
    `${labelValue(l, 'name') || 'unknown'} (${labelValue(l, 'resource.service.name') || 'unknown'})`;
  const calls = runner(tracesUid, [tempoQuery('A', `{${sel}} | rate() ${by} | topk(5)`)]);
  const p95 = runner(tracesUid, [tempoQuery('A', `{${sel}} | quantile_over_time(span:duration, .95) ${by} | topk(5)`)]);
  const errors = runner(tracesUid, [tempoQuery('A', `{${sel} && status=error} | rate() ${by} | topk(5)`)]);
  return new EmbeddedScene({
    $timeRange: new SceneTimeRange({ from, to }),
    $behaviors: [new behaviors.CursorSync({ sync: DashboardCursorSync.Crosshair })],
    body: row([
      new SceneFlexItem({
        height: 220,
        body: bars()
          .setTitle('Requests (top 5)')
          .setData(transformed(calls, named(opName)))
          .setUnit('reqps')
          .setColor(palette)
          .build(),
      }),
      new SceneFlexItem({
        height: 220,
        body: PanelBuilders.timeseries()
          .setTitle('p95 latency (top 5)')
          .setData(transformed(p95, named(opName)))
          .setUnit('s')
          .setColor(palette)
          .build(),
      }),
      new SceneFlexItem({
        height: 220,
        body: bars()
          .setTitle('Errors (top 5)')
          .setData(transformed(errors, named(opName)))
          .setUnit('reqps')
          .setColor(palette)
          .build(),
      }),
    ]),
  });
}
