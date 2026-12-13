import React, { useCallback, useMemo, useState } from 'react';
import { config } from '@grafana/runtime';
import { Badge, Dropdown, IconButton, Menu } from '@grafana/ui';
import { ErrorTrackingGroup } from '../../../api/analytics';
import { getTriageStates, postTriageAction, TriageAction, TriageState } from '../../../api/client';
import { useFetch } from '../../../utils/useFetch';
import { shortVersion, timeAgo } from '../../endpoint/format';

/**
 * Triage for the Backend tab's error groups: resolve, ignore, reopen and assign, stored like
 * the Issues tab's (an event log in Grafana annotations, pkg/plugin/triage.go), keyed by the
 * group's fingerprint. A resolved group that happens again after it was resolved is Regressed.
 */

/** A group's state as the list shows it. */
export type GroupStatus = 'open' | 'regressed' | 'resolved' | 'ignored';

/** The list's views. */
export type TriageView = 'open' | 'resolved' | 'ignored' | 'all';

/**
 * A group's status from its triage state: resolved stays resolved until the group is seen
 * after the resolve, then it is regressed. lastSeen is the end of the group's newest trend
 * bucket (bucketMs wide), so only a bucket that starts at or after the resolve proves an error
 * since: the errors that led to the resolve share the bucket the resolve fell in. Pure.
 */
export function groupStatus(g: ErrorTrackingGroup, bucketMs: number, state?: TriageState): GroupStatus {
  if (!state || state.status === 'active') {
    return 'open';
  }
  if (state.status === 'ignored') {
    return 'ignored';
  }
  return g.lastSeen - Math.max(bucketMs, 0) >= (state.statusAt ?? state.updatedAt) ? 'regressed' : 'resolved';
}

/** Whether a status shows in a view. Open includes regressed: both need someone. Pure. */
export function inView(status: GroupStatus, view: TriageView): boolean {
  switch (view) {
    case 'open':
      return status === 'open' || status === 'regressed';
    case 'all':
      return true;
    default:
      return status === view;
  }
}

/** The service's triage states, with what this page changed on top. */
export function useErrorTriage(namespace: string, service: string) {
  const loaded = useFetch<Record<string, TriageState>>(() => getTriageStates(namespace, service), [namespace, service]);
  const [changed, setChanged] = useState<Record<string, TriageState>>({});
  const [failure, setFailure] = useState<string | null>(null);
  const states = useMemo(() => ({ ...(loaded.data ?? {}), ...changed }), [loaded.data, changed]);
  const act = useCallback(
    async (fingerprint: string, action: TriageAction) => {
      setFailure(null);
      try {
        const next = await postTriageAction(namespace, service, fingerprint, action);
        setChanged((prev) => ({ ...prev, [fingerprint]: next }));
      } catch (e) {
        setFailure(e instanceof Error ? e.message : 'The change was not saved. Try again.');
      }
    },
    [namespace, service]
  );
  return { states, act, failure, available: !loaded.error };
}

const STATUS_BADGE: Record<Exclude<GroupStatus, 'open'>, { text: string; color: 'red' | 'green' | 'darkgrey' }> = {
  regressed: { text: 'Regressed', color: 'red' },
  resolved: { text: 'Resolved', color: 'green' },
  ignored: { text: 'Ignored', color: 'darkgrey' },
};

/** The status and assignee pills next to a group's title. */
export function TriagePills({ status, state }: { status: GroupStatus; state?: TriageState }) {
  const badge = status === 'open' ? undefined : STATUS_BADGE[status];
  const by = state ? `${state.updatedBy || 'someone'} ${timeAgo(state.updatedAt)}` : '';
  return (
    <>
      {badge && (
        <Badge
          text={badge.text}
          color={badge.color}
          tooltip={
            status === 'regressed'
              ? `Resolved by ${by}${state?.resolvedInVersion ? ` in ${shortVersion(state.resolvedInVersion)}` : ''}, seen again since`
              : `${badge.text} by ${by}`
          }
        />
      )}
      {state?.assignee && <Badge text={`@${state.assignee}`} color="blue" tooltip={`Assigned to ${state.assignee}`} />}
    </>
  );
}

/** The row's triage actions. */
export function TriageMenu({
  group,
  status,
  state,
  version,
  onAction,
}: {
  group: ErrorTrackingGroup;
  status: GroupStatus;
  state?: TriageState;
  /** The latest version, for "resolved in". */
  version?: string;
  onAction: (fingerprint: string, action: TriageAction) => void;
}) {
  const me = config.bootData?.user?.login ?? '';
  const fp = group.fingerprint;
  const menu = (
    <Menu>
      {status !== 'resolved' && (
        <Menu.Item
          label={version ? `Resolve in ${shortVersion(version)}` : 'Resolve'}
          icon="check"
          onClick={() => onAction(fp, { action: 'resolve', resolvedInVersion: version })}
        />
      )}
      {status !== 'ignored' && (
        <Menu.Item label="Ignore" icon="eye-slash" onClick={() => onAction(fp, { action: 'ignore' })} />
      )}
      {status !== 'open' && (
        <Menu.Item label="Reopen" icon="history" onClick={() => onAction(fp, { action: 'unresolve' })} />
      )}
      {me && state?.assignee !== me && (
        <Menu.Item label="Assign to me" icon="user" onClick={() => onAction(fp, { action: 'assign', assignee: me })} />
      )}
      {state?.assignee && (
        <Menu.Item label="Unassign" icon="times" onClick={() => onAction(fp, { action: 'assign', assignee: '' })} />
      )}
    </Menu>
  );
  return (
    // The row opens the trace: the menu must not.
    <span onClick={(e) => e.stopPropagation()}>
      <Dropdown overlay={menu} placement="bottom-end">
        <IconButton name="ellipsis-v" tooltip="Resolve, ignore or assign" />
      </Dropdown>
    </span>
  );
}
