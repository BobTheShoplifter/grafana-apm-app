/**
 * Links from stack frames and profile functions to the source, at the commit that was running
 * (pkg/plugin/sourcecode.go resolves version → repository + commit). A frame's path is where
 * the file was in the container (or relative to the process's working directory); it links
 * only when it maps to a path in the repository with confidence:
 *
 * - dependencies, the runtime and bundles fetched over http never link;
 * - compiled output (dist/, build/, .next/ ...) does not exist in the repository, and its
 *   lines are not the source's: those frames need source maps in the app (Node:
 *   --enable-source-maps; the Pyroscope Node SDK: a source mapper), so they are reported as
 *   `compiled` and never linked;
 * - an absolute path links when it is under a usual container app directory (/app/,
 *   /usr/src/app/, ...) or under the repository's own module path (Go's -trimpath, GOPATH).
 *
 * A missing link beats a wrong one: anything unsure is `other`.
 */

/** Where one version's code is (the /code response). */
export interface CodeVersion {
  version: string;
  repository?: string;
  commit?: string;
  /** The service's directory in the repository, when its paths start below it. */
  rootPath?: string;
  provider?: 'github' | 'gitlab';
  /** Where the commit came from. */
  source?: 'vcs' | 'profiles' | 'version';
  /** Why there is no link, for people. */
  missing?: string;
}

export type FramePath =
  /** Repository-relative before the service's root path; may still be under rootPath. */
  | { kind: 'source'; path: string }
  /** Compiled output: needs source maps in the app to link. */
  | { kind: 'compiled' }
  /** A dependency, the runtime, or a path this cannot place. */
  | { kind: 'other' };

/** Usual app directories in container images, longest first. */
const CONTAINER_ROOTS = [
  '/usr/src/app/',
  '/home/node/app/',
  '/opt/app-root/src/',
  '/opt/app/',
  '/srv/app/',
  '/var/app/',
  '/usr/app/',
  '/workspace/',
  '/app/',
  '/code/',
  '/src/',
  '/build/',
];

const LIBRARY_MARKERS = [
  'node_modules/',
  '/site-packages/',
  '/dist-packages/',
  '/vendor/',
  '/gems/',
  '/go/pkg/mod/',
  '/usr/local/go/',
  '/usr/lib/',
  '/usr/local/lib/',
  '<anonymous>',
  '[native code]',
];

/** Directories that hold build output rather than source. */
const COMPILED_DIRS = new Set(['dist', 'build', 'out', '.next', '.nuxt', '.output', '.svelte-kit', '__pycache__']);

const SAFE_SEGMENT = /^[A-Za-z0-9._@+~() [\]-]+$/;

/** A host name as the first part of a Go module path. */
const MODULE_HOST = /^[a-z0-9-]+(\.[a-z0-9-]+)*\.(com|org|net|io|dev|in|gg|co|cloud|app)$/;

/**
 * Where a frame's file is: in the source (relative to the app), compiled output, or neither.
 * `repository` lets Go-style module paths (github.com/org/repo/pkg/x.go) map too.
 */
