import { DataFrame, FieldType } from '@grafana/data';
import {
  endpointSelectors,
  isErrorSeries,
  latencyName,
  labelValue,
  nameSeries,
  outboundSelector,
  peerName,
  percentileName,
  rollingShareBuckets,
  rollingShareWindow,
  shareWindowNote,
  timeShareFrames,
  topSeries,
  traceQLString,
} from './endpointScene';
import { SPAN_METRIC_PEER_LABELS } from './longRange';
import { formatMs, shortVersion, timeAgo } from './format';

function frame(refId: string, labels: Record<string, string>, points: Array<[number, number]>): DataFrame {
  return {
    refId,
    length: points.length,
    fields: [
      { name: 'time', type: FieldType.time, config: {}, values: points.map((p) => p[0]) },
      { name: 'value', type: FieldType.number, config: {}, labels, values: points.map((p) => p[1]) },
    ],
  };
}

describe('endpoint selectors', () => {
  it('quotes the endpoint name and scopes by namespace', () => {
    const sel = endpointSelectors('staging', 'api', 'GET /v1/"x"', 'server');
    expect(sel.ep).toBe(
      'resource.service.name="api" && resource.service.namespace="staging" && span:name="GET /v1/\\"x\\"" && span:kind=server'
    );
    expect(outboundSelector(sel, 'status=error')).toBe(
      '{resource.service.name="api" && resource.service.namespace="staging" && (span:kind=client || span:kind=producer) && status=error}'
    );
  });

  it('leaves the namespace out when there is none', () => {
    expect(endpointSelectors('', 'api', 'x', 'consumer').ep).toBe(
      'resource.service.name="api" && span:name="x" && span:kind=consumer'
    );
    expect(traceQLString('a\\b')).toBe('"a\\\\b"');
  });
});

describe('labels and names', () => {
  it('reads quoted and nil label values', () => {
    expect(labelValue({ a: '"mysql"' }, 'a')).toBe('mysql');
    expect(labelValue({ a: 'nil' }, 'a')).toBe('');
    expect(labelValue(undefined, 'a')).toBe('');
  });

  it('names downstream groups like the backend', () => {
    expect(peerName('mysql', 'db1', '')).toBe('mysql · db1');
    expect(peerName('redis', '', '')).toBe('redis');
    expect(peerName('', 'geo.example.com', '')).toBe('geo.example.com');
    expect(peerName('', 'mq', 'rabbitmq')).toBe('rabbitmq · mq');
    expect(peerName('', '', '')).toBe('unknown host');
  });

  it('turns quantile labels into pNN', () => {
    expect(percentileName('0.5')).toBe('p50');
    expect(percentileName('0.95')).toBe('p95');
    expect(percentileName('0.999')).toBe('p99.9');
  });

  it('sets display names on value fields only', () => {
    const [out] = nameSeries([frame('A', { p: '0.5' }, [[1, 1]])], (l) => percentileName(labelValue(l, 'p')));
    expect(out.fields[1].config.displayName).toBe('p50');
    expect(out.fields[0].config.displayName).toBeUndefined();
  });
});

describe('series names without refIds', () => {
  it('tells errors and max apart by their labels', () => {
    expect(isErrorSeries({ status: '"error"' })).toBe(true);
    expect(isErrorSeries({})).toBe(false);
    expect(latencyName({ p: '0.99' })).toBe('p99');
    expect(latencyName({})).toBe('max');
  });

  it('finds the total-time series by its missing peer labels, whatever its refId', () => {
    const frames = [
      frame('X', {}, [[1000, 4]]),
      frame('X', { 'span.db.system': '"redis"', 'span.server.address': 'nil', 'span.messaging.system': 'nil' }, [
        [1000, 1],
      ]),
    ];
    const out = timeShareFrames(frames, 'api');
    expect(out.map((f) => f.fields[1].values[0])).toEqual([75, 25]);
  });
});

const MIN = 60_000;

/** n buckets a minute apart from t=0. */
function minutes(values: number[]): Array<[number, number]> {
  return values.map((v, i) => [i * MIN, v]);
}

const db = { 'span.db.system': '"mysql"', 'span.server.address': '"db1"', 'span.messaging.system': 'nil' };
const values = (f: DataFrame) => f.fields[1].values as number[];

