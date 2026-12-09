import React, { ReactNode } from 'react';
import { useInView } from '../utils/useInView';

interface Props {
  children: ReactNode;
  /** Space kept for the content until it renders, so the page does not jump. */
  minHeight?: number;
  /**
   * False while the top of the page is still loading: nothing below it counts as visible
   * yet, since the page is short until the top has drawn (useSettled).
   */
  ready?: boolean;
}

/**
 * Renders its children (and so starts their queries) only once it comes near the viewport,
 * and only once the page above it is `ready`. For sections low on a page whose queries would
 * otherwise compete with the ones at the top.
 */
export function LoadWhenVisible({ children, minHeight = 160, ready = true }: Props) {
  const [ref, visible] = useInView('400px', ready);
  if (visible) {
    return <>{children}</>;
  }
  return <div ref={ref} style={{ minHeight }} aria-busy="true" data-testid="load-when-visible" />;
}
