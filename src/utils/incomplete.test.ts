import { missingListParts, missingParts } from './incomplete';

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

describe('missingListParts', () => {
  const labels = { rate: 'calls', error: 'error rates', p95: 'P95 latency', outRate: null };
  const rowQueries = ['rate'];

  it('with rows, names every part, columns included', () => {
    expect(missingListParts(['p95'], labels, rowQueries, 2)).toEqual(['P95 latency']);
  });

  it('on an empty list, says nothing when only column queries got no answer', () => {
    expect(missingListParts(['p95', 'error'], labels, rowQueries, 0)).toEqual([]);
    expect(missingListParts(['outRate'], labels, rowQueries, 0)).toEqual([]);
    expect(missingListParts(undefined, labels, rowQueries, 0)).toEqual([]);
  });

  it('on an empty list, names the parts when a query that defines the rows got no answer', () => {
    expect(missingListParts(['p95', 'rate'], labels, rowQueries, 0)).toEqual(['calls', 'P95 latency']);
  });

  it('on an empty list, keeps a name it does not know, so a new one still warns', () => {
    expect(missingListParts(['histogram'], labels, rowQueries, 0)).toEqual(['histogram']);
  });
});