describe('timeShareFrames', () => {
  it('splits the requests into the service itself and its calls', () => {
    const frames = [
      frame('A', {}, [[1000, 10]]),
      frame('B', db, [[1000, 4]]),
      frame(
        'B',
        { 'span.db.system': 'nil', 'span.server.address': '"geo.example.com"', 'span.messaging.system': 'nil' },
        [[1000, 1]]
      ),
    ];
    const out = timeShareFrames(frames, 'api');
    expect(out.map((f) => f.fields[1].config.displayName)).toEqual(['api', 'mysql · db1', 'geo.example.com']);
    expect(out.map((f) => values(f)[0])).toEqual([50, 40, 10]);
    expect(out[0].fields[1].config.unit).toBe('percent');
  });

  it('leaves a steady split unchanged', () => {
    const out = timeShareFrames(
      [frame('A', {}, minutes(Array(12).fill(10))), frame('B', db, minutes(Array(12).fill(4)))],
      'api'
    );
    expect(values(out[0])).toEqual(Array(12).fill(60));
    expect(values(out[1])).toEqual(Array(12).fill(40));
  });

  it('spreads one slow call over the rolling window instead of a 0-100% jump', () => {
    const calls = Array(14).fill(0);
    calls[6] = 10; // one minute where the database took all the time
    const out = timeShareFrames([frame('A', {}, minutes(Array(14).fill(10))), frame('B', db, minutes(calls))], 'api');
    // 10 of the 50 request-seconds in each of the 5 windows that hold minute 6: 20%, not 100%.
    expect(values(out[1])).toEqual([0, 0, 0, 0, 0, 0, 20, 20, 20, 20, 20, 0, 0, 0]);
    expect(values(out[0])).toEqual([100, 100, 100, 100, 100, 100, 80, 80, 80, 80, 80, 100, 100, 100]);
  });

  it('weighs the window by traffic, not by bucket', () => {
    // 50% of a busy minute and 100% of a quiet one: 51/101 of the time, not the 75% average.
    const out = timeShareFrames([frame('A', {}, minutes([100, 1])), frame('B', db, minutes([50, 1]))], 'api');
    expect(values(out[1])[1]).toBeCloseTo((51 / 101) * 100);
  });

  it('sums at least 5 buckets and at least 5 minutes', () => {
    expect(rollingShareBuckets(MIN)).toBe(5);
    expect(rollingShareBuckets(10_000)).toBe(30);
    expect(rollingShareBuckets(6 * 3600_000)).toBe(5);
    expect(rollingShareWindow(MIN)).toBe('5-minute');
    expect(rollingShareWindow(15_000)).toBe('5-minute');
    expect(rollingShareWindow(6 * MIN)).toBe('30-minute');
    expect(rollingShareWindow(30 * MIN)).toBe('3-hour');
    expect(shareWindowNote(3600_000)).toMatch(/^5-minute rolling share/);
    // A 10-second bucket width: the window spans 30 of them.
    const tenSec = (v: number[]) => v.map((x, i): [number, number] => [i * 10_000, x]);
    const calls = Array(40).fill(0);
    calls[0] = 30;
    const out = timeShareFrames([frame('A', {}, tenSec(Array(40).fill(30))), frame('B', db, tenSec(calls))], 'api');
    expect(values(out[1])[29]).toBeCloseTo((30 / 900) * 100);
    expect(values(out[1])[30]).toBe(0);
  });

  it('scales parallel calls that add up to more than the request to 100%', () => {
    const frames = [
      frame('A', {}, [[1000, 2]]),
      frame('B', { 'span.server.address': '"a"' }, [[1000, 3]]),
      frame('B', { 'span.server.address': '"b"' }, [[1000, 1]]),
    ];
    const out = timeShareFrames(frames, 'api');
    const total = out.reduce((s, f) => s + values(f)[0], 0);
    expect(values(out[0])).toEqual([0]);
    expect(total).toBeCloseTo(100);
  });

  it('returns only the service when there are no calls', () => {
    const out = timeShareFrames([frame('A', {}, [[1000, 2]])], 'api');
    expect(out).toHaveLength(1);
    expect(values(out[0])).toEqual([100]);
  });

  it('reads span metrics peer labels, and a marked peer without any labels', () => {
    const frames = [
      frame('A', {}, [[1000, 10]]),
      frame('B', { db_system: 'mysql', server_address: 'db1', apm_peer: '1' }, [[1000, 3]]),
      frame('B', { apm_peer: '1' }, [[1000, 2]]),
    ];
    const out = timeShareFrames(frames, 'api', SPAN_METRIC_PEER_LABELS);
    expect(out.map((f) => [f.fields[1].config.displayName, values(f)[0]])).toEqual([
      ['api', 50],
      ['mysql · db1', 30],
      ['unknown host', 20],
    ]);
  });
});

describe('format helpers', () => {
  it('formats durations', () => {
    expect(formatMs(0.25)).toBe('250µs');
    expect(formatMs(12.34)).toBe('12.3ms');
    expect(formatMs(250)).toBe('250ms');
    expect(formatMs(1234)).toBe('1.23s');
  });

  it('formats ages and versions', () => {
    expect(timeAgo(0, 30_000)).toBe('just now');
    expect(timeAgo(0, 2 * 3600_000)).toBe('2 hours ago');
    expect(shortVersion('sha-e68b7a8e6212aabbccdd')).toBe('sha-e68b7a8e6212');
    expect(shortVersion('v1.2.3')).toBe('v1.2.3');
  });
});

describe('topSeries', () => {
  it('keeps the series with the largest total over the window, not per bucket', () => {
    const frames = [
      frame('A', { name: 'a' }, [
        [1, 10],
        [2, 0],
      ]),
      frame('A', { name: 'b' }, [
        [1, 3],
        [2, 3],
      ]),
      frame('A', { name: 'c' }, [
        [1, 1],
        [2, 1],
      ]),
    ];
    expect(topSeries(frames, 2).map((f) => f.fields[1].labels?.name)).toEqual(['a', 'b']);
    expect(topSeries(frames, 1, 'mean').map((f) => f.fields[1].labels?.name)).toEqual(['a']);
  });
});
