import React from 'react';
import { ContextMenu, IconButton, Menu } from '@grafana/ui';
import { openTraceDrawer } from '../TraceDrawer/traceLinks';
import { usePyroscopeUid } from './profileTypes';
import { openRequestProfile } from './requestProfileTarget';

/** Whether "Profile" can be offered: a Pyroscope datasource was detected. */
export function useProfilingAvailable(): boolean {
  return usePyroscopeUid() !== '';
}

/** A request row's "Profile" action: the trace drawer on the request's profile. */
export function ProfileRequestButton({ traceId, spanId }: { traceId: string; spanId?: string }) {
  return (
    <IconButton
      name="fire"
      size="sm"
      aria-label="Profile"
      tooltip="Profile: the code the process ran during this request"
      onClick={(e) => {
        // The row itself opens the trace.
        e.stopPropagation();
        openRequestProfile(traceId, spanId);
      }}
    />
  );
}

/** The menu a scatter dot opens when the request can also be profiled. */
export function TracePointMenu({
  x,
  y,
  traceId,
  spanId,
  onClose,
}: {
  x: number;
  y: number;
  traceId: string;
  spanId?: string;
  onClose: () => void;
}) {
  return (
    <ContextMenu
      x={x}
      y={y}
      onClose={onClose}
      renderMenuItems={() => (
        <>
          <Menu.Item
            label="Open trace"
            icon="gf-traces"
            onClick={() => {
              onClose();
              openTraceDrawer(traceId, spanId);
            }}
          />
          <Menu.Item
            label="Profile"
            icon="fire"
            onClick={() => {
              onClose();
              openRequestProfile(traceId, spanId);
            }}
          />
        </>
      )}
    />
  );
}
