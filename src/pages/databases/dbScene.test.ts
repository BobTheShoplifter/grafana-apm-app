import { DBTimeline } from '../../api/databases';
import { grafanaUnit, panelFrames, sceneKey } from './dbScene';
import { servicesByDigest, servicesNote } from './TopStatements';

const timeline: DBTimeline = {
  times: [0, 60_000],
  seconds: [60, 60],
  stepMs: 60_000,
  panels: [
    {
      key: 'threads',
      title: 'Threads',
      unit: 'short',
      description: '',
      series: [
        { name: 'running', values: [3, null] },
        { name: 'max_connections', values: [null, null] },
      ],
    },
    { key: 'latency', title: 'Command latency p99', unit: 'µs', description: '', series: [] },
  ],
};

describe('dbScene', () => {
  it('draws the series that have a value, one frame each', () => {
    const frames = panelFrames(timeline, timeline.panels[0]);
    expect(frames).toHaveLength(1);
    expect(frames[0].name).toBe('running');
    expect(frames[0].fields[1].values).toEqual([3, null]);
    expect(panelFrames(timeline, timeline.panels[1])).toEqual([]);
  });

  it('maps units and names a scene by its panels', () => {
    expect(grafanaUnit('ops')).toBe('ops');
    expect(grafanaUnit('µs')).toBe('µs');
    expect(grafanaUnit('count')).toBe('short');
    expect(sceneKey(timeline)).toBe('threads,latency');
  });
});

describe('statement services', () => {
  it('indexes services by digest and words the match', () => {
    const resp = {
      statements: [{ schema: 'shop', digest: 'aa11', services: [{ service: 'checkout', calls: 3 }] }],
      matched: 4,
      ambiguous: 2,
      unmatched: 1,
      hosts: ['orders-db.example.net'],
    };
    expect(servicesByDigest(resp).get('shop\u0000aa11')?.[0].service).toBe('checkout');
    expect(servicesNote(resp, 120)).toBe(
      'Services from traces of the tied hosts (orders-db.example.net): 4 statements matched exactly one digest, 2 fit more than one and are left out, 1 matched none. The exporter cuts digest texts at 120 characters, which leaves long statements ambiguous: a higher perf_schema.eventsstatements.digest_text_limit would match more.'
    );
    expect(servicesNote({ ...resp, note: 'No service is tied.' })).toBe('No service is tied.');
    expect(servicesNote(null)).toBeNull();
  });
});
