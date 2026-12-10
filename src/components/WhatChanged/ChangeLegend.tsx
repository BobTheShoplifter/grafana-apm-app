import React from 'react';
import { css, cx } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { Icon, useStyles2, useTheme2 } from '@grafana/ui';
import { TrackedChangeKind } from '../../api/whatChanged';
import { CHANGE_KIND_META, setChangeKindHidden, useHiddenChangeKinds } from '../../pages/endpoint/changeMarkers';

interface Props {
  /** The kinds to offer, with how many changes of each there are. */
  kinds: Array<{ kind: TrackedChangeKind; count: number }>;
}

/**
 * One toggle per kind of change, with its count: hides or shows that kind on every chart's
 * markers and in every change list (the choice is kept in the browser).
 */
export function ChangeLegend({ kinds }: Props) {
  const styles = useStyles2(getStyles);
  const theme = useTheme2();
  const hidden = useHiddenChangeKinds();
  return (
    <div className={styles.legend} role="group" aria-label="Kinds of change">
      {kinds.map(({ kind, count }) => {
        const meta = CHANGE_KIND_META[kind];
        const off = hidden.has(kind);
        const color = theme.visualization.getColorByName(meta.color);
        return (
          <button
            key={kind}
            type="button"
            className={cx(styles.chip, off && styles.off)}
            aria-pressed={!off}
            title={off ? `Show ${meta.label.toLowerCase()}` : `Hide ${meta.label.toLowerCase()}`}
            onClick={() => setChangeKindHidden(kind, !off)}
          >
            <span className={styles.swatch} style={{ background: off ? 'transparent' : color, borderColor: color }} />
            <Icon name={meta.icon} size="sm" />
            {meta.label}
            <span className={styles.count}>{count}</span>
          </button>
        );
      })}
    </div>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  legend: css`
    display: flex;
    flex-wrap: wrap;
    gap: ${theme.spacing(0.75)};
  `,
  chip: css`
    display: inline-flex;
    align-items: center;
    gap: ${theme.spacing(0.5)};
    padding: ${theme.spacing(0.25, 1)};
    border: 1px solid ${theme.colors.border.weak};
    border-radius: ${theme.shape.radius.pill};
    background: ${theme.colors.background.secondary};
    color: ${theme.colors.text.primary};
    font-size: ${theme.typography.bodySmall.fontSize};
    cursor: pointer;
    &:hover {
      border-color: ${theme.colors.border.medium};
    }
    &:focus-visible {
      outline: 2px solid ${theme.colors.primary.main};
    }
  `,
  off: css`
    color: ${theme.colors.text.disabled};
    background: transparent;
    text-decoration: line-through;
  `,
  swatch: css`
    width: 8px;
    height: 8px;
    border-radius: ${theme.shape.radius.circle};
    border: 1px solid;
  `,
  count: css`
    color: ${theme.colors.text.secondary};
    font-variant-numeric: tabular-nums;
  `,
});
