import { buildExploreUrl } from '../../../utils/explore';

/**
 * Explore URL listing the traces that ran one database statement: the backend's TraceQL
 * search for it (literals match any value), over the page's time range.
 */
export function queryTracesUrl(tracesUid: string, traceQL: string, fromMs: number, toMs: number): string {
  return buildExploreUrl({
    datasourceUid: tracesUid,
    queries: [{ refId: 'A', queryType: 'traceql', query: traceQL }],
    range: { from: String(Math.floor(fromMs)), to: String(Math.ceil(toMs)) },
  });
}

/** The statement, or a note when the instrumentation did not record its text. */
export function statementLabel(statement: string): string {
  return statement || '(statement not recorded)';
}
