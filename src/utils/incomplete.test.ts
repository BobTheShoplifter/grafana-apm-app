import { missingParts } from './incomplete';

describe('missingParts', () => {
  const labels = { rate: 'calls', error: 'error rates', p95: 'P95 latency', outRate: null };

  it('is empty when everything answered', () => {
    expect(missingParts(undefined, labels)).toEqual([]);
    expect(missingParts([], labels)).toEqual([]);
  });

  it('names the parts in the labels order, whatever order the backend sent', () => {
    expect(missingParts(['p95', 'rate'], labels)).toEqual(['calls', 'P95 latency']);
  });

  it('leaves out names that feed nothing on screen', () => {
    expect(missingParts(['outRate'], labels)).toEqual([]);
  });

  it('keeps a name it does not know, so a new one still warns', () => {
    expect(missingParts(['error', 'histogram'], labels)).toEqual(['error rates', 'histogram']);
  });

  it('says a label once when two names share it', () => {
    expect(missingParts(['a', 'b'], { a: 'calls', b: 'calls' })).toEqual(['calls']);
  });
});
