import { ServiceAlertRule } from '../../../api/client';

/** Whether a rule has a firing-alert drawer to show: it is firing or pending. */
function isActive(rule: ServiceAlertRule): boolean {
  return rule.firingState?.state === 'firing' || rule.firingState?.state === 'pending';
}

/**
 * The rule the firing-alert drawer opens. Names are not unique: the list merges Mimir and
 * Grafana rules, and one name can sit in several groups. A row of the table names its source
 * and group too, and takes that rule; a link with the name alone takes an active rule of that
 * name before an inactive one. Pure.
 */
export function selectFiringRule(
  rules: ServiceAlertRule[],
  name: string,
  source?: string,
  group?: string
): ServiceAlertRule | undefined {
  const named = rules.filter((r) => r.name === name);
  if (source || group) {
    const exact = named.find((r) => (!source || (r.source ?? '') === source) && (!group || r.groupName === group));
    if (exact) {
      return exact;
    }
  }
  return named.find(isActive) ?? named[0];
}
