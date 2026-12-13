import React, { Suspense, useState, useEffect } from 'react';
import { Navigate, Route, Routes, useLocation, useNavigate } from 'react-router-dom';
import { AppRootProps } from '@grafana/data';
import { initPluginTranslations } from '@grafana/i18n';
import { PLUGIN_BASE_URL, ROUTES } from '../../constants';
import { useFavoritesSync } from '../../utils/useFavoritesSync';
import { ErrorBoundary } from '../ErrorBoundary';
import { ScrollWideTables } from '../ScrollWideTables';

const ServiceInventory = React.lazy(() => import('../../pages/ServiceInventory'));
const JobsInventory = React.lazy(() => import('../../pages/JobsInventory'));
const ServiceOverview = React.lazy(() => import('../../pages/ServiceOverview'));
const NamespaceOverview = React.lazy(() => import('../../pages/NamespaceOverview'));
const StatusBoard = React.lazy(() => import('../../pages/StatusBoard'));
const OpsStatusBoard = React.lazy(() => import('../../pages/OpsStatusBoard'));
const Dependencies = React.lazy(() => import('../../pages/Dependencies'));
const ServiceMap = React.lazy(() => import('../../pages/ServiceMap'));
const DependencyDetail = React.lazy(() => import('../../pages/DependencyDetail'));
const EndpointDetail = React.lazy(() => import('../../pages/EndpointDetail'));
const Queues = React.lazy(() => import('../../pages/Queues'));
const Security = React.lazy(() => import('../../pages/Security'));
const QueueDetail = React.lazy(() => import('../../pages/QueueDetail'));
const Databases = React.lazy(() => import('../../pages/Databases'));
const DatabaseServer = React.lazy(() => import('../../pages/DatabaseServer'));
const WeeklyReport = React.lazy(() => import('../../pages/WeeklyReport'));

function FavoritesRedirect() {
  const { search } = useLocation();
  const navigate = useNavigate();
  React.useEffect(() => {
    const params = new URLSearchParams(search);
    params.set('favorites', 'true');
    navigate(`${PLUGIN_BASE_URL}/${ROUTES.Services}?${params.toString()}`, { replace: true });
  }, [search, navigate]);
  return null;
}

function App(props: AppRootProps) {
  const [initialized, setInitialized] = useState(false);
  const { pathname } = useLocation();

  useEffect(() => {
    let active = true;
    initPluginTranslations('nais-apm-app', [
      (lang: string) => import('@grafana/scenes').then((m) => m.loadResources(lang)),
    ])
      .then(() => {
        if (active) {
          setInitialized(true);
        }
      })
      .catch((err) => {
        console.error('Failed to initialize plugin translations', err);
        if (active) {
          setInitialized(true);
        }
      });
    return () => {
      active = false;
    };
  }, []);

  // Sync favorites to Grafana's per-user backend storage for cross-device persistence
  useFavoritesSync();

  if (!initialized) {
    return (
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          height: '100%',
          color: '#8c95a5',
          fontFamily: 'sans-serif',
        }}
      >
        Loading Nais APM...
      </div>
    );
  }

  return (
    <Suspense
      fallback={
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'center',
            height: '100%',
            color: '#8c95a5',
            fontFamily: 'sans-serif',
          }}
        >
          Loading Nais APM...
        </div>
      }
    >
      {/* Last-resort boundary: an uncaught render error from any page shows a
          full-section fallback instead of white-screening the plugin, and
          recovers when the route changes. Each page's own boundary resets on
          the path too: the routes render it at the same place in the tree, so
          React reuses one instance across pages and a crash on one page would
          otherwise keep the fallback on every page after it. */}
      <ErrorBoundary resetKeys={[pathname]}>
        <ScrollWideTables>
          <Routes>
            <Route
              path={ROUTES.ServiceOverview}
              element={
                <ErrorBoundary label="Service overview" resetKeys={[pathname]}>
                  <ServiceOverview />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.EndpointDetail}
              element={
                <ErrorBoundary label="Endpoint detail" resetKeys={[pathname]}>
                  <EndpointDetail />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.ServiceWeeklyReport}
              element={
                <ErrorBoundary label="Weekly report" resetKeys={[pathname]}>
                  <WeeklyReport />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.NamespaceWeeklyReport}
              element={
                <ErrorBoundary label="Weekly report" resetKeys={[pathname]}>
                  <WeeklyReport />
                </ErrorBoundary>
              }
            />
            <Route
              path={`${ROUTES.ServiceOverview}/*`}
              element={
                <ErrorBoundary label="Service overview" resetKeys={[pathname]}>
                  <ServiceOverview />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.StatusBoard}
              element={
                <ErrorBoundary label="Status board" resetKeys={[pathname]}>
                  <StatusBoard />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.OpsStatus}
              element={
                <ErrorBoundary label="Ops status board" resetKeys={[pathname]}>
                  <OpsStatusBoard />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.NamespaceOverview}
              element={
                <ErrorBoundary label="Namespace overview" resetKeys={[pathname]}>
                  <NamespaceOverview />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.DependencyDetail}
              element={
                <ErrorBoundary label="Dependency detail" resetKeys={[pathname]}>
                  <DependencyDetail />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.Dependencies}
              element={
                <ErrorBoundary label="Dependencies" resetKeys={[pathname]}>
                  <Dependencies />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.QueueDetail}
              element={
                <ErrorBoundary label="Queue detail" resetKeys={[pathname]}>
                  <QueueDetail />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.Queues}
              element={
                <ErrorBoundary label="Queues" resetKeys={[pathname]}>
                  <Queues />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.Security}
              element={
                <ErrorBoundary label="Security" resetKeys={[pathname]}>
                  <Security />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.DatabaseServer}
              element={
                <ErrorBoundary label="Database server" resetKeys={[pathname]}>
                  <DatabaseServer />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.Databases}
              element={
                <ErrorBoundary label="Databases" resetKeys={[pathname]}>
                  <Databases />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.ServiceMap}
              element={
                <ErrorBoundary label="Service map" resetKeys={[pathname]}>
                  <ServiceMap />
                </ErrorBoundary>
              }
            />
            <Route path={ROUTES.Favorites} element={<FavoritesRedirect />} />
            <Route
              path={ROUTES.Services}
              element={
                <ErrorBoundary label="Service inventory" resetKeys={[pathname]}>
                  <ServiceInventory />
                </ErrorBoundary>
              }
            />
            <Route
              path={ROUTES.Jobs}
              element={
                <ErrorBoundary label="Jobs inventory" resetKeys={[pathname]}>
                  <JobsInventory />
                </ErrorBoundary>
              }
            />
            <Route path="/" element={<Navigate to={ROUTES.Services} replace />} />
            <Route path="*" element={<Navigate to={ROUTES.Services} replace />} />
          </Routes>
        </ScrollWideTables>
      </ErrorBoundary>
    </Suspense>
  );
}

export default App;
