import { DataFrame, FieldType, formattedValueToString, getFieldDisplayName, getValueFormat } from '@grafana/data';

/**
 * "Explain this" sends the AI debugger a compact description of a chart: where it is, its
 * queries, its time range and, per series, the numbers someone reading the chart would notice
 * (last, mean, min, max and when, spikes, the biggest shift). Pure, so it is tested on its own.
 *
 * The size is bounded however big the chart is: at most MAX_SERIES series (the rest are only
 * named), MAX_SPIKES spikes per series, each query cut to MAX_QUERY_CHARS, and the whole text
 * to MAX_SUMMARY_CHARS. The backend caps it again (maxFocusChars).
 */

export const MAX_SERIES = 12;
export const MAX_SPIKES = 3;
export const MAX_QUERY_CHARS = 600;
export const MAX_SUMMARY_CHARS = 4000;

export interface ChartQuery {
  /** Datasource type, e.g. "tempo" or "prometheus". */
  datasource?: string;
  query: string;
}

export interface ChartSummaryInput {
  title: string;
  description?: string;
  unit?: string;
  /** Where the chart is, e.g. `endpoint "GET /cart" of service "checkout"`. */
  page: string;
  environment?: string;
  queries: ChartQuery[];
  fromMs: number;
  toMs: number;
  frames: DataFrame[];
}

export interface SeriesStats {
  name: string;
  points: number;
  first: number;
  last: number;
  min: number;
  max: number;
  maxAt: number;
  mean: number;
  /** Points well above the series' typical level, highest first. */
  spikes: Array<{ t: number; v: number }>;
  /** The largest level change, when the level after differs from before by half or more. */
  shift?: { at: number; before: number; after: number };
}

function median(sorted: number[]): number {
  if (sorted.length === 0) {
    return 0;
  }
  const mid = Math.floor(sorted.length / 2);
  return sorted.length % 2 ? sorted[mid] : (sorted[mid - 1] + sorted[mid]) / 2;
}

/** Numbers of one series. Undefined when it has no finite points. */
export function seriesStats(name: string, times: number[], values: number[]): SeriesStats | undefined {
  const pts: Array<{ t: number; v: number }> = [];
  for (let i = 0; i < Math.min(times.length, values.length); i++) {
    const t = Number(times[i]);
    const v = Number(values[i]);
    if (isFinite(t) && isFinite(v) && values[i] !== null) {
      pts.push({ t, v });
    }
  }
  if (pts.length === 0) {
    return undefined;
  }
  pts.sort((a, b) => a.t - b.t);
  let min = pts[0].v;
  let max = pts[0].v;
  let maxAt = pts[0].t;
  let sum = 0;
  for (const p of pts) {
    sum += p.v;
    if (p.v < min) {
      min = p.v;
    }
    if (p.v > max) {
      max = p.v;
      maxAt = p.t;
    }
  }
  const mean = sum / pts.length;

  // Spikes: well above the median by a robust spread (MAD), so one burst on a flat line counts
  // and ordinary noise does not.
  const sorted = pts.map((p) => p.v).sort((a, b) => a - b);
  const med = median(sorted);
  const mad = median(sorted.map((v) => Math.abs(v - med)).sort((a, b) => a - b)) * 1.4826;
  const threshold = med + Math.max(3 * mad, 0.5 * Math.abs(med), 1e-9);
  const spikes =
    pts.length >= 5
      ? pts
          .filter((p) => p.v > threshold)
          .sort((a, b) => b.v - a.v)
          .slice(0, MAX_SPIKES)
      : [];

  // The biggest step: the split that most separates the mean before from the mean after, with
  // at least three points on each side.
  let shift: SeriesStats['shift'];
  if (pts.length >= 6) {
    const prefix = [0];
    for (const p of pts) {
      prefix.push(prefix[prefix.length - 1] + p.v);
    }
    let best = 0;
    for (let i = 3; i <= pts.length - 3; i++) {
      const before = prefix[i] / i;
      const after = (prefix[pts.length] - prefix[i]) / (pts.length - i);
      const gap = Math.abs(after - before);
      if (gap > best) {
        best = gap;
        shift = { at: pts[i].t, before, after };
      }
    }
    if (shift) {
      const lo = Math.min(Math.abs(shift.before), Math.abs(shift.after));
      const hi = Math.max(Math.abs(shift.before), Math.abs(shift.after));
      if (hi === 0 || hi < lo * 1.5) {
        shift = undefined;
      }
    }
  }

  return {
    name,
    points: pts.length,
    first: pts[0].v,
    last: pts[pts.length - 1].v,
    min,
    max,
    maxAt,
    mean,
    spikes,
    shift,
  };
}

