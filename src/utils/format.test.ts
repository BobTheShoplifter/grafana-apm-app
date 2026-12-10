import { formatDuration, formatRate, formatErrorRate, formatPerTime } from './format';

describe('formatRate', () => {
  it('formats with 2 decimal places and req/s suffix', () => {
    expect(formatRate(1.5)).toBe('1.50 req/s');
    expect(formatRate(0)).toBe('0.00 req/s');
    expect(formatRate(123.456)).toBe('123.46 req/s');
  });

  it('shows a quiet but called service per minute instead of 0.00 req/s', () => {
    expect(formatRate(0.02)).toBe('1.2 req/min');
    expect(formatRate(0.099)).toBe('5.9 req/min');
    expect(formatRate(0.1)).toBe('0.10 req/s');
    expect(formatRate(NaN)).toBe('–');
  });
});

describe('formatErrorRate', () => {
  it('formats with 1 decimal place and % suffix', () => {
    expect(formatErrorRate(5.0)).toBe('5.0%');
    expect(formatErrorRate(0)).toBe('0.0%');
    expect(formatErrorRate(99.99)).toBe('100.0%');
    expect(formatErrorRate(1.04)).toBe('1.0%');
  });

  it('never shows a few errors as 0.0%', () => {
    expect(formatErrorRate(0.15)).toBe('0.15%');
    expect(formatErrorRate(0.03)).toBe('0.03%');
    expect(formatErrorRate(0.004)).toBe('<0.01%');
    expect(formatErrorRate(Infinity)).toBe('–');
  });
});

describe('formatDuration', () => {
  describe('millisecond unit', () => {
    it('formats sub-millisecond as "< 1ms"', () => {
      expect(formatDuration(0.5, 'ms')).toBe('< 1ms');
    });
    it('formats milliseconds', () => {
      expect(formatDuration(42, 'ms')).toBe('42ms');
    });
    it('formats large ms values as seconds', () => {
      expect(formatDuration(1500, 'ms')).toBe('1.5s');
    });
  });

  describe('second unit', () => {
    it('formats sub-millisecond as "< 1ms"', () => {
      expect(formatDuration(0.0005, 's')).toBe('< 1ms');
    });
    it('formats sub-second as ms', () => {
      expect(formatDuration(0.042, 's')).toBe('42ms');
    });
    it('formats seconds', () => {
      expect(formatDuration(1.5, 's')).toBe('1.5s');
    });
  });

  describe('edge cases', () => {
    it('handles NaN gracefully', () => {
      // NaN should not crash — the output is implementation-defined
      const result = formatDuration(NaN, 'ms');
      expect(typeof result).toBe('string');
    });
    it('handles Infinity', () => {
      const result = formatDuration(Infinity, 'ms');
      expect(typeof result).toBe('string');
    });
    it('handles negative values', () => {
      const result = formatDuration(-5, 'ms');
      expect(typeof result).toBe('string');
    });
    it('handles zero exactly', () => {
      expect(formatDuration(0, 'ms')).toBe('< 1ms');
      expect(formatDuration(0, 's')).toBe('< 1ms');
    });
    it('handles boundary at 1ms exactly', () => {
      expect(formatDuration(1, 'ms')).toBe('1ms');
    });
    it('handles boundary at 1000ms exactly', () => {
      expect(formatDuration(1000, 'ms')).toBe('1.0s');
    });
  });
});

describe('formatPerTime', () => {
  it('reads per second, minute or hour, whichever is at least 0.1', () => {
    expect(formatPerTime(2.5)).toBe('2.50/s');
    expect(formatPerTime(25)).toBe('25.0/s');
    expect(formatPerTime(0.1)).toBe('0.10/s');
    expect(formatPerTime(1 / 60)).toBe('1.0/min');
    expect(formatPerTime(30 / 60)).toBe('0.50/s');
    expect(formatPerTime(1 / 3600)).toBe('1.0/h');
    expect(formatPerTime(1 / 86400)).toBe('1.0/day');
    expect(formatPerTime(1 / (7 * 86400))).toBe('0.1/day');
  });

  it('reads a dash for nothing', () => {
    expect(formatPerTime(0)).toBe('–');
    expect(formatPerTime(NaN)).toBe('–');
  });
});