export function classifyFramePath(file: string, repository?: string): FramePath {
  let p = file.trim().replace(/\\/g, '/');
  if (p.startsWith('file://')) {
    p = p.slice('file://'.length);
  }
  if (p.startsWith('webpack://')) {
    const rest = p.slice('webpack://'.length);
    const slash = rest.indexOf('/');
    p = slash >= 0 ? rest.slice(slash + 1) : '';
    if (p.startsWith('webpack/')) {
      return { kind: 'other' };
    }
  }
  if (p === '' || /^[a-z][a-z0-9+.-]*:/i.test(p) || p.startsWith('internal/')) {
    return { kind: 'other' };
  }
  const lower = p.toLowerCase();
  if (LIBRARY_MARKERS.some((m) => lower.includes(m))) {
    return { kind: 'other' };
  }

  let rel: string | null = null;
  const module = repository ? repository.replace(/^https?:\/\//, '').toLowerCase() + '/' : '';
  const at = module ? lower.indexOf(module) : -1;
  if (at === 0 || (at > 0 && p[at - 1] === '/')) {
    rel = p.slice(at + module.length);
  } else if (p.startsWith('/')) {
    const root = CONTAINER_ROOTS.find((r) => p.startsWith(r));
    rel = root ? p.slice(root.length) : null;
  } else {
    rel = p;
  }
  if (rel === null) {
    return { kind: 'other' };
  }
  const segments = rel.split('/').filter((s) => s !== '' && s !== '.');
  if (segments.length === 0 || segments.some((s) => s === '..' || !SAFE_SEGMENT.test(s))) {
    return { kind: 'other' };
  }
  // Another module's path (github.com/other/lib/x.go): not this repository's file.
  if (segments.length > 2 && MODULE_HOST.test(segments[0])) {
    return { kind: 'other' };
  }
  if (segments.slice(0, -1).some((s) => COMPILED_DIRS.has(s))) {
    return { kind: 'compiled' };
  }
  return { kind: 'source', path: segments.join('/') };
}

/** The path in the repository: under the service's root path unless it already is. */
export function repoPath(path: string, rootPath?: string): string {
  const root = (rootPath ?? '').replace(/^\/+|\/+$/g, '');
  if (!root || path === root || path.startsWith(root + '/')) {
    return path;
  }
  return `${root}/${path}`;
}

const COMMIT = /^[0-9a-f]{7,64}$/;

/** The file (and line) at the commit, in the repository's web UI; null without a usable commit. */
export function codeUrl(code: CodeVersion | undefined, path: string, line?: number): string | null {
  if (
    !code?.repository ||
    !code.commit ||
    !COMMIT.test(code.commit) ||
    !/^https?:\/\/[^/]+\/.+/.test(code.repository)
  ) {
    return null;
  }
  const repo = code.repository.replace(/\/+$/, '');
  const file = path.split('/').map(encodeURIComponent).join('/');
  const anchor = line && line > 0 ? `#L${Math.floor(line)}` : '';
  switch (code.provider) {
    case 'github':
      return `${repo}/blob/${code.commit}/${file}${anchor}`;
    case 'gitlab':
      return `${repo}/-/blob/${code.commit}/${file}${anchor}`;
    default:
      return null;
  }
}

/** A link for a frame's file and line at the version's commit, or null. */
export function frameUrl(file: string, line: number | undefined, code: CodeVersion | undefined): string | null {
  if (!code?.commit) {
    return null;
  }
  const where = classifyFramePath(file, code.repository);
  if (where.kind !== 'source') {
    return null;
  }
  return codeUrl(code, repoPath(where.path, code.rootPath), line);
}

/** Whether any of the files is source that can link (so asking for the commit is worth it). */
export function anySourcePath(files: string[]): boolean {
  return files.some((f) => classifyFramePath(f).kind === 'source');
}

/** Whether the files point at compiled output and none at source: the app needs source maps. */
export function onlyCompiledPaths(files: string[]): boolean {
  const kinds = files.map((f) => classifyFramePath(f).kind);
  return kinds.includes('compiled') && !kinds.includes('source');
}

/**
 * A profile frame as Node and Python profilers write it, "path:function:line", split into the
 * path and line. The function part may itself hold colons ("(anonymous:L#79:C#25)"), so the
 * path ends at the first colon after its last slash. Null for frames without a path.
 */
export function profileFrameLocation(name: string): { file: string; line: number } | null {
  const m = /:(\d+)$/.exec(name);
  if (!m) {
    return null;
  }
  const rest = name.slice(0, m.index);
  const slash = rest.lastIndexOf('/');
  if (slash < 0) {
    return null;
  }
  const colon = rest.indexOf(':', slash);
  if (colon < 0) {
    return null;
  }
  return { file: rest.slice(0, colon), line: parseInt(m[1], 10) };
}

/** "abc1234" for a commit, for link titles. */
export function shortCommit(commit?: string): string {
  return (commit ?? '').slice(0, 7);
}

/** The per-service repositories setting, as the config page edits it: one service a line. */
export type RepositoryMap = Record<string, { url: string; path?: string }>;

/**
 * Reads "service = https://host/org/repo [path]" lines ("namespace/service" works as the key
 * too). Blank lines and lines starting with # are skipped, and so are lines without a key and
 * a URL. Pure, for tests.
 */
export function parseRepositoryLines(text: string): RepositoryMap {
  const out: RepositoryMap = {};
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith('#')) {
      continue;
    }
    const eq = line.indexOf('=');
    if (eq <= 0) {
      continue;
    }
    const service = line.slice(0, eq).trim();
    const [url, path] = line
      .slice(eq + 1)
      .trim()
      .split(/\s+/);
    if (service && url) {
      out[service] = path ? { url, path } : { url };
    }
  }
  return out;
}

/** The setting back as lines, sorted by service. */
export function formatRepositoryLines(repos: RepositoryMap | undefined): string {
  return Object.keys(repos ?? {})
    .sort()
    .map((service) => {
      const r = repos![service];
      return `${service} = ${r.url}${r.path ? ` ${r.path}` : ''}`;
    })
    .join('\n');
}
