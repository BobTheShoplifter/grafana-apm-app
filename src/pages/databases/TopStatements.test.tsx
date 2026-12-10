import React from 'react';
import { render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { DBStatementRow, DBStatementsResponse } from '../../api/databases';
import { postgresColumns, TopStatements } from './TopStatements';

function pgRow(over: Partial<DBStatementRow>): DBStatementRow {
  return {
    statement: 'SELECT * FROM orders WHERE id = $1',
    dbSystem: 'postgresql',
    schema: 'orders',
    digest: '-42',
    calls: 100,
    avgLatencyMs: 3,
    rowsExaminedPerCall: 0,
    rowsSentPerCall: 0,
    rowsAffectedPerCall: 0,
    noIndexShare: 0,
    tmpDiskTables: 0,
    tmpTables: 0,
    sortMergePasses: 0,
    lockTimeMsPerCall: 0,
    cpuTimeMsPerCall: 0,
    errors: 0,
    totalTimeMs: 300,
    timeShare: 0.6,
    rowsExaminedPerReturned: 0,
    rowsPerCall: 1,
    ...over,
  };
}

describe('TopStatements (Postgres)', () => {
  it('shows rows per call and the cache hit share, not MySQL columns', () => {
    const data: DBStatementsResponse = {
      kind: 'postgres',
      statements: [pgRow({ cacheHitShare: 0.5 }), pgRow({ digest: '7', timeShare: 0.4, cacheHitShare: 1 })],
      digests: 2,
      totalTimeMs: 500,
      windowSeconds: 3600,
    };
    render(
      <MemoryRouter>
        <TopStatements data={data} services={new Map()} servicesPending={false} onOpen={() => {}} />
      </MemoryRouter>
    );
    const table = screen.getByTestId('db-statements');
    expect(within(table).getByText('Rows/call')).toBeInTheDocument();
    expect(within(table).getByText('Cache hit')).toBeInTheDocument();
    expect(within(table).queryByText('Examined / row')).toBeNull();
    expect(within(table).queryByText('I/O/call')).toBeNull();
    expect(within(table).getAllByText('SELECT * FROM orders WHERE id = $1')).toHaveLength(2);
  });

  it('shows block I/O only when Postgres tracks it', () => {
    expect(postgresColumns([pgRow({ ioTimeMsPerCall: 0 })])).toEqual({ cacheHit: false, io: false });
    expect(postgresColumns([pgRow({ ioTimeMsPerCall: 0.4 })])).toEqual({ cacheHit: false, io: true });
  });
});
