import { FieldType, toDataFrame } from '@grafana/data';
import { locationService } from '@grafana/runtime';
import { PROFILE_PAD_MS, openRequestProfile, profileTargetFromTrace, profileWindow } from './requestProfileTarget';

jest.mock('@grafana/runtime', () => ({ locationService: { partial: jest.fn() } }));

const tags = (pod: string, version: string) => [
  { key: 'service.namespace', value: 'shop' },
  { key: 'k8s.pod.name', value: pod },
  { key: 'service.version', value: version },
];

// A frontend request calling the checkout service.
const trace = toDataFrame({
  fields: [
    { name: 'spanID', type: FieldType.string, values: ['aaaa', 'bbbb'] },
    { name: 'parentSpanID', type: FieldType.string, values: ['', 'aaaa'] },
    { name: 'operationName', type: FieldType.string, values: ['GET /cart', 'POST /checkout'] },
    { name: 'serviceName', type: FieldType.string, values: ['frontend', 'checkout'] },
    { name: 'serviceTags', type: FieldType.other, values: [tags('frontend-1', 'v1'), tags('checkout-7f9-x2', 'v42')] },
    { name: 'startTime', type: FieldType.number, values: [1_000_000, 1_000_010] },
    { name: 'duration', type: FieldType.number, values: [250, 180] },
  ],
});

describe('profileTargetFromTrace', () => {
  it('takes the focused span: its service, pod, version and time', () => {
    expect(profileTargetFromTrace(trace, 'BBBB')).toEqual({
      service: 'checkout',
      namespace: 'shop',
      pod: 'checkout-7f9-x2',
      version: 'v42',
      spanName: 'POST /checkout',
      startMs: 1_000_010,
      durationMs: 180,
    });
  });

  it('falls back to the root span, then to the earliest span', () => {
    expect(profileTargetFromTrace(trace)?.service).toBe('frontend');
    expect(profileTargetFromTrace(trace, 'ffff')?.service).toBe('frontend');
    const partial = toDataFrame({
      fields: [
        { name: 'parentSpanID', type: FieldType.string, values: ['x', 'y'] },
        { name: 'serviceName', type: FieldType.string, values: ['late', 'early'] },
        { name: 'startTime', type: FieldType.number, values: [20, 10] },
        { name: 'duration', type: FieldType.number, values: [1, 1] },
      ],
    });
    expect(profileTargetFromTrace(partial)).toMatchObject({ service: 'early', startMs: 10 });
  });

  it('is undefined before the trace loads', () => {
    expect(profileTargetFromTrace(undefined)).toBeUndefined();
    expect(profileTargetFromTrace(toDataFrame({ fields: [] }))).toBeUndefined();
  });
});

describe('profileWindow', () => {
  it('pads the request a minute each side, in whole seconds', () => {
    expect(PROFILE_PAD_MS).toBe(60_000);
    expect(profileWindow(1_700_000_000_500, 1_200)).toEqual({ fromMs: 1_699_999_940_000, toMs: 1_700_000_062_000 });
  });
});

describe('openRequestProfile', () => {
  it('opens the trace drawer on the profile view in one URL update', () => {
    openRequestProfile('4BF92F3577B34DA6A3CE929D0E0E4736', '00F067AA0BA902B7');
    expect(locationService.partial).toHaveBeenCalledTimes(1);
    expect(locationService.partial).toHaveBeenCalledWith({
      traceId: '4bf92f3577b34da6a3ce929d0e0e4736',
      spanId: '00f067aa0ba902b7',
      traceView: 'profile',
    });
  });

  it('ignores an id that is not hex', () => {
    (locationService.partial as jest.Mock).mockClear();
    openRequestProfile('not-a-trace');
    expect(locationService.partial).not.toHaveBeenCalled();
  });
});
