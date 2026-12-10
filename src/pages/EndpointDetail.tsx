import React from 'react';
import { useParams, useSearchParams } from 'react-router-dom';
import { css } from '@emotion/css';
import { GrafanaTheme2, PageLayoutType } from '@grafana/data';
import { PluginPage } from '@grafana/runtime';
import { Alert, Badge, useStyles2 } from '@grafana/ui';
import { EndpointKind } from '../api/client';
import { BackButton } from '../components/BackButton';
import { HeaderTimeControls } from '../components/HeaderTimeControls';
import { TraceDrawer } from '../components/TraceDrawer/TraceDrawer';
import { useCapabilities, datasourceStatus } from '../utils/capabilities';
import { usePluginDatasources, usePluginLabelOverrides } from '../utils/datasources';
import { sanitizeParam, tableViewParams, useAppNavigate } from '../utils/navigation';
import { WhatChangedDrawer } from '../components/WhatChanged/WhatChangedDrawer';
import { EndpointView, splitMethod } from './endpoint/EndpointView';

/**
 * One endpoint of a service on its own page: the endpoint view (EndpointView, which the service
 * page also shows in a panel) under a header with the way back to the service.
 */
function EndpointDetail() {
  const { namespace: rawNs = '_', service = '' } = useParams<{ namespace: string; service: string }>();
  const namespace = rawNs === '_' ? '' : rawNs;
  const [searchParams] = useSearchParams();
  const name = searchParams.get('name') ?? '';
  const kind: EndpointKind = searchParams.get('kind') === 'consumer' ? 'consumer' : 'server';
  const envFilter = sanitizeParam(searchParams.get('environment') ?? '');
  const styles = useStyles2(getStyles);
  const appNavigate = useAppNavigate();
  const ds = usePluginDatasources(envFilter || undefined);
  const labelOverrides = usePluginLabelOverrides();
  const { caps } = useCapabilities();

  const serviceHref = `services/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(service)}`;
  // Back to the tab the endpoint was opened from (the page passes it along as `tab`).
  const backTab = searchParams.get('tab') ?? '';
  const goService = () =>
    appNavigate(serviceHref, { environment: envFilter, tab: backTab, ...tableViewParams(searchParams) });

  const [method, path] = splitMethod(name);

  if (!name) {
    return (
      <PluginPage layout={PageLayoutType.Canvas}>
        <Alert severity="warning" title="No endpoint selected">
          Open an endpoint from a service&apos;s Server tab.
        </Alert>
      </PluginPage>
    );
  }

  return (
    <PluginPage layout={PageLayoutType.Canvas}>
      <div className={styles.page}>
        <div className={styles.header}>
          <BackButton label={service} onClick={goService} />
          <div className={styles.titleBlock}>
            <div className={styles.crumb}>
              <a
                className={styles.crumbLink}
                onClick={(e) => {
                  e.preventDefault();
                  goService();
                }}
                href="#"
              >
                {service}
              </a>
              <span> › {kind === 'consumer' ? 'consumer' : 'endpoint'}</span>
            </div>
            <h2 className={styles.title}>
              {method && <Badge text={method} color="blue" className={styles.method} />}
              <span className={styles.path}>{path}</span>
            </h2>
          </div>
          <div className={styles.headerRight}>
            <HeaderTimeControls />
          </div>
        </div>

        <EndpointView namespace={namespace} service={service} name={name} kind={kind} envFilter={envFilter} />
      </div>

      <WhatChangedDrawer namespace={namespace} service={service} environment={envFilter || undefined} />
      <TraceDrawer
        tracesUid={ds.tracesUid}
        logsUid={datasourceStatus(caps?.lokiByEnv, caps?.loki, envFilter)?.available !== false ? ds.logsUid : undefined}
        logsServiceLabel={labelOverrides.logsServiceNameLabel}
        clusterFilter={!ds.isLogsEnvSpecific ? envFilter || undefined : undefined}
        clusterLabel={labelOverrides.deploymentEnvLabel}
      />
    </PluginPage>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  page: css`
    display: flex;
    flex-direction: column;
    gap: ${theme.spacing(2)};
  `,
  header: css`
    display: flex;
    align-items: center;
    gap: ${theme.spacing(2)};
  `,
  titleBlock: css`
    display: flex;
    flex-direction: column;
    min-width: 0;
    flex: 1;
  `,
  crumb: css`
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
  crumbLink: css`
    color: ${theme.colors.text.link};
  `,
  title: css`
    margin: 0;
    display: flex;
    align-items: center;
    gap: ${theme.spacing(1)};
    font-size: ${theme.typography.h3.fontSize};
    min-width: 0;
  `,
  method: css`
    flex-shrink: 0;
  `,
  path: css`
    font-family: ${theme.typography.fontFamilyMonospace};
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  `,
  headerRight: css`
    margin-left: auto;
  `,
});

export default EndpointDetail;
