import {
  CodeVersion,
  anySourcePath,
  classifyFramePath,
  codeUrl,
  formatRepositoryLines,
  frameUrl,
  onlyCompiledPaths,
  parseRepositoryLines,
  profileFrameLocation,
  repoPath,
} from './sourceLinks';

const SHA = '0123456789abcdef0123456789abcdef01234567';
const github: CodeVersion = {
  version: '1.4.0',
  repository: 'https://github.com/example/orders',
  commit: SHA,
  provider: 'github',
  source: 'version',
};

describe('classifyFramePath', () => {
  it.each([
    ['/app/src/orders/order.service.ts', 'src/orders/order.service.ts'],
    ['/usr/src/app/src/main.ts', 'src/main.ts'],
    ['/app/apps/orders/src/main.ts', 'apps/orders/src/main.ts'],
    ['./src/new.ts', 'src/new.ts'],
    ['file:///app/src/esm.mjs', 'src/esm.mjs'],
    ['webpack://shop/./src/pages/Cart.tsx', 'src/pages/Cart.tsx'],
    ['/src/cmd/orders/main.go', 'cmd/orders/main.go'],
    ['/app/shop/views.py', 'shop/views.py'],
    ['C:\\app\\x.ts', null],
  ])('%s is source at %s', (file, path) => {
    const got = classifyFramePath(file);
    expect(got.kind === 'source' ? got.path : null).toBe(path);
  });

  it.each([
    '/app/dist/src/orders/order.service.js',
    '/app/apps/orders/dist/main.js',
    './dist/src/probe.js',
    '/app/.next/server/chunks/42.js',
    '/app/build/index.js',
  ])('%s is compiled output', (file) => {
    expect(classifyFramePath(file).kind).toBe('compiled');
  });

  it.each([
    '/app/node_modules/.pnpm/@nestjs+core@11.2.10/node_modules/@nestjs/core/router/x.js',
    'node:internal/process/task_queues',
    'internal/process/task_queues.js',
    'https://cdn.example.com/assets/main-abc123.js',
    'webpack://shop/webpack/bootstrap',
    '/usr/local/go/src/net/http/server.go',
    '/usr/lib/python3.12/site-packages/flask/app.py',
    '/home/runner/work/orders/src/x.ts',
    '/app/../etc/passwd',
    '<anonymous>',
    '',
    'github.com/other/lib/pkg/x.go',
  ])('%s does not link', (file) => {
    expect(classifyFramePath(file).kind).toBe('other');
  });

  it("maps a Go module path under the repository's own path", () => {
    const repo = 'https://github.com/example/orders';
    expect(classifyFramePath('github.com/example/orders/pkg/api/handler.go', repo)).toEqual({
      kind: 'source',
      path: 'pkg/api/handler.go',
    });
    expect(classifyFramePath('/go/src/github.com/example/orders/pkg/x.go', repo)).toEqual({
      kind: 'source',
      path: 'pkg/x.go',
    });
  });
});

describe('codeUrl and frameUrl', () => {
  it('builds GitHub and GitLab links at the commit', () => {
    expect(codeUrl(github, 'src/a b.ts', 12)).toBe(`https://github.com/example/orders/blob/${SHA}/src/a%20b.ts#L12`);
    const gitlab: CodeVersion = {
      ...github,
      repository: 'https://gitlab.example.com/team/sub/orders',
      provider: 'gitlab',
    };
    expect(codeUrl(gitlab, 'src/a.ts')).toBe(`https://gitlab.example.com/team/sub/orders/-/blob/${SHA}/src/a.ts`);
  });

  it('builds no link without a commit, a known provider or a web URL', () => {
    expect(codeUrl({ ...github, commit: undefined }, 'a.ts', 1)).toBeNull();
    expect(codeUrl({ ...github, commit: 'main' }, 'a.ts', 1)).toBeNull();
    expect(codeUrl({ ...github, provider: undefined }, 'a.ts', 1)).toBeNull();
    expect(codeUrl({ ...github, repository: 'javascript:alert(1)//x' }, 'a.ts', 1)).toBeNull();
    expect(codeUrl(undefined, 'a.ts', 1)).toBeNull();
  });

  it('links a source frame under the root path, never a compiled or library one', () => {
    expect(frameUrl('/app/src/a.ts', 3, { ...github, rootPath: 'services/orders' })).toBe(
      `https://github.com/example/orders/blob/${SHA}/services/orders/src/a.ts#L3`
    );
    expect(frameUrl('/app/services/orders/src/a.ts', 3, { ...github, rootPath: 'services/orders' })).toBe(
      `https://github.com/example/orders/blob/${SHA}/services/orders/src/a.ts#L3`
    );
    expect(frameUrl('/app/dist/a.js', 3, github)).toBeNull();
    expect(frameUrl('/app/node_modules/x/a.js', 3, github)).toBeNull();
    expect(frameUrl('/app/src/a.ts', 3, { version: 'sha-0123456789ab', missing: 'image digest' })).toBeNull();
  });

  it('joins root paths once', () => {
    expect(repoPath('src/a.ts', 'apps/x/')).toBe('apps/x/src/a.ts');
    expect(repoPath('apps/x/src/a.ts', 'apps/x')).toBe('apps/x/src/a.ts');
    expect(repoPath('src/a.ts')).toBe('src/a.ts');
  });
});

describe('what the frames need', () => {
  it('tells source from compiled-only stacks', () => {
    expect(anySourcePath(['/app/node_modules/x.js', '/app/src/a.ts'])).toBe(true);
    expect(anySourcePath(['/app/dist/a.js'])).toBe(false);
    expect(onlyCompiledPaths(['/app/dist/a.js', 'node:internal/x'])).toBe(true);
    expect(onlyCompiledPaths(['/app/dist/a.js', '/app/src/b.ts'])).toBe(false);
    expect(onlyCompiledPaths(['node:internal/x'])).toBe(false);
  });
});

describe('profileFrameLocation', () => {
  it('splits path:function:line, colons in the function included', () => {
    expect(profileFrameLocation('./src/probe.ts:read:109')).toEqual({ file: './src/probe.ts', line: 109 });
    expect(profileFrameLocation('./src/x.ts:(anonymous:L#79:C#25):79')).toEqual({ file: './src/x.ts', line: 79 });
    expect(profileFrameLocation('/app/shop/views.py:checkout:12')).toEqual({ file: '/app/shop/views.py', line: 12 });
    expect(profileFrameLocation(':(idle):0')).toBeNull();
    expect(profileFrameLocation('main.(*server).run')).toBeNull();
    expect(profileFrameLocation('github.com/example/orders/pkg.Run')).toBeNull();
  });
});

describe('repository settings lines', () => {
  it('reads and writes service = url [path]', () => {
    const text = [
      '# comment',
      'orders = https://github.com/example/orders',
      ' shop/cart =  https://gitlab.com/example/shop   services/cart ',
      'broken line',
      '= https://github.com/example/x',
      '',
    ].join('\n');
    const repos = parseRepositoryLines(text);
    expect(repos).toEqual({
      orders: { url: 'https://github.com/example/orders' },
      'shop/cart': { url: 'https://gitlab.com/example/shop', path: 'services/cart' },
    });
    expect(formatRepositoryLines(repos)).toBe(
      'orders = https://github.com/example/orders\nshop/cart = https://gitlab.com/example/shop services/cart'
    );
    expect(formatRepositoryLines(undefined)).toBe('');
  });
});
