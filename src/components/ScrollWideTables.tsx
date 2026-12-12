import React from 'react';
import { css, cx } from '@emotion/css';

/**
 * On a phone a table is often wider than the screen. Left alone it widens the whole page, and the
 * browser zooms the page out to fit it. With this class the box right around each table scrolls
 * sideways instead, so the page keeps the screen's width. Nothing changes while a table fits.
 *
 * On narrow screens a table with many columns also gets a minimum width: a fixed-layout table
 * would otherwise squeeze its columns until their text runs into each other. It scrolls instead.
 *
 * It sits on the app's root and on each drawer's body: drawers render outside the app's root.
 * Every selector is wrapped in :where, so a component's own overflow or min-width still wins.
 */
export const scrollWideTables = css({
  '& :where(:has(> table))': { overflowX: 'auto' },
  '@media (max-width: 768px)': {
    '& :where(table:has(tr > :nth-child(4)))': { minWidth: '34rem' },
    '& :where(table:has(tr > :nth-child(6)))': { minWidth: '46rem' },
    '& :where(table:has(tr > :nth-child(9)))': { minWidth: '64rem' },
  },
});

const noBox = css({ display: 'contents' });

/** `scrollWideTables` as an element that adds no box of its own. */
export function ScrollWideTables({ children }: { children: React.ReactNode }) {
  return <div className={cx(scrollWideTables, noBox)}>{children}</div>;
}
