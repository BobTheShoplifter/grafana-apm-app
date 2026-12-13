import { TrackedChange } from '../../api/whatChanged';
import { changeSubject, countByKind, durationLabel, filterChanges, offsetLabel, sortChanges } from './changeRows';

const change = (time: number, over: Partial<TrackedChange> = {}): TrackedChange => ({
  time,
  kind: 'restart',
  scope: 'service',
  title: `change at ${time}`,
  severity: 'info',
  source: 'kube-state-metrics',
  ...over,
});

describe('change rows', () => {
  it('sorts the nearest to the picked moment first, a cause before an effect at the same distance', () => {
    const at = 10_000;
    const sorted = sortChanges([change(9_000), change(10_120), change(9_880), change(12_000)], at);
    expect(sorted.map((c) => c.time)).toEqual([9_880, 10_120, 9_000, 12_000]);
  });

  it('sorts newest first without a moment', () => {
    expect(sortChanges([change(1), change(3), change(2)]).map((c) => c.time)).toEqual([3, 2, 1]);
  });

  it('filters hidden kinds and, when asked, the namespace-wide changes', () => {
    const cs = [change(1), change(2, { kind: 'event' }), change(3, { scope: 'namespace', kind: 'config' })];
    expect(filterChanges(cs, new Set(['event'])).map((c) => c.time)).toEqual([1, 3]);
    expect(filterChanges(cs, new Set(), false).map((c) => c.time)).toEqual([1, 2]);
  });

  it('counts by kind in the legend order', () => {
    const cs = [change(1, { kind: 'sync' }), change(2), change(3), change(4, { kind: 'deploy' })];
    expect(countByKind(cs)).toEqual([
      { kind: 'deploy', count: 1 },
      { kind: 'restart', count: 2 },
      { kind: 'sync', count: 1 },
    ]);
  });

  it('says how far a change is from the moment', () => {
    expect(offsetLabel(1_030, 1_000)).toBe('same minute');
    expect(offsetLabel(760, 1_000)).toBe('4m before');
    expect(offsetLabel(1_000 + 3 * 3600 + 300, 1_000)).toBe('3h 5m after');
    expect(durationLabel(2 * 86400)).toBe('2d');
  });

  it('never reads 60 minutes: they carry into the next hour', () => {
    expect(durationLabel(59 * 60 + 29)).toBe('59m');
    expect(durationLabel(59 * 60 + 30)).toBe('1h');
    expect(durationLabel(3 * 3600 + 59 * 60 + 30)).toBe('4h');
    expect(durationLabel(3 * 3600 + 59 * 60 + 29)).toBe('3h 59m');
    expect(durationLabel(-(3 * 3600 + 59 * 60 + 45))).toBe('4h');
    expect(durationLabel(23 * 3600 + 59 * 60 + 30)).toBe('1d');
  });

  it('names what changed', () => {
    expect(changeSubject(change(1, { object: 'pool-a' }))).toBe('pool-a');
    expect(changeSubject(change(1, { object: 'checkout-7d9f8-abcde', workload: 'checkout' }))).toBe(
      'checkout-7d9f8-abcde'
    );
    expect(changeSubject(change(1, { object: 'shared-flags', workload: 'checkout' }))).toBe('shared-flags (checkout)');
  });
});
