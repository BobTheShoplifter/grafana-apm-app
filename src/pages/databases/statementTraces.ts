import { getBackendSrv } from '@grafana/runtime';
import { lastValueFrom } from 'rxjs';

/** One recent run of a statement: the client span that sent it, and the trace around it. */
export interface StatementTrace {
  traceId: string;
  /** The statement's own span, which the trace drawer focuses. */
  spanId: string;
  startMs: number;
  /** How long the statement took, as the client saw it. */
  durationMs: number;
  /** The trace's root: "service · operation", what the statement ran for. */
  root: string;
  error: boolean;
}

interface TempoKV {
  key: string;
  value?: { stringValue?: string };
}

interface TempoSearchSpan {
  spanID?: string;
  startTimeUnixNano?: string;
  durationNanos?: string;
  attributes?: TempoKV[];
}

interface TempoSearchTrace {
  traceID?: string;
  rootServiceName?: string;
  rootTraceName?: string;
  spanSet?: { spans?: TempoSearchSpan[] };
  spanSets?: Array<{ spans?: TempoSearchSpan[] }>;
}

/** The newest statement spans first, with the span status to show failures. */
export function statementTracesQuery(traceQL: string): string {
  return `${traceQL} | select(span:status) with (most_recent=true)`;
}

/** Tempo drops a trace ID's leading zeros in search results; the drawer and logs want all 32. */
function padTraceId(id: string): string {
  return id.length > 16 && id.length < 32 ? id.padStart(32, '0') : id;
}

/**
 * Tempo's /api/search answer as statement runs, newest first: one per trace, its first matched
 * span. Pure, for tests.
 */
export function parseStatementTraces(
  resp: { traces?: TempoSearchTrace[] } | undefined,
  limit: number
): StatementTrace[] {
  const out: StatementTrace[] = [];
  for (const t of resp?.traces ?? []) {
    const span = t.spanSet?.spans?.[0] ?? t.spanSets?.[0]?.spans?.[0];
    if (!t.traceID || !span?.spanID) {
      continue;
    }
    const status = span.attributes?.find((a) => a.key === 'status')?.value?.stringValue;
    out.push({
      traceId: padTraceId(t.traceID),
      spanId: span.spanID,
      startMs: Number(span.startTimeUnixNano ?? 0) / 1e6,
      durationMs: Number(span.durationNanos ?? 0) / 1e6,
      root: [t.rootServiceName, t.rootTraceName].filter(Boolean).join(' · '),
      error: status === 'error',
    });
  }
  return out.sort((a, b) => b.startMs - a.startMs).slice(0, limit);
}

/**
 * A service's recent runs of one statement, from Tempo through Grafana's datasource proxy as the
 * signed-in user (the same access Explore gives them).
 */
export async function fetchStatementTraces(
  tracesUid: string,
  traceQL: string,
  fromMs: number,
  toMs: number,
  limit = 5
): Promise<StatementTrace[]> {
  const resp = await lastValueFrom(
    getBackendSrv().fetch<{ traces?: TempoSearchTrace[] }>({
      url: `/api/datasources/proxy/uid/${encodeURIComponent(tracesUid)}/api/search`,
      params: {
        q: statementTracesQuery(traceQL),
        start: Math.floor(fromMs / 1000),
        end: Math.ceil(toMs / 1000),
        limit,
        spss: 1,
      },
      showErrorAlert: false,
    })
  );
  return parseStatementTraces(resp.data, limit);
}
