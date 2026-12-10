import { parseStatementTraces, statementTracesQuery } from './statementTraces';

describe('statementTraces', () => {
  it('asks for the newest spans with their status', () => {
    expect(statementTracesQuery('{resource.service.name="api" && span:kind=client}')).toBe(
      '{resource.service.name="api" && span:kind=client} | select(span:status) with (most_recent=true)'
    );
  });

  it('turns a search answer into statement runs, newest first', () => {
    const rows = parseStatementTraces(
      {
        traces: [
          {
            traceID: 'abc123def4567890abc123def45678',
            rootServiceName: 'api',
            rootTraceName: 'GET /bets',
            spanSet: {
              spans: [
                {
                  spanID: '1111222233334444',
                  startTimeUnixNano: '1700000000000000000',
                  durationNanos: '2500000',
                  attributes: [{ key: 'status', value: { stringValue: 'error' } }],
                },
              ],
            },
          },
          {
            traceID: 'ffff0000ffff0000ffff0000ffff0000',
            rootServiceName: 'worker',
            spanSets: [
              {
                spans: [
                  { spanID: '5555666677778888', startTimeUnixNano: '1700000060000000000', durationNanos: '1000000' },
                ],
              },
            ],
          },
          { traceID: 'no-span' },
        ],
      },
      5
    );
    expect(rows).toEqual([
      {
        traceId: 'ffff0000ffff0000ffff0000ffff0000',
        spanId: '5555666677778888',
        startMs: 1700000060000,
        durationMs: 1,
        root: 'worker',
        error: false,
      },
      {
        traceId: '00abc123def4567890abc123def45678',
        spanId: '1111222233334444',
        startMs: 1700000000000,
        durationMs: 2.5,
        root: 'api · GET /bets',
        error: true,
      },
    ]);
  });

  it('keeps at most the limit and survives an empty answer', () => {
    expect(parseStatementTraces(undefined, 5)).toEqual([]);
    const many = {
      traces: Array.from({ length: 8 }, (_, i) => ({
        traceID: `${i}`.padStart(32, 'a'),
        spanSet: { spans: [{ spanID: `${i}`.padStart(16, 'b'), startTimeUnixNano: `${i}000000` }] },
      })),
    };
    expect(parseStatementTraces(many, 3)).toHaveLength(3);
  });
});
