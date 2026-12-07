import {
  MIN_SLO_SAMPLES,
  SLO_WINDOW_DAYS,
  SloRawMetrics,
  computeSlo,
  formatSloTarget,
  sloFromDays,
  sloSelector,
} from './sloData';

describe('computeSlo', () => {
  const healthy: SloRawMetrics = { errorRatio: 0.0002, total: 1_000_000, windowDays: 30, errorRatio1h: 0.0001 };

  it('computes compliance, remaining budget and burn for a 99.9% target', () => {
    const r = computeSlo(healthy, 0.999);
    expect(r.enoughData).toBe(true);
    // compliance = (1 - 0.0002) * 100
    expect(r.compliancePct).toBeCloseTo(99.98, 5);
    // consumed = 0.0002 / 0.001 = 0.2 → 80% remaining
    expect(r.budgetRemainingPct).toBeCloseTo(80, 5);
    // burn = 0.0001 / 0.001
    expect(r.burnRate1h).toBeCloseTo(0.1, 5);
    expect(r.status).toBe('healthy');
  });

  it('classifies status by remaining budget (green >50, orange >20, red below)', () => {
    // remaining 40% (consumed 0.6 of budget)
    expect(computeSlo({ errorRatio: 0.0006, total: 1e6, windowDays: 30, errorRatio1h: 0 }, 0.999).status).toBe(
      'warning'
    );
    // remaining 10% → critical
    expect(computeSlo({ errorRatio: 0.0009, total: 1e6, windowDays: 30, errorRatio1h: 0 }, 0.999).status).toBe(
      'critical'
    );
  });

  it('reports a negative remaining budget when the SLO is overspent', () => {
    // stricter target: 0.0002 error against a 0.0001 budget = 200% consumed
    const r = computeSlo(healthy, 0.9999);
    expect(r.budgetRemainingPct).toBeCloseTo(-100, 5);
    expect(r.status).toBe('critical');
  });

  it('degrades to "not enough data" below the sample floor but still reports burn', () => {
    const r = computeSlo({ errorRatio: 0.0002, total: MIN_SLO_SAMPLES - 1, windowDays: 30, errorRatio1h: 0.05 }, 0.999);
    expect(r.enoughData).toBe(false);
    expect(r.compliancePct).toBeNull();
    expect(r.budgetRemainingPct).toBeNull();
    expect(r.status).toBe('unknown');
    // burn is independent of the compliance window
    expect(r.burnRate1h).toBeCloseTo(50, 5);
  });

  it('degrades when the window returned no traffic', () => {
    const r = computeSlo({ errorRatio: null, total: null, windowDays: null, errorRatio1h: null }, 0.999);
    expect(r.enoughData).toBe(false);
    expect(r.burnRate1h).toBeNull();
  });
});

describe('sloSelector', () => {
  it('includes namespace and single environment', () => {
    expect(sloSelector('my-svc', 'team-a', 'prod-gcp')).toBe(
      'service_name="my-svc", service_namespace="team-a", k8s_cluster_name="prod-gcp"'
    );
  });

  it('omits the namespace matcher when there is no namespace', () => {
    expect(sloSelector('my-svc', '')).toBe('service_name="my-svc"');
  });

  it('uses the configured label overrides, as the service scene does', () => {
    const labels = {
      serviceNameLabel: 'service',
      serviceNamespaceLabel: 'service_namespace',
      deploymentEnvLabel: 'deployment_environment',
    };
    expect(sloSelector('cdn', 'staging', 'stagingk8s', labels)).toBe(
      'service="cdn", service_namespace="staging", deployment_environment="stagingk8s"'
    );
  });

  it('uses a regex matcher for multiple environments', () => {
    expect(sloSelector('my-svc', 'team-a', 'prod-gcp,prod-fss')).toBe(
      'service_name="my-svc", service_namespace="team-a", k8s_cluster_name=~"prod-gcp|prod-fss"'
    );
  });
});

describe('formatSloTarget', () => {
  it('renders fractions as percentage labels', () => {
    expect(formatSloTarget(0.99)).toBe('99%');
    expect(formatSloTarget(0.995)).toBe('99.5%');
    expect(formatSloTarget(0.999)).toBe('99.9%');
    expect(formatSloTarget(0.9999)).toBe('99.99%');
  });
});

describe('sloFromDays', () => {
  const DAY = 86400;
  const midnight = 20_000 * DAY; // a UTC midnight
  const now = midnight + 6 * 3600; // 06:00
  const day = (n: number) => midnight - n * DAY; // point counting the day before it

  it('sums every day and today into one ratio', () => {
    const days = [
      {
        status: 'STATUS_CODE_UNSET',
        points: [
          [day(1), 900],
          [day(0), 1000],
        ] as Array<[number, number]>,
      },
      {
        status: 'STATUS_CODE_ERROR',
        points: [
          [day(1), 10],
          [day(0), 0],
        ] as Array<[number, number]>,
      },
    ];
    const today = [
      { status: 'STATUS_CODE_UNSET', points: [[now, 290]] as Array<[number, number]> },
      { status: 'STATUS_CODE_ERROR', points: [[now, 10]] as Array<[number, number]> },
    ];
    const r = sloFromDays(days, today, now);
    expect(r.total).toBe(2210);
    expect(r.errorRatio).toBeCloseTo(20 / 2210, 10);
    // The first point counts the day two days back; that day, yesterday and today make 3.
    expect(r.windowDays).toBe(3);
  });

  it('counts only the days that hold data, as a store with shorter retention returns', () => {
    const days = [
      {
        status: 'STATUS_CODE_UNSET',
        points: [
          [day(20), 0],
          [day(13), 50],
          [day(0), 50],
        ] as Array<[number, number]>,
      },
    ];
    expect(sloFromDays(days, [], now).windowDays).toBe(15);
  });

  it('never claims more than the asked window', () => {
    const days = [{ status: 'STATUS_CODE_UNSET', points: [[day(40), 5]] as Array<[number, number]> }];
    expect(sloFromDays(days, [], now).windowDays).toBe(SLO_WINDOW_DAYS);
  });

  it('reports no ratio without traffic', () => {
    expect(sloFromDays([], [], now)).toEqual({ errorRatio: null, total: null, windowDays: null });
  });
});
