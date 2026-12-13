import React from 'react';
import { Alert } from '@grafana/ui';
import { usePluginDatasources } from '../../utils/datasources';

/**
 * Says that what a tab reads from Tempo is every environment's. TraceQL queries carry no
 * environment filter: an environment's traces are its own only when it has a Tempo datasource
 * no other environment shares. Shown while an environment is picked and it has none, so a
 * trace list or an error group is not taken for that environment's alone.
 */
export function TracesEnvNote({ environment }: { environment?: string }) {
  const ds = usePluginDatasources(environment || undefined);
  if (!environment || ds.isTracesEnvSpecific) {
    return null;
  }
  return (
    <Alert severity="info" title="Traces from every environment">
      Tempo is shared by every environment and trace queries are not filtered by one, so what is read from traces here
      is not only {environment}&apos;s. To split it, give {environment} a Tempo datasource of its own under
      per-environment datasources in the app settings.
    </Alert>
  );
}
