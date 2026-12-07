import React, { useEffect, useRef, useState } from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { RadioButtonGroup, useStyles2, useTheme2 } from '@grafana/ui';
import { LatencyBucket, LatencyDistribution } from '../../api/trafficShape';
import { formatMs } from './format';

const PAD = { left: 52, right: 12, top: 30, bottom: 26 };
const HEIGHT = 230;

/** The lower bound of bucket i: the previous bucket's bound (buckets are consecutive powers of two). */
function lowerBound(buckets: LatencyBucket[], i: number): number {
  return i > 0 ? buckets[i - 1].leMs : buckets[i].leMs / 2;
}

/**
 * Where a duration falls on the bucket axis, in buckets from the left edge (2.5 is half-way
 * through the third bucket), interpolated on a log scale like the buckets themselves. Pure,
 * for tests.
 */
export function bucketPosition(ms: number, buckets: LatencyBucket[]): number {
  if (buckets.length === 0 || !(ms > 0)) {
    return 0;
  }
  for (let i = 0; i < buckets.length; i++) {
    const hi = buckets[i].leMs;
    if (ms <= hi) {
      const lo = lowerBound(buckets, i);
      const f = ms <= lo ? 0 : Math.log2(ms / lo) / Math.log2(hi / lo);
      return i + f;
    }
  }
  return buckets.length;
}

/** "8.4ms–16.8ms". */
export function bucketLabel(buckets: LatencyBucket[], i: number): string {
  return `${formatMs(lowerBound(buckets, i))}–${formatMs(buckets[i].leMs)}`;
}

