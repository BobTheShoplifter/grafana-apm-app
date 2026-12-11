import { PLUGIN_BASE_URL } from '../../constants';
import { DBHostTie, DBServerRow, DBServiceCall, DBState, DBTiesResponse } from '../../api/databases';

/**
 * The Databases pages' logic, kept apart from the components for tests: the words a server and
 * its states are shown with, which services use it, how its numbers read and where its page is.
 */

const KIND_LABELS: Record<string, string> = { mysql: 'MySQL', redis: 'Redis', postgres: 'PostgreSQL' };

/** A server kind for people: "MySQL", "Redis", "PostgreSQL". */
export function kindLabel(kind: string): string {
  return KIND_LABELS[kind] ?? kind;
}

/** The db.system icon of a server kind (DepTypeIcon). */
export function kindIcon(kind: string): string {
  return kind === 'postgres' ? 'postgresql' : kind;
}

const STATE_LABELS: Record<string, string> = {
  down: 'Down',
  'not-reporting': 'Not reporting',
  busy: 'Busy',
  locks: 'Locks',
  'replica-lagging': 'Replica lagging',
  'replication-stopped': 'Replication stopped',
  'near-max-connections': 'Near max connections',
  evicting: 'Evicting',
  'near-max-memory': 'Near max memory',
  ambiguous: 'Ambiguous',
};

export function stateLabel(s: DBState): string {
  // Down earlier in the window but up at its end is informational, not an outage now.
  if (s.kind === 'down' && s.severity === 'info') {
    return 'Was down';
  }
  return STATE_LABELS[s.kind] ?? s.kind;
}

/** 0 for a server with a critical state, 1 warning, 2 otherwise: the attention sort. */
export function attentionRank(row: DBServerRow): number {
  let best = 2;
  for (const s of row.states) {
    if (s.severity === 'critical') {
      best = Math.min(best, 0);
    } else if (s.severity === 'warning') {
      best = Math.min(best, 1);
    }
  }
  return best;
}

/** Whether a server needs looking at: any state that is not informational. */
export function needsAttention(row: DBServerRow): boolean {
  return attentionRank(row) < 2;
}

/** The app path of a server's page. */
export function serverPagePath(id: string): string {
  return `databases/${encodeURIComponent(id)}`;
}

/** A link to a server's page from outside the router (a service's Database tab). */
export function databaseServerHref(id: string, params: { from?: string; to?: string; environment?: string }): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v) {
      q.set(k, v);
    }
  }
  const qs = q.toString();
  return `${PLUGIN_BASE_URL}/${serverPagePath(id)}${qs ? `?${qs}` : ''}`;
}

/**
 * A server's kind and name from its id (kind~scope~namespace~name): "MySQL orders-db (east)".
 * The id's name part is the exporter's job (and address); title, the server's name on the
 * Databases page, names the database instead when it is known.
 */
export function serverTitleOfId(id: string, title?: string): string {
  const [kind, scope, , name] = id.split('~');
  const where = scope && scope !== '_' ? ` (${scope})` : '';
  return `${kindLabel(kind)} ${title || name || id}${where}`;
}

/** The hosts tied to a server. */
export function hostsOf(ties: DBTiesResponse | null | undefined, id: string): DBHostTie[] {
  return (ties?.hosts ?? []).filter((h) => h.serverId === id);
}

/** The services tied to a server, busiest first, joined over the hosts they reach it by. */
export function usersOf(ties: DBTiesResponse | null | undefined, id: string): DBServiceCall[] {
  const byKey = new Map<string, DBServiceCall>();
  for (const h of hostsOf(ties, id)) {
    for (const s of h.services) {
      const k = `${s.service}\u0000${s.namespace ?? ''}\u0000${s.environment ?? ''}`;
      const cur = byKey.get(k);
      if (!cur) {
        byKey.set(k, { ...s });
        continue;
      }
      cur.calls += s.calls;
      cur.errors += s.errors;
      cur.rate += s.rate;
      cur.p95Ms = Math.max(cur.p95Ms ?? 0, s.p95Ms ?? 0) || undefined;
    }
  }
  return [...byKey.values()].sort((a, b) => b.calls - a.calls || a.service.localeCompare(b.service));
}

/**
 * The server a dependency (a database host) is tied to: only when every tie of that address
 * names the same server, so a short host name that resolves to different servers in different
 * namespaces links nowhere.
 */
export function serverOfHost(ties: DBTiesResponse | null | undefined, address: string): DBHostTie | undefined {
  const a = address.toLowerCase().replace(/\.$/, '');
  const hits = (ties?.hosts ?? []).filter((h) => h.address === a);
  if (hits.length === 0 || hits.some((h) => !h.serverId || h.serverId !== hits[0].serverId)) {
    return undefined;
  }
  return hits[0];
}

