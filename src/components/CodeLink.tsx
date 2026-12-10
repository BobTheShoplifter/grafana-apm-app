import React from 'react';
import { css, cx } from '@emotion/css';
import { GrafanaTheme2 } from '@grafana/data';
import { useStyles2 } from '@grafana/ui';
import { CodeVersion, classifyFramePath, frameUrl, repoPath, shortCommit } from '../utils/sourceLinks';

/**
 * A frame's location, "path:line", linked to the file at the commit that ran when the version's
 * code is known and the path maps into the repository; plain text otherwise. The click does not
 * reach the row under it (rows open traces).
 */
export function CodeLocation({
  file,
  line,
  code,
  className,
}: {
  file: string;
  line?: number;
  code?: CodeVersion;
  className?: string;
}) {
  const styles = useStyles2(getStyles);
  const url = frameUrl(file, line, code);
  const where = classifyFramePath(file, code?.repository);
  const shown = url && where.kind === 'source' ? repoPath(where.path, code?.rootPath) : file;
  const text = line && line > 0 ? `${shown}:${line}` : shown;
  if (!url || !code) {
    return <span className={className}>{text}</span>;
  }
  return (
    <a
      href={url}
      target="_blank"
      rel="noopener noreferrer"
      className={cx(styles.link, className)}
      title={`Open at ${shortCommit(code.commit)}, the commit ${code.version} ran`}
      onClick={(e) => e.stopPropagation()}
    >
      {text}
    </a>
  );
}

const getStyles = (theme: GrafanaTheme2) => ({
  link: css`
    color: ${theme.colors.text.link};
    &:hover {
      text-decoration: underline;
    }
  `,
});
