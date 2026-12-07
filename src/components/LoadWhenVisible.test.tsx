import React from 'react';
import { act, render, screen } from '@testing-library/react';
import { LoadWhenVisible } from './LoadWhenVisible';

describe('LoadWhenVisible', () => {
  const original = (globalThis as { IntersectionObserver?: unknown }).IntersectionObserver;
  afterEach(() => {
    (globalThis as { IntersectionObserver?: unknown }).IntersectionObserver = original;
  });

  it('renders at once without IntersectionObserver', () => {
    delete (globalThis as { IntersectionObserver?: unknown }).IntersectionObserver;
    render(
      <LoadWhenVisible>
        <p>content</p>
      </LoadWhenVisible>
    );
    expect(screen.getByText('content')).toBeInTheDocument();
  });

  it('waits until the placeholder comes near the viewport', () => {
    let fire: (hit: boolean) => void = () => {};
    const disconnect = jest.fn();
    (globalThis as { IntersectionObserver?: unknown }).IntersectionObserver = class {
      constructor(cb: (entries: Array<{ isIntersecting: boolean }>) => void) {
        fire = (hit) => cb([{ isIntersecting: hit }]);
      }
      observe() {}
      disconnect() {
        disconnect();
      }
    };
    render(
      <LoadWhenVisible>
        <p>content</p>
      </LoadWhenVisible>
    );
    expect(screen.queryByText('content')).not.toBeInTheDocument();
    expect(screen.getByTestId('load-when-visible')).toBeInTheDocument();

    act(() => fire(false));
    expect(screen.queryByText('content')).not.toBeInTheDocument();

    act(() => fire(true));
    expect(screen.getByText('content')).toBeInTheDocument();
    expect(disconnect).toHaveBeenCalled();
  });
});
