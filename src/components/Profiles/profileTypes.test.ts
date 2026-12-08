import { nativeWorkHint, preferredProfileType } from './profileTypes';

describe('nativeWorkHint', () => {
  const types = ['wall:wall:nanoseconds:cpu:nanoseconds', 'process_cpu:cpu:nanoseconds:cpu:nanoseconds'];

  it('suggests the eBPF CPU profile when a frame lumps native work together', () => {
    expect(nativeWorkHint(types, types[0], [{ name: ':Non JS threads activity:0' }])).toBe(types[1]);
    expect(nativeWorkHint(types, types[0], [{ name: '(garbage collector)' }])).toBe(types[1]);
    expect(nativeWorkHint(types, types[0])).toBe(types[1]);
  });

  it('stays quiet otherwise', () => {
    expect(nativeWorkHint(types, types[0], [{ name: 'handleRequest' }])).toBeNull();
    expect(nativeWorkHint(types, types[1], [{ name: ':Non JS threads activity:0' }])).toBeNull();
    expect(nativeWorkHint([types[0]], types[0], [{ name: ':Non JS threads activity:0' }])).toBeNull();
  });
});

describe('preferredProfileType', () => {
  const wallCpu = 'wall:cpu:nanoseconds:wall:nanoseconds';
  const processCpu = 'process_cpu:cpu:nanoseconds:cpu:nanoseconds';
  it('opens a Node service on its own CPU profile even when an eBPF profiler adds process_cpu', () => {
    expect(preferredProfileType(['memory:inuse_space:bytes:inuse_space:bytes', processCpu, wallCpu])).toBe(wallCpu);
  });
  it('opens a Go service on process_cpu', () => {
    expect(preferredProfileType(['goroutine:goroutines:count:goroutine:count', processCpu])).toBe(processCpu);
  });
  it('falls back to the first type', () => {
    expect(preferredProfileType(['memory:inuse_space:bytes:space:bytes'])).toBe('memory:inuse_space:bytes:space:bytes');
  });
});
