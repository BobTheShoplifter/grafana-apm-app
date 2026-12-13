/**
 * The parts of an answer that the backend's `incomplete` names, in words a reader knows: each
 * name through `labels`, in the labels' order and once each (two names can share a label). A
 * name mapped to null feeds nothing on screen and is left out; a name `labels` does not know is
 * kept as it is, so a new one still warns. Pure.
 */
export function missingParts(incomplete: string[] | undefined, labels: Record<string, string | null>): string[] {
  if (!incomplete || incomplete.length === 0) {
    return [];
  }
  const out: string[] = [];
  const add = (part: string) => {
    if (!out.includes(part)) {
      out.push(part);
    }
  };
  for (const [name, label] of Object.entries(labels)) {
    if (label !== null && incomplete.includes(name)) {
      add(label);
    }
  }
  for (const name of incomplete) {
    if (!Object.prototype.hasOwnProperty.call(labels, name)) {
      add(name);
    }
  }
  return out;
}

/** The dependency list's queries (DependenciesResponse.incomplete), as missingParts labels. */
export const DEPENDENCY_QUERIES: Record<string, string | null> = {
  rate: 'dependencies from the service graph',
  sm_rate: 'dependencies from span metrics',
  error: 'error rates from the service graph',
  sm_error: 'error rates from span metrics',
  p95: 'P95 latency and impact',
};

/**
 * The connected-services queries (ConnectedServicesResponse.incomplete) that feed the callers,
 * as missingParts labels. The outbound ones feed nothing on screen.
 */
export const CALLER_QUERIES: Record<string, string | null> = {
  inRate: 'callers from the service graph',
  smInRate: 'callers from span metrics',
  inErr: 'caller error rates from the service graph',
  smInErr: 'caller error rates from span metrics',
  inP95: 'caller P95 latency',
  outRate: null,
  outErr: null,
  outP95: null,
  smOutRate: null,
  smOutErr: null,
};
