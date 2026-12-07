import React, { ReactNode } from 'react';
import { useInView } from '../utils/useInView';

interface Props {
  children: ReactNode;
  /** Space kept for the content until it renders, so the page does not jump. */
  minHeight?: number;
}

/**
 * Renders its children (and so starts their queries) only once it comes near the viewport.
 * For sections low on a page whose queries would otherwise compete with the ones at the top.
 */
export function LoadWhenVisible({ children, minHeight = 160 }: Props) {
  const [ref, visible] = useInView();
  if (visible) {
    return <>{children}</>;
  }
  return <div ref={ref} style={{ minHeight }} aria-busy="true" data-testid="load-when-visible" />;
}
