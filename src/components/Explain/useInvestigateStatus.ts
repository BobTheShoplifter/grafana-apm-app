import { useEffect, useState } from 'react';
import { InvestigateStatus, getInvestigateStatus } from '../../api/investigate';

// One status request per page load, shared by every chart's "Explain this". An unavailable
// answer is not kept, so a later mount asks again (the key may have been set meanwhile).
let pending: Promise<InvestigateStatus> | null = null;

/** Whether the AI debugger is configured, and its model; null while unknown. */
export function useInvestigateStatus(): InvestigateStatus | null {
  const [status, setStatus] = useState<InvestigateStatus | null>(null);
  useEffect(() => {
    let live = true;
    if (!pending) {
      pending = getInvestigateStatus().then((s) => {
        if (!s.available) {
          pending = null;
        }
        return s;
      });
    }
    pending.then((s) => live && setStatus(s));
    return () => {
      live = false;
    };
  }, []);
  return status;
}

/** Test hook: forget the shared answer. */
export function resetInvestigateStatus(): void {
  pending = null;
}
