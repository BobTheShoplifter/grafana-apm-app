/** Milliseconds as "850µs", "12.3ms", "1.24s". */
export function formatMs(ms: number): string {
  if (!isFinite(ms) || ms <= 0) {
    return '0ms';
  }
  if (ms < 1) {
    return `${Math.round(ms * 1000)}µs`;
  }
  if (ms < 100) {
    return `${ms.toFixed(1)}ms`;
  }
  if (ms < 1000) {
    return `${Math.round(ms)}ms`;
  }
  return `${(ms / 1000).toFixed(2)}s`;
}

/**
 * A percentile from span metrics: at the histogram's highest bucket (capMs) the true value is
 * at least that, so it reads "≥ 4.10s".
 */
export function formatLatency(ms: number, capMs?: number): string {
  return capMs && ms >= capMs ? `≥ ${formatMs(capMs)}` : formatMs(ms);
}

/** "3 minutes ago", "2 hours ago", "4 days ago". */
export function timeAgo(ms: number, now = Date.now()): string {
  const s = Math.max(0, Math.round((now - ms) / 1000));
  if (s < 60) {
    return 'just now';
  }
  const units: Array<[number, string]> = [
    [86400, 'day'],
    [3600, 'hour'],
    [60, 'minute'],
  ];
  for (const [secs, name] of units) {
    if (s >= secs) {
      const n = Math.floor(s / secs);
      return `${n} ${name}${n === 1 ? '' : 's'} ago`;
    }
  }
  return 'just now';
}

/** A version string short enough for a table cell: commit SHAs are cut to 12 characters. */
export function shortVersion(v: string): string {
  const sha = v.match(/^(sha-)?([0-9a-f]{13,})$/i);
  return sha ? `${sha[1] ?? ''}${sha[2].slice(0, 12)}` : v;
}
