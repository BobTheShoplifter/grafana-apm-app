import React from 'react';
import { render, act } from '@testing-library/react';
import { ServiceGraph, FIT_VIEW_OPTIONS } from './ServiceGraph';

// React Flow and ELK do not run under jsdom: stub React Flow to record what the graph asks of
// it, and the layout hook to hand the nodes straight back as laid out.
const mockFitView = jest.fn();
let mockFlowProps: Record<string, unknown> = {};

jest.mock('@xyflow/react', () => ({
  ReactFlow: (props: Record<string, unknown>) => {
    mockFlowProps = props;
    return null;
  },
  ReactFlowProvider: ({ children }: { children: React.ReactNode }) => children,
  Controls: () => null,
  Handle: () => null,
  MarkerType: { ArrowClosed: 'arrowclosed' },
  Position: { Left: 'left', Right: 'right', Top: 'top', Bottom: 'bottom' },
  useReactFlow: () => ({ fitView: mockFitView }),
}));

jest.mock('./useELKLayout', () => ({
  useELKLayout: ({ nodes, edges }: { nodes: unknown[]; edges: unknown[] }) => ({ nodes, edges, loading: false }),
}));

const nodes = [
  { id: 'frontend', title: 'frontend', errorRate: 0 },
  { id: 'checkout', title: 'checkout', errorRate: 0 },
];
const edges = [{ id: 'frontend->checkout', source: 'frontend', target: 'checkout' }];

describe('ServiceGraph fit', () => {
  beforeEach(() => {
    jest.useFakeTimers();
    mockFitView.mockClear();
    mockFlowProps = {};
  });
  afterEach(() => jest.useRealTimers());

  it('fits the laid-out graph with a narrow margin and never zooms in past 1:1', () => {
    // The old fit kept a 30% margin, so the layout got only 77% of the panel's height; on a
    // fleet map that drew every node label too small to read.
    expect(FIT_VIEW_OPTIONS.padding).toBeLessThanOrEqual(0.1);
    expect(FIT_VIEW_OPTIONS.maxZoom).toBe(1);

    render(<ServiceGraph nodes={nodes} edges={edges} direction="DOWN" />);
    expect(mockFlowProps.fitView).toBe(true);
    expect(mockFlowProps.fitViewOptions).toEqual(FIT_VIEW_OPTIONS);

    // The refit after the layout settles uses the same options.
    act(() => {
      jest.advanceTimersByTime(250);
    });
    expect(mockFitView).toHaveBeenCalledWith(expect.objectContaining(FIT_VIEW_OPTIONS));
  });
});
