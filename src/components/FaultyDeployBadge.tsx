import React from 'react';
import { Badge } from '@grafana/ui';
import {
  FaultyDeploy,
  faultyDeployOf,
  FaultyDeploysResponse,
  getFaultyDeploys,
  previousVersionsText,
} from '../api/faultyDeploys';
import { useFetch } from '../utils/useFetch';

/** The faulty deploys of the environment, asked once a minute at most. */
export function useFaultyDeploys(environment?: string) {
  return useFetch<FaultyDeploysResponse>(() => getFaultyDeploys(environment), [environment]);
}

/** A red "Faulty deploy <version>" pill with the numbers, or nothing. */
export function FaultyDeployBadge({ deploy }: { deploy?: FaultyDeploy }) {
  if (!deploy) {
    return null;
  }
  return (
    <Badge
      text={`Faulty deploy ${deploy.version}`}
      color="red"
      icon="exclamation-triangle"
      tooltip={
        `Version ${deploy.version} started serving within the last hour and fails ${deploy.errorRate.toFixed(1)}% ` +
        `of its requests (${Math.round(deploy.requests)} in the last 10 minutes), against ` +
        `${deploy.beforeRate.toFixed(1)}% for ${previousVersionsText(deploy.previousVersions)} in the last hour. ` +
        'Compare the versions under Backend, Deployments.'
      }
    />
  );
}

/** The badge for one service, fetching the environment's faulty deploys itself. */
export function ServiceFaultyDeployBadge({
  service,
  namespace,
  environment,
}: {
  service: string;
  namespace?: string;
  environment?: string;
}) {
  const { data } = useFaultyDeploys(environment);
  return <FaultyDeployBadge deploy={faultyDeployOf(data?.deploys, service, namespace)} />;
}
