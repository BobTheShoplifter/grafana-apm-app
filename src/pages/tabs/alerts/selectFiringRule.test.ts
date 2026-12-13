import { ServiceAlertRule } from '../../../api/client';
import { selectFiringRule } from './selectFiringRule';

const rule = (source: 'mimir' | 'grafana', groupName: string, state: 'firing' | 'inactive'): ServiceAlertRule => ({
  name: 'HighErrorRate',
  state,
  severity: 'critical',
  summary: '',
  description: '',
  activeSince: '',
  activeCount: state === 'firing' ? 1 : 0,
  groupName,
  source,
  firingState: { state, activeCount: state === 'firing' ? 1 : 0, instances: [] },
});

describe('selectFiringRule', () => {
  const quiet = rule('mimir', 'shop', 'inactive');
  const firing = rule('grafana', 'shop-grafana', 'firing');
  const otherGroup = rule('grafana', 'checkout', 'firing');

  it('takes the rule of the given source and group', () => {
    expect(selectFiringRule([quiet, firing, otherGroup], 'HighErrorRate', 'grafana', 'checkout')).toBe(otherGroup);
    expect(selectFiringRule([quiet, firing, otherGroup], 'HighErrorRate', 'mimir', 'shop')).toBe(quiet);
  });

  it('takes an active rule of the name for a link with the name alone', () => {
    expect(selectFiringRule([quiet, firing], 'HighErrorRate')).toBe(firing);
    expect(selectFiringRule([quiet], 'HighErrorRate')).toBe(quiet);
  });

  it('falls back to the name when the source and group match nothing any more', () => {
    expect(selectFiringRule([quiet, firing], 'HighErrorRate', 'grafana', 'gone')).toBe(firing);
  });

  it('finds nothing for an unknown name', () => {
    expect(selectFiringRule([quiet, firing], 'Other')).toBeUndefined();
  });
});