function useWidth<T extends HTMLElement>(): [React.RefObject<T>, number] {
  const ref = useRef<T>(null);
  const [width, setWidth] = useState(800);
  useEffect(() => {
    const el = ref.current;
    if (!el || typeof ResizeObserver === 'undefined') {
      return;
    }
    const observer = new ResizeObserver((entries) => setWidth(Math.max(320, entries[0].contentRect.width)));
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  return [ref, width];
}

/**
 * The histogram's first line: what it counts and where the buckets come from. `part` names the
 * part of the window it covers when that is not all of it ("the last 24 h of traces"). Pure.
 */
export function histogramCaption(d: LatencyDistribution, fromSpanMetrics?: boolean, part?: string): string {
  const n = Math.round(d.total).toLocaleString();
  if (part) {
    return `${n} requests in ${part}.`;
  }
  if (!fromSpanMetrics) {
    return `${n} requests, every one in the window.`;
  }
  const over =
    d.overflow && d.overflowMs
      ? ` ${Math.round(d.overflow).toLocaleString()} took over ${formatMs(d.overflowMs)}.`
      : '';
  return `${n} requests, every one in the window, in span metrics' latency buckets.${over}`;
}

/**
 * How long every request in the window took: one bar per power-of-two duration bucket (the
 * buckets Tempo counts in), with p50, p95 and p99 marked. The percentiles are the ones the
 * summary shows, computed from these same buckets.
 */
export function LatencyHistogram({
  distribution,
  fromSpanMetrics,
  part,
}: {
  distribution: LatencyDistribution;
  /** The buckets are span metrics' (a long window), not Tempo's. */
  fromSpanMetrics?: boolean;
  /** The part of the window the requests are from, when not all of it. */
  part?: string;
}) {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const [ref, width] = useWidth<HTMLDivElement>();
  const [scale, setScale] = useState<'linear' | 'log'>('linear');
  const { buckets, total } = distribution;

  if (buckets.length === 0 || total <= 0) {
    return <p className={styles.muted}>No requests in this window.</p>;
  }

  const plotW = width - PAD.left - PAD.right;
  const plotH = HEIGHT - PAD.top - PAD.bottom;
  const bw = plotW / buckets.length;
  const maxCount = Math.max(1, ...buckets.map((b) => b.count));
  const logMax = Math.log10(maxCount + 1);
  const barH = (n: number) =>
    n <= 0 ? 0 : scale === 'log' ? (Math.log10(n + 1) / logMax) * plotH : (n / maxCount) * plotH;
  const yTicks =
    scale === 'log'
      ? Array.from({ length: Math.floor(logMax) + 1 }, (_, i) => Math.pow(10, i)).filter((v) => v <= maxCount)
      : [0, 0.5, 1].map((f) => Math.round(f * maxCount));
  const yOf = (n: number) => PAD.top + plotH - barH(n);
  // Label every bucket when there is room, else every other one.
  const labelEvery = bw >= 52 ? 1 : 2;
  const markers = [
    { name: 'p50', ms: distribution.p50Ms, color: theme.visualization.getColorByName('green') },
    { name: 'p95', ms: distribution.p95Ms, color: theme.visualization.getColorByName('orange') },
    { name: 'p99', ms: distribution.p99Ms, color: theme.visualization.getColorByName('red') },
  ].filter((m) => m.ms > 0);

  return (
    <div>
      <div className={styles.head}>
        <span className={styles.muted}>
          {histogramCaption(distribution, fromSpanMetrics, part)}
          {markers.map((m) => ` ${m.name} ${formatMs(m.ms)}.`).join('')}
        </span>
        <RadioButtonGroup
          size="sm"
          value={scale}
          onChange={(v) => setScale(v === 'log' ? 'log' : 'linear')}
          options={[
            { label: 'Linear', value: 'linear' },
            { label: 'Log', value: 'log' },
          ]}
        />
      </div>
      <div ref={ref}>
        <svg width={width} height={HEIGHT} role="img" aria-label="Number of requests by duration">
          {yTicks.map((v) => (
            <g key={`y${v}`}>
              <line x1={PAD.left} x2={width - PAD.right} y1={yOf(v)} y2={yOf(v)} stroke={theme.colors.border.weak} />
              <text x={PAD.left - 6} y={yOf(v) + 4} textAnchor="end" className={styles.axis}>
                {v.toLocaleString()}
              </text>
            </g>
          ))}
          {buckets.map((b, i) => {
            const h = barH(b.count);
            return (
              <g key={b.leMs}>
                <rect
                  x={PAD.left + i * bw + 1}
                  y={PAD.top + plotH - h}
                  width={Math.max(1, bw - 2)}
                  height={h}
                  fill={theme.visualization.getColorByName('blue')}
                  fillOpacity={0.8}
                  data-testid="latency-bar"
                >
                  <title>{`${bucketLabel(buckets, i)}: ${Math.round(b.count).toLocaleString()} requests (${(
                    (b.count / total) *
                    100
                  ).toFixed(1)}%)`}</title>
                </rect>
                {i % labelEvery === 0 && (
                  <text
                    x={PAD.left + (i + 1) * bw}
                    y={HEIGHT - 6}
                    textAnchor={i === buckets.length - 1 ? 'end' : 'middle'}
                    className={styles.axis}
                  >
                    {formatMs(b.leMs)}
                  </text>
                )}
              </g>
            );
          })}
          {markers.map((m, i) => {
            const x = PAD.left + bucketPosition(m.ms, buckets) * bw;
            return (
              <g key={m.name}>
                <line
                  x1={x}
                  x2={x}
                  y1={PAD.top - 4}
                  y2={PAD.top + plotH}
                  stroke={m.color}
                  strokeWidth={1.5}
                  strokeDasharray="4 3"
                />
                {/* p95 one row lower, so it does not sit on a nearby p50 or p99. */}
                <text x={x} y={i % 2 === 1 ? 22 : 11} textAnchor="middle" className={styles.marker} fill={m.color}>
                  {m.name}
                </text>
              </g>
            );
          })}
        </svg>
      </div>
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  head: css`
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: ${theme.spacing(2)};
    margin-bottom: ${theme.spacing(1)};
  `,
  muted: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  axis: css`
    fill: ${theme.colors.text.secondary};
    font-size: 11px;
  `,
  marker: css`
    font-size: 11px;
    font-weight: ${theme.typography.fontWeightMedium};
  `,
});