/** Whether a server matches the search: its name, namespace, scope, kind, hosts or users. */
export function matchesDbSearch(row: DBServerRow, users: DBServiceCall[], hosts: DBHostTie[], q: string): boolean {
  const needle = q.trim().toLowerCase();
  if (!needle) {
    return true;
  }
  const hay = [
    row.name,
    // The id keeps the exporter's job, which the name may no longer show.
    row.id,
    row.namespace ?? '',
    row.scope ?? '',
    row.environment ?? '',
    kindLabel(row.kind),
    ...users.map((u) => u.service),
    ...hosts.map((h) => h.address),
  ];
  return hay.some((h) => h.toLowerCase().includes(needle));
}

export type DbSortField = 'attention' | 'name' | 'kind' | 'throughput' | 'latency' | 'connections' | 'users';

/** The sortable values of a row. */
export function sortRow(
  row: DBServerRow,
  users: DBServiceCall[]
): { row: DBServerRow } & Record<DbSortField, string | number> {
  return {
    row,
    // Needing attention first in the default (descending) order, then the busiest.
    attention: (2 - attentionRank(row)) * 1e12 + (row.throughput ?? 0),
    name: row.name,
    kind: row.kind,
    throughput: row.throughput ?? -1,
    latency: row.latencyMs ?? -1,
    connections: connectionRatio(row) ?? -1,
    users: users.length,
  };
}

/** Peak connections over the limit (0..1), when both are known. */
export function connectionRatio(row: DBServerRow): number | undefined {
  if (row.connections === undefined || !row.maxConnections) {
    return undefined;
  }
  return row.connections / row.maxConnections;
}

/** "58 of 800", or the count alone without a limit. */
export function formatConnections(row: DBServerRow): string {
  if (row.connections === undefined) {
    return '–';
  }
  const used = Math.round(row.connections).toLocaleString('en-US');
  return row.maxConnections ? `${used} of ${Math.round(row.maxConnections).toLocaleString('en-US')}` : used;
}

/** "1.2 GiB". */
export function formatBytes(b: number): string {
  if (!isFinite(b) || b < 0) {
    return '–';
  }
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let i = 0;
  while (b >= 1024 && i < units.length - 1) {
    b /= 1024;
    i++;
  }
  return `${b.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

/** Microseconds as "35µs", "1.2ms". */
export function formatUs(us: number): string {
  if (!isFinite(us) || us <= 0) {
    return '–';
  }
  if (us >= 1000) {
    const ms = us / 1000;
    return ms >= 100 ? `${Math.round(ms)}ms` : `${ms.toFixed(1)}ms`;
  }
  return `${us < 10 ? us.toFixed(1) : Math.round(us)}µs`;
}

/** A share (0..1) as "12.5%". */
export function formatShare(v: number): string {
  if (!isFinite(v) || v <= 0) {
    return '0%';
  }
  const pct = v * 100;
  return pct >= 10 ? `${Math.round(pct)}%` : `${pct.toFixed(1)}%`;
}

/** Where the server runs, for its row: "east · prod · ns monitoring". */
export function whereText(row: DBServerRow): string {
  const parts: string[] = [];
  if (row.scope) {
    parts.push(row.scope);
  }
  if (row.environment) {
    parts.push(row.environment);
  }
  if (row.namespace) {
    parts.push(`ns ${row.namespace}`);
  }
  return parts.join(' · ');
}

/** The id of a statement in the URL: schema and digest. */
/** A statement flag's pill colour: what is wrong red, what costs orange, what only informs blue. */
export function flagColor(kind: string): 'red' | 'orange' | 'blue' {
  if (kind === 'errors' || kind === 'full_scan') {
    return 'red';
  }
  return kind === 'monitoring' ? 'blue' : 'orange';
}

export function statementParam(schema: string, digest: string): string {
  return `${schema}:${digest}`;
}

export function parseStatementParam(v: string | null): { schema: string; digest: string } | null {
  if (!v) {
    return null;
  }
  const i = v.lastIndexOf(':');
  if (i < 0) {
    return null;
  }
  const digest = v.slice(i + 1);
  // A MySQL digest (hex) or a Postgres queryid (a signed 64-bit integer).
  return /^[0-9a-fA-F]{8,128}$/.test(digest) || /^-?[0-9]{1,20}$/.test(digest)
    ? { schema: v.slice(0, i), digest }
    : null;
}

/** How a server's tied hosts were tied, for a tooltip. */
export function tieText(hosts: DBHostTie[]): string {
  return hosts.map((h) => `${h.address}${h.scope ? ` (${h.scope})` : ''}: ${h.matchedBy ?? ''}`).join('\n');
}
