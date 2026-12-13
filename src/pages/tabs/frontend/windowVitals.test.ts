import { of } from 'rxjs';
import { getWindowVitals } from './windowVitals';

const mockFetch = jest.fn();
jest.mock('@grafana/runtime', () => ({
  getBackendSrv: () => ({ fetch: (options: unknown) => mockFetch(options) }),
}));

const frame = (value: number | null) => ({ frames: [{ data: { values: [[2_000_000], [value]] } }] });

describe('getWindowVitals', () => {
  beforeEach(() => mockFetch.mockReset());

  it('asks for each vital p75 over the picked window and keeps the measured ones', async () => {
    mockFetch.mockReturnValue(
      of({
        data: {
          results: {
            lcp: frame(2123.456),
            cls: frame(0.0512),
            // No observation in the window: histogram_quantile is NaN, sent as null.
            inp: frame(null),
            fcp: { frames: [] },
          },
        },
      })
    );

    const vitals = await getWindowVitals('mimir', 'app_name="shop"', 1_000_000, 1_000_000 + 3 * 3_600_000);

    expect(vitals).toEqual({ lcp: 2123.46, cls: 0.05 });
    const req = mockFetch.mock.calls[0][0];
    expect(req.url).toBe('/api/ds/query');
    expect(req.data.from).toBe('1000000');
    expect(req.data.to).toBe(String(1_000_000 + 3 * 3_600_000));
    const lcp = req.data.queries.find((q: any) => q.refId === 'lcp');
    expect(lcp).toMatchObject({ datasource: { uid: 'mimir' }, instant: true, range: false });
    expect(lcp.expr).toContain('[10800s]');
    expect(lcp.expr).toContain('app_name="shop"');
    expect(req.data.queries.map((q: any) => q.refId).sort()).toEqual(['cls', 'fcp', 'inp', 'lcp', 'ttfb']);
  });

  it('fails when a query fails, rather than read as no measurements', async () => {
    mockFetch.mockReturnValue(of({ data: { results: { lcp: { error: 'bad gateway' } } } }));
    await expect(getWindowVitals('mimir', 'app_name="shop"', 0, 3_600_000)).rejects.toThrow('bad gateway');
  });
});
