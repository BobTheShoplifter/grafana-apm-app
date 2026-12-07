import { DataFrame, FieldType, LoadingState, PanelData, dateTime } from '@grafana/data';
import { ChartSeries, EndpointDetailResponse, SpanMetricsTimeline } from '../../api/client';

/**
 * Long windows. TraceQL metrics read every raw span in the window: tens of seconds for a day
 * or more, and nothing past Tempo's trace retention. Over windows longer than LONG_RANGE_MS the
 * backend reads span metrics instead (the counts and latency histograms Tempo's
 * metrics-generator writes from every span; pkg/plugin/longrange.go) and returns the charts'
 * series with the tables (`timeline`), so the charts send no queries of their own.
 */

/** Windows longer than this read span metrics (longRangeThreshold in the backend). */
export const LONG_RANGE_MS = 6 * 3600_000;

export function isLongRange(fromMs: number, toMs: number): boolean {
  return toMs - fromMs > LONG_RANGE_MS;
}

/** The window a timeline covers, for its panels' data. */
function timelineRange(t: SpanMetricsTimeline) {
  const from = t.times[0] ?? 0;
  const last = t.times.length - 1;
  const to = last >= 0 ? t.times[last] + (t.seconds[last] ?? 0) * 1000 : from;
  return { from: dateTime(from), to: dateTime(to), raw: { from: dateTime(from), to: dateTime(to) } };
}

/** One series as a frame: a time field and a named value field. */
export function seriesFrame(
  times: number[],
  name: string,
  values: Array<number | null>,
  labels?: Record<string, string>
): DataFrame {
  return {
    name,
    refId: name,
    length: times.length,
    fields: [
      { name: 'Time', type: FieldType.time, config: {}, values: times },
      { name: 'Value', type: FieldType.number, config: { displayName: name }, labels, values },
    ],
  };
}

/** Frames for chart series, values scaled (e.g. ms to s) and names mapped. */
export function chartFrames(
  times: number[],
  series: ChartSeries[],
  scale = 1,
  name: (n: string) => string = (n) => n
): DataFrame[] {
  return series.map((s) =>
    seriesFrame(
      times,
      name(s.name),
      s.values.map((v) => (v === null || v === undefined ? null : v * scale))
    )
  );
}

/** Panel data for frames over the timeline's window. */
export function timelineData(t: SpanMetricsTimeline, series: DataFrame[]): PanelData {
  return { series, state: LoadingState.Done, timeRange: timelineRange(t) };
}

const SECTION_NAMES: Record<string, string> = {
  callers: 'callers',
  'calls out': 'calls out',
  'error groups': 'error details',
  'span summary': 'span summary',
};

function joinWords(words: string[]): string {
  if (words.length <= 1) {
    return words.join('');
  }
  return `${words.slice(0, -1).join(', ')} and ${words[words.length - 1]}`;
}

function hours(ms: number): string {
  const h = ms / 3600_000;
  return h >= 1 ? `${Math.round(h)} h` : `${Math.max(1, Math.round(ms / 60_000))} min`;
}

/** "hourly", "3-hourly", "daily": the resolution of a span-metric answer. */
export function stepName(stepMs?: number): string {
  const h = Math.round((stepMs ?? 3600_000) / 3600_000);
  if (h >= 24) {
    return 'daily';
  }
  return h <= 1 ? 'hourly' : `${h}-hourly`;
}

/**
 * The one line a page shows when its numbers come from span metrics: their resolution, and
 * which parts still come from the traces and over how much of the window. Null for TraceQL
 * answers. Pure, for tests.
 */
export function spanMetricsNote(d: EndpointDetailResponse | null | undefined, fromMs: number): string | null {
  if (!d || d.source !== 'spanmetrics') {
    return null;
  }
  let note = `From span metrics (every request, ${stepName(d.metricsStepMs)} totals).`;
  const parts = joinWords([...(d.traceSections ?? []).map((s) => SECTION_NAMES[s] ?? s), 'pods', 'traces']);
  const label = parts.charAt(0).toUpperCase() + parts.slice(1);
  if (!d.traceFrom || !d.traceTo) {
    note += ` ${label}: none, traces are not kept this far back.`;
  } else if (d.traceFrom > fromMs + 60_000) {
    note += ` ${label}: last ${hours(d.traceTo - d.traceFrom)}.`;
  }
  return note;
}

/** "Last 24 h" for a part of a long window, or null when it is all of it. */
export function partOfWindow(from: number | undefined, to: number | undefined, fromMs: number): string | null {
  if (!from || !to || from <= fromMs + 60_000) {
    return null;
  }
  return `last ${hours(to - from)}`;
}
