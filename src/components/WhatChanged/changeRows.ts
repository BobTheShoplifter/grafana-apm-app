import { dateTimeFormat } from '@grafana/data';
import { TRACKED_CHANGE_KINDS, TrackedChange, TrackedChangeKind } from '../../api/whatChanged';

/** Which changes a list shows: the kinds the legend shows, and the namespace's own when asked. Pure. */
export function filterChanges(
  changes: TrackedChange[],
  hidden: ReadonlySet<TrackedChangeKind>,
  includeNamespace = true
): TrackedChange[] {
  return changes.filter((c) => !hidden.has(c.kind) && (includeNamespace || c.scope !== 'namespace'));
}

/**
 * The list's order: nearest to `atSec` first when a moment was picked (a change just before it
 * ahead of one just after at the same distance: causes come first), else newest first. Pure.
 */
export function sortChanges(changes: TrackedChange[], atSec?: number): TrackedChange[] {
  const out = [...changes];
  if (atSec === undefined) {
    return out.sort((a, b) => b.time - a.time);
  }
  const dist = (c: TrackedChange) => Math.abs(c.time - atSec);
  return out.sort((a, b) => dist(a) - dist(b) || a.time - b.time);
}

/** How many changes of each kind, in the legend's order, kinds with none left out. Pure. */
export function countByKind(changes: TrackedChange[]): Array<{ kind: TrackedChangeKind; count: number }> {
  const counts = new Map<TrackedChangeKind, number>();
  for (const c of changes) {
    counts.set(c.kind, (counts.get(c.kind) ?? 0) + 1);
  }
  return TRACKED_CHANGE_KINDS.filter((k) => counts.has(k)).map((kind) => ({ kind, count: counts.get(kind)! }));
}

/** "45s", "12m", "3h 5m", "2d". */
export function durationLabel(sec: number): string {
  const s = Math.round(Math.abs(sec));
  if (s < 60) {
    return `${s}s`;
  }
  // Round to whole minutes first, then split: rounding the minutes of an hour on their own
  // read 59m30s as "60m" and 3h59m30s as "3h 60m".
  const minutes = Math.round(s / 60);
  if (minutes < 60) {
    return `${minutes}m`;
  }
  if (minutes < 1440) {
    const h = Math.floor(minutes / 60);
    const m = minutes % 60;
    return m ? `${h}h ${m}m` : `${h}h`;
  }
  return `${Math.round(s / 86400)}d`;
}

/** Where a change sits against the picked moment: "same minute", "4m before", "1h after". Pure. */
export function offsetLabel(changeSec: number, atSec: number): string {
  const d = changeSec - atSec;
  if (Math.abs(d) < 60) {
    return 'same minute';
  }
  return `${durationLabel(d)} ${d < 0 ? 'before' : 'after'}`;
}

/** A change's time: "14:05:32" today, "Dec 6, 14:05:32" on another day, in the user's time zone. */
export function changeTimeLabel(sec: number, nowMs = Date.now()): string {
  const ms = sec * 1000;
  const sameDay = dateTimeFormat(ms, { format: 'YYYY-MM-DD' }) === dateTimeFormat(nowMs, { format: 'YYYY-MM-DD' });
  return dateTimeFormat(ms, { format: sameDay ? 'HH:mm:ss' : 'MMM D, HH:mm:ss' });
}

/** What a change happened to, for the list: the object, and its workload when that says more. */
export function changeSubject(c: TrackedChange): string {
  if (c.object && c.workload && c.object !== c.workload && !c.object.startsWith(c.workload)) {
    return `${c.object} (${c.workload})`;
  }
  return c.object || c.workload || '';
}
