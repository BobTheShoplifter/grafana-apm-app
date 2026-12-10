import React from 'react';
import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { DatabaseServersSection, statValue } from './DatabaseServersSection';
import { DatabaseServersResponse } from '../../../api/analytics';

const response: DatabaseServersResponse = {
  mode: 'ok',
  windowSeconds: 3600,
  ambiguousStatements: 0,
  unmatchedStatements: 0,
  statements: [],
  servers: [
    {
      host: { system: 'mysql', address: 'db.example.net', calls: 38000, errors: 0, p95Ms: 6.2 },
      kind: 'mysql',
      target: 'mysql-exporter 10.0.0.1:9104',
      labels: { job: 'mysql-exporter' },
      matchedBy: 'The server ran 35 of this service’s statements.',
      up: true,
      serverId: 'mysql~east~monitoring~mysql-exporter',
      stats: [
        { key: 'threads_running', label: 'Threads running', value: 3.6, unit: 'count' },
        { key: 'slow_queries', label: 'Slow queries', value: 4, unit: 'count', status: 'warn' },
        { key: 'buffer_pool_hit', label: 'Buffer pool hit ratio', value: 99.99, unit: 'percent' },
      ],
    },
    {
      host: { system: 'redis', address: 'cache.shop.svc', calls: 30000, errors: 2, p95Ms: 3 },
      kind: 'redis',
      target: 'cache-redis 10.0.0.2:9121',
      labels: {},
      matchedBy: 'In-cluster service name.',
      up: false,
      stats: [{ key: 'memory', label: 'Memory (peak)', value: 9 * 1024 * 1024, unit: 'bytes' }],
      commands: [{ command: 'GET', calls: 48000, clientCalls: 20000, avgUs: 6.8, p99Us: 29.6 }],
    },
  ],
  unmatched: [
    {
      system: 'redis',
      address: 'managed.example.net',
      calls: 1200,
      errors: 0,
      p95Ms: 4,
      reason: 'No exporter carries this address.',
    },
  ],
};

describe('DatabaseServersSection', () => {
  it('shows each tied server with the app side next to the server side', () => {
    render(<DatabaseServersSection data={response} loading={false} error={null} />);
    expect(screen.getByText('db.example.net')).toBeInTheDocument();
    expect(screen.getByText('mysql-exporter 10.0.0.1:9104')).toBeInTheDocument();
    expect(screen.getAllByText("App's P95")).toHaveLength(2);
    expect(screen.getByText('6.2ms')).toBeInTheDocument();
    expect(screen.getByText('Slow queries')).toBeInTheDocument();
    expect(screen.getByText('99.99%', { exact: false })).toBeInTheDocument();
    expect(screen.getByText('down in the window')).toBeInTheDocument();
    expect(screen.getByRole('table', { name: 'Server latency per command' })).toBeInTheDocument();
    expect(screen.getByText('7µs')).toBeInTheDocument();
  });

  it('links a tied server to its page on the Databases page', () => {
    render(
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <DatabaseServersSection
          data={response}
          loading={false}
          error={null}
          serverHref={(id) => `/a/nais-apm-app/databases/${id}`}
        />
      </MemoryRouter>
    );
    const links = screen.getAllByRole('link');
    expect(links).toHaveLength(1);
    expect(links[0]).toHaveAttribute('href', '/a/nais-apm-app/databases/mysql~east~monitoring~mysql-exporter');
    expect(links[0]).toHaveTextContent(/its statements and tables/);
  });

  it('lists the hosts no server could be tied to, with the reason', () => {
    render(<DatabaseServersSection data={response} loading={false} error={null} />);
    expect(screen.getByText('managed.example.net')).toBeInTheDocument();
    expect(screen.getByText(/No server numbers: No exporter carries this address/)).toBeInTheDocument();
  });

  it('renders nothing when the service calls no database host', () => {
    const { container } = render(
      <DatabaseServersSection data={{ ...response, servers: [], unmatched: [] }} loading={false} error={null} />
    );
    expect(container).toBeEmptyDOMElement();
  });

  it('shows loading and errors', () => {
    const { rerender } = render(<DatabaseServersSection data={null} loading={true} error={null} />);
    expect(screen.getByText(/Looking up the database servers/)).toBeInTheDocument();
    rerender(<DatabaseServersSection data={null} loading={false} error="boom" />);
    expect(screen.getByText(/Could not load the database servers: boom/)).toBeInTheDocument();
  });

  it('formats every unit', () => {
    expect(statValue({ key: 'a', label: '', value: 0, unit: 'text', text: 'running' })).toBe('running');
    expect(statValue({ key: 'a', label: '', value: 1536, unit: 'bytes' })).toBe('1.5 KiB');
    expect(statValue({ key: 'a', label: '', value: 2, unit: 's' })).toBe('2.00s');
    expect(statValue({ key: 'a', label: '', value: 12.5, unit: 'ms' })).toBe('12.5ms');
    expect(statValue({ key: 'a', label: '', value: 50, unit: 'percent' })).toBe('50.0%');
  });
});