/** Every numeric series of the frames, named as the chart's legend names them. */
export function chartSeries(frames: DataFrame[]): SeriesStats[] {
  const out: SeriesStats[] = [];
  for (const frame of frames) {
    const time = frame.fields.find((f) => f.type === FieldType.time);
    if (!time) {
      continue;
    }
    for (const field of frame.fields) {
      if (field.type !== FieldType.number) {
        continue;
      }
      const name = getFieldDisplayName(field, frame, frames);
      const s = seriesStats(name, time.values as number[], field.values as number[]);
      if (s) {
        out.push(s);
      }
    }
  }
  return out;
}

function cut(s: string, max: number): string {
  return s.length > max ? `${s.slice(0, max - 1)}…` : s;
}

/** A time in UTC, to the minute (to the second for windows under two hours). */
function timeOf(ms: number, windowMs: number, withDate: boolean): string {
  const iso = new Date(ms).toISOString();
  const time = windowMs < 2 * 3600_000 ? iso.slice(11, 19) : iso.slice(11, 16);
  return withDate ? `${iso.slice(5, 10)} ${time}` : time;
}

/** The text "Explain this" sends for a chart, at most MAX_SUMMARY_CHARS long. */
export function summarizeChart(input: ChartSummaryInput): string {
  const window = Math.max(1, input.toMs - input.fromMs);
  const multiDay =
    new Date(input.fromMs).toISOString().slice(0, 10) !== new Date(input.toMs).toISOString().slice(0, 10);
  const fmt = getValueFormat(input.unit || 'none');
  // Grafana's own unit formatting with automatic decimals: "2.33 req/s", "1.2 ms".
  const val = (v: number) => formattedValueToString(fmt(v));
  const at = (t: number) => timeOf(t, window, multiDay);

  const lines: string[] = [];
  lines.push(
    `Chart "${input.title || 'untitled'}" on the page of ${input.page}${input.environment ? ` (environment ${input.environment})` : ''}.`
  );
  if (input.description) {
    lines.push(`What it shows: ${cut(input.description, 300)}`);
  }
  lines.push(
    `Window: ${new Date(input.fromMs).toISOString().slice(0, 16)}Z to ${new Date(input.toMs).toISOString().slice(0, 16)}Z.` +
      (input.unit ? ` Unit: ${input.unit}.` : '')
  );
  if (input.queries.length > 0) {
    lines.push(`Queries${input.queries[0].datasource ? ` (${input.queries[0].datasource})` : ''}:`);
    for (const q of input.queries.slice(0, 6)) {
      lines.push(`- ${cut(q.query.replace(/\s+/g, ' ').trim(), MAX_QUERY_CHARS)}`);
    }
  }

  const all = chartSeries(input.frames);
  if (all.length === 0) {
    lines.push('The chart shows no data in the window.');
    return lines.join('\n');
  }
  // Too many series: keep the largest, name the rest.
  const shown = all.length > MAX_SERIES ? [...all].sort((a, b) => b.max - a.max).slice(0, MAX_SERIES) : all;
  const hidden = all.filter((s) => !shown.includes(s)).sort((a, b) => b.max - a.max);
  lines.push(`Series (${all.length}, times UTC):`);
  for (const s of shown) {
    let line = `- ${cut(s.name, 120)}: last ${val(s.last)}, mean ${val(s.mean)}, min ${val(s.min)}, max ${val(s.max)} at ${at(s.maxAt)}, ${s.points} points`;
    if (s.spikes.length > 0) {
      line += `; spikes ${s.spikes.map((p) => `${at(p.t)} ${val(p.v)}`).join(', ')}`;
    }
    if (s.shift) {
      line += `; level from ~${val(s.shift.before)} before ${at(s.shift.at)} to ~${val(s.shift.after)} after`;
    }
    lines.push(line);
  }
  if (hidden.length > 0) {
    lines.push(`(${hidden.length} smaller series not shown: ${cut(hidden.map((s) => s.name).join(', '), 300)})`);
  }

  let text = lines.join('\n');
  if (text.length > MAX_SUMMARY_CHARS) {
    const end = text.lastIndexOf('\n', MAX_SUMMARY_CHARS - 24);
    text = `${text.slice(0, end > 0 ? end : MAX_SUMMARY_CHARS - 24)}\n(summary cut to size)`;
  }
  return text;
}
