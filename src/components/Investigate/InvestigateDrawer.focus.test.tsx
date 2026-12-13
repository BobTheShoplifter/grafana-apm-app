import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { InvestigateDrawer } from './InvestigateDrawer';

const runMock = jest.fn();
jest.mock('../../api/investigate', () => ({
  investigationWindow: jest.requireActual('../../api/investigate').investigationWindow,
  getInvestigateStatus: jest.fn(),
  runInvestigation: (...args: unknown[]) => runMock(...args),
}));

const props = { namespace: '', service: 'db:5432', fromMs: 1_700_000_000_000, toMs: 1_700_003_600_000 };

describe('InvestigateDrawer opened by "Explain this"', () => {
  beforeEach(() => runMock.mockReset());

  it('names the chart, shows what is sent, and sends the focus with the question', async () => {
    runMock.mockResolvedValue(undefined);
    render(
      <InvestigateDrawer
        {...props}
        onClose={jest.fn()}
        focus={'Chart "Latency" on the page of dependency "db:5432".'}
        focusTitle="Latency"
        dependency="db:5432"
        initialQuestion="Explain this chart."
      />
    );
    expect(screen.getByText('Explain "Latency"')).toBeInTheDocument();
    expect(screen.getByDisplayValue('Explain this chart.')).toBeInTheDocument();
    expect(screen.getByTestId('investigate-focus')).toHaveTextContent('Chart "Latency" on the page of dependency');

    fireEvent.click(screen.getByRole('button', { name: /start investigation/i }));
    await waitFor(() => expect(runMock).toHaveBeenCalled());
    expect(runMock.mock.calls[0][0]).toMatchObject({
      service: 'db:5432',
      question: 'Explain this chart.',
      focus: 'Chart "Latency" on the page of dependency "db:5432".',
      dependency: 'db:5432',
    });
  });

  it('is the plain investigation without a focus', () => {
    render(<InvestigateDrawer {...props} onClose={jest.fn()} />);
    expect(screen.getByText('Investigate db:5432')).toBeInTheDocument();
    expect(screen.queryByTestId('investigate-focus')).not.toBeInTheDocument();
  });
});
