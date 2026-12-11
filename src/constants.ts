import pluginJson from './plugin.json';

export const PLUGIN_BASE_URL = `/a/${pluginJson.id}`;

export enum ROUTES {
  Services = 'services',
  Jobs = 'jobs',
  ServiceMap = 'service-map',
  Favorites = 'favorites',
  OpsStatus = 'ops',
  NamespaceOverview = 'namespaces/:namespace',
  StatusBoard = 'namespaces/:namespace/status',
  NamespaceWeeklyReport = 'namespaces/:namespace/weekly-report',
  ServiceWeeklyReport = 'services/:namespace/:service/weekly-report',
  ServiceOverview = 'services/:namespace/:service',
  ServiceOperations = 'services/:namespace/:service/operations',
  ServiceTraces = 'services/:namespace/:service/traces',
  ServiceLogs = 'services/:namespace/:service/logs',
  ServiceServiceMap = 'services/:namespace/:service/service-map',
  EndpointDetail = 'services/:namespace/:service/endpoint',
  Dependencies = 'dependencies',
  DependencyDetail = 'dependencies/:name',
  Queues = 'queues',
  QueueDetail = 'queues/:system/:name',
  Databases = 'databases',
  Security = 'security',
  DatabaseServer = 'databases/:id',
}
