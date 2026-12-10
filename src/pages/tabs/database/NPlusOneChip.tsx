import React from 'react';
import { css } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Icon, Tooltip, useStyles2 } from '@grafana/ui';
import { NPlusOneResponse } from '../../../api/analytics';
import { formatMs } from '../../endpoint/format';

interface Props {
  data: NPlusOneResponse | null;
  onClick?: () => void;
  /** Also says so when there is none (the Database tab's header). */
  showNone?: boolean;
}

/**
 * A count of the service's N+1 patterns, so they are seen without opening their section. Nothing
 * while the scan runs or when Tempo did not answer.
 */
export function NPlusOneChip({ data, onClick, showNone = false }: Props) {
  const styles = useStyles2(getStyles);
  if (!data || data.mode !== 'traceql') {
    return null;
  }
  const n = data.patterns.length;
  if (n === 0) {
    return showNone ? (
      <span className={styles.none} data-testid="nplusone-chip">
        <Icon name="check-circle" size="sm" /> No N+1 queries
      </span>
    ) : null;
  }
  const worst = data.patterns[0];
  const label = `${n} N+1 pattern${n === 1 ? '' : 's'}`;
  const tip =
    `Worst: ${worst.endpoint} runs ${worst.dbSystem} ${truncate(worst.statement, 60)} ` +
    `${worst.medianRepeats}× per request in ${worst.requests.toLocaleString()} request${worst.requests === 1 ? '' : 's'} ` +
    `(${formatMs(worst.medianTimeMs)} each).`;
  const content = (
    <>
      <Icon name="exclamation-triangle" size="sm" /> {label}
    </>
  );
  return (
    <Tooltip content={tip}>
      {onClick ? (
        <button type="button" className={styles.chip} onClick={onClick} data-testid="nplusone-chip">
          {content}
        </button>
      ) : (
        <span className={styles.chip} data-testid="nplusone-chip">
          {content}
        </span>
      )}
    </Tooltip>
  );
}

function truncate(s: string, n: number): string {
  return s.length > n ? `${s.slice(0, n - 1)}…` : s;
}

const getStyles = (theme: GrafanaTheme2) => ({
  chip: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
    padding: 2px ${theme.spacing(1)};
    border-radius: 999px;
    border: 1px solid ${theme.colors.warning.border};
    background: ${theme.colors.warning.transparent};
    color: ${theme.colors.warning.text};
    font-size: ${theme.typography.bodySmall.fontSize};
    font-weight: ${theme.typography.fontWeightMedium};
    cursor: pointer;
    &:hover {
      background: ${theme.colors.warning.shade};
      color: ${theme.colors.warning.contrastText};
    }
  `,
  none: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
    color: ${theme.colors.text.secondary};
    font-size: ${theme.typography.bodySmall.fontSize};
  `,
});
