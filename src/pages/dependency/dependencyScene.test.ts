import { dependencySelector } from './dependencyScene';
import { formatTotal } from './DependencyViews';

describe('dependencySelector', () => {
  it('matches a host with or without its default port, a database name or a peer.service', () => {
    const sel = dependencySelector('geo.example.com');
    expect(sel).toContain('(span:kind=client || span:kind=producer)');
    expect(sel).toContain('span.server.address=~"^geo\\\\.example\\\\.com(:(443|80))?$"');
    expect(sel).toContain('span.db.name="geo.example.com"');
    expect(sel).toContain('span.peer.service="geo.example.com"');
  });

  it('matches an explicit port exactly', () => {
    expect(dependencySelector('db:5432')).toContain('span.server.address=~"^db:5432$"');
  });
});

describe('formatTotal', () => {
  it('picks a unit', () => {
    expect(formatTotal(5)).toBe('5.00 s');
    expect(formatTotal(90)).toBe('1.5 min');
    expect(formatTotal(7200)).toBe('2.0 h');
  });
});
