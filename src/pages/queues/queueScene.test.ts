import { QueueTimeline } from '../../api/queues';
import { queueChartFrames } from './queueScene';

const timeline: QueueTimeline = {
  times: [0, 60_000, 120_000],
  seconds: [60, 60, 60],
  publish: [null, 2, 3],
  process: [1, 2, 2],
  processErrors: [0, 0.5, 0],
  latency: [
    { name: '0.5', values: [5, 6, 7] },
    { name: '0.95', values: [20, 25, null] },
  ],
  ready: [0, 10, 40],
  unacked: [null, null, null],
  consumers: [2, 2, 0],
  timeInQueue: [{ name: '0.95', values: [null, 30, null] }],
  timeInQueueSamples: [0, 1, 0],
};

describe('queueChartFrames', () => {
  it('draws what the timeline has', () => {
    const f = queueChartFrames(timeline);
    const names = (frames: typeof f.rates) => frames.map((x) => x.name);
    expect(names(f.rates)).toEqual(['Published', 'Processed', 'Failed']);
    expect(names(f.backlog)).toEqual(['Ready']);
    expect(names(f.consumers)).toEqual(['Consumers']);
    expect(names(f.processing)).toEqual(['p50', 'p95']);
    expect(names(f.timeInQueue)).toEqual(['p95']);
    expect(f.rates[0].fields[1].values).toEqual([null, 2, 3]);
  });

  it('leaves the broker panels empty without broker metrics', () => {
    const f = queueChartFrames({
      ...timeline,
      publish: [null, null, null],
      processErrors: [0, 0, 0],
      ready: [null, null, null],
      consumers: [null, null, null],
    });
    expect(f.backlog).toEqual([]);
    expect(f.consumers).toEqual([]);
    expect(f.rates.map((x) => x.name)).toEqual(['Processed']);
  });
});
