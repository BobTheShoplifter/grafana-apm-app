import { nativeWorkHint } from './profileTypes';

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
