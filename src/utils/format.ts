/**
 * A request rate as "X.XX req/s"; under 0.1 req/s as requests per minute, so a quiet service
 * that is called reads "1.2 req/min" instead of "0.00 req/s".
 */
export function formatRate(rate: number): string {
  if (!isFinite(rate)) {
    return '–';
  }
  if (rate > 0 && rate < 0.1) {
    const perMin = rate * 60;
    return `${perMin.toFixed(perMin < 10 ? 1 : 0)} req/min`;
  }
  return `${rate.toFixed(2)} req/s`;
}

/**
 * An error rate (a percentage) as "X.X%"; under 1% with two decimals and under 0.01% as
 * "<0.01%", so a few errors never read "0.0%" next to a red error mark.
 */
export function formatErrorRate(rate: number): string {
  if (!isFinite(rate)) {
    return '–';
  }
  if (rate > 0 && rate < 0.01) {
    return '<0.01%';
  }
  if (rate > 0 && rate < 1) {
    return `${rate.toFixed(2)}%`;
  }
  return `${rate.toFixed(1)}%`;
}

/** Format a duration value with appropriate units */
export function formatDuration(value: number, unit: string): string {
  if (unit === 'ms') {
    if (value < 1) {
      return '< 1ms';
    }
    if (value >= 1000) {
      return `${(value / 1000).toFixed(1)}s`;
    }
    return `${Math.round(value)}ms`;
  }
  if (value < 0.001) {
    return '< 1ms';
  }
  if (value < 1) {
    return `${Math.round(value * 1000)}ms`;
  }
  return `${value.toFixed(1)}s`;
}
