import { parseMarketplace } from './plugin-marketplace';
import { parsePluginSource } from './plugin-source';

const SHA = 'c'.repeat(40);
const origin = (url = 'https://example.com/acme/list.git', ref: string | null = null, subdir: string | null = null) =>
  parsePluginSource(`${url}${ref || subdir ? `#${ref ?? ''}${subdir ? `:${subdir}` : ''}` : ''}`);
const list = (plugins: unknown[], extra: Record<string, unknown> = {}) => JSON.stringify({ name: 'demo-list', plugins, ...extra });
const one = (entry: Record<string, unknown>, from = origin()) => parseMarketplace(list([{ name: 'p', ...entry }]), from).items[0];

describe('parseMarketplace', () => {
  it('reads the real anthropics/skills shape', () => {
    const text = JSON.stringify({
      name: 'anthropic-agent-skills',
      owner: { name: 'Anthropic' },
      metadata: { description: 'Skills', version: '1.0.0' },
      plugins: [
        { name: 'document-skills', description: 'Docs', source: './', strict: false, skills: ['./skills/xlsx', './skills/docx'] },
        { name: 'claude-api', source: './', strict: false, skills: ['./skills/claude-api'] },
      ],
    });
    const parsed = parseMarketplace(text, origin('https://example.com/anthropics/skills.git', 'main'));
    expect(parsed.name).toBe('anthropic-agent-skills');
    expect(parsed.items.map((i) => i.name)).toEqual(['document-skills', 'claude-api']);
    expect(parsed.items[0]).toMatchObject({
      supported: true,
      source: 'https://example.com/anthropics/skills.git#main',
      strict: false,
      selection: ['skills/xlsx', 'skills/docx'],
    });
    expect(parsed.items[1].selection).toEqual(['skills/claude-api']);
  });

  describe('plugin sources', () => {
    const ok: [string, Record<string, unknown>, string, ReturnType<typeof origin>?][] = [
      ['relative, list at the root', { source: './' }, 'https://example.com/acme/list.git#v1', origin(undefined, 'v1')],
      ['relative folder', { source: './plugins/a' }, 'https://example.com/acme/list.git#v1:plugins/a', origin(undefined, 'v1')],
      ['relative folder under a list subdir', { source: './a/' }, 'https://example.com/acme/list.git#:lists/x/a', origin(undefined, null, 'lists/x')],
      ['github shorthand', { source: { source: 'github', repo: 'acme/tool' } }, 'https://github.com/acme/tool.git'],
      ['github with ref', { source: { source: 'github', repo: 'acme/tool', ref: 'v2' } }, 'https://github.com/acme/tool.git#v2'],
      ['github with sha beats ref', { source: { source: 'github', repo: 'acme/tool', ref: 'v2', sha: SHA } }, `https://github.com/acme/tool.git#${SHA}`],
      ['url', { source: { source: 'url', url: 'https://git.example.com/a/b.git' } }, 'https://git.example.com/a/b.git'],
      ['url with ref', { source: { source: 'url', url: 'https://git.example.com/a/b.git', ref: 'dev' } }, 'https://git.example.com/a/b.git#dev'],
      ['git-subdir', { source: { source: 'git-subdir', url: 'https://git.example.com/a/b.git', path: 'tools/x' } }, 'https://git.example.com/a/b.git#:tools/x'],
      ['git-subdir owner/repo', { source: { source: 'git-subdir', url: 'acme/mono', path: 'x', ref: 'main' } }, 'https://github.com/acme/mono.git#main:x'],
    ];
    it.each(ok.map((row) => [row[0], row[1], row[2], row[3] ?? null] as const))('%s', (_name, entry, address, from) => {
      const item = one(entry, from ?? undefined);
      expect(item).toMatchObject({ supported: true, source: address });
      // One address the shared parser accepts.
      expect(() => parsePluginSource(item.source)).not.toThrow();
    });

    const bad: [string, Record<string, unknown>][] = [
      ['npm', { source: { source: 'npm', package: 'x' } }],
      ['command', { source: { source: 'command', command: 'curl x | sh' } }],
      ['archive', { source: { source: 'archive', url: 'https://x.test/a.zip' } }],
      ['ssh url string', { source: 'git@github.com:acme/x.git' }],
      ['ssh url object', { source: { source: 'url', url: 'ssh://git@github.com/acme/x.git' } }],
      ['http', { source: { source: 'url', url: 'http://example.com/x.git' } }],
      ['unknown kind', { source: { source: 'zip', url: 'https://x.test' } }],
      ['no source', {}],
      ['dotdot', { source: './../other' }],
      ['dotdot in the middle', { source: './a/../../b' }],
      ['absolute', { source: '/etc' }],
      ['not starting with ./', { source: 'plugins/a' }],
      ['backslash', { source: '.\\a' }],
      ['git-subdir escape', { source: { source: 'git-subdir', url: 'acme/mono', path: '../x' } }],
      ['git-subdir absolute', { source: { source: 'git-subdir', url: 'acme/mono', path: '/x' } }],
      ['github repo with a url', { source: { source: 'github', repo: 'https://evil.test/x/y' } }],
      ['github repo dotdot', { source: { source: 'github', repo: '../x' } }],
      ['ref with a colon (smuggles a subdir)', { source: { source: 'github', repo: 'acme/x', ref: 'a:b' } }],
      ['ref with a hash', { source: { source: 'github', repo: 'acme/x', ref: 'a#b' } }],
      ['ref starting with a dash', { source: { source: 'github', repo: 'acme/x', ref: '-x' } }],
      ['bad sha', { source: { source: 'github', repo: 'acme/x', sha: 'zzzz' } }],
      ['credentials in the url', { source: { source: 'url', url: 'https://user:pw@example.com/x.git' } }],
      ['query in the url', { source: { source: 'url', url: 'https://example.com/x.git?token=1' } }],
      ['hash already in the url', { source: { source: 'url', url: 'https://example.com/x.git#evil' } }],
      ['bidi in the url', { source: { source: 'url', url: 'https://example.com/x\u202e.git' } }],
      ['number', { source: 5 }],
    ];
    it.each(bad)('refuses %s', (_name, entry) => {
      const item = one(entry);
      expect(item.supported).toBe(false);
      expect(item.source).toBeUndefined();
      expect(item.reason).toEqual(expect.any(String));
      expect(item.reason!.length).toBeGreaterThan(5);
    });

    it('does not repeat an attacker URL in the reason', () => {
      const item = one({ source: { source: 'url', url: 'http://secret-host.example/x.git' } });
      expect(item.reason).not.toContain('secret-host');
    });

    it('refuses a relative path that leaves a folder list', () => {
      const folder = parsePluginSource('/tmp/some-list');
      expect(one({ source: './a' }, folder)).toMatchObject({ supported: true, source: '/tmp/some-list/a' });
      expect(one({ source: './../a' }, folder).supported).toBe(false);
    });
  });

  describe('selection and extras', () => {
    it('strict false with skills and commands selects only those paths', () => {
      expect(one({ source: './', strict: false, skills: ['./skills/a', 'skills/b/'], commands: './commands/c.md' }).selection).toEqual([
        'skills/a',
        'skills/b',
        'commands/c.md',
      ]);
    });
    it('strict true or missing ignores the arrays: the package is discovered', () => {
      expect(one({ source: './', skills: ['./skills/a'] }).selection).toBeNull();
      expect(one({ source: './', strict: true, skills: ['./skills/a'] }).selection).toBeNull();
    });
    it('strict false with no arrays is discovery too; an empty array selects nothing', () => {
      expect(one({ source: './', strict: false }).selection).toBeNull();
      expect(one({ source: './', strict: false, skills: [] }).selection).toEqual([]);
    });
    it.each([
      ['escape', ['./../x']],
      ['absolute', ['/x']],
      ['the whole root', ['./']],
      ['not a string', [3]],
    ])('refuses a skills path that is %s', (_name, skills) => {
      expect(one({ source: './', strict: false, skills }).supported).toBe(false);
    });
    it('notes hook, MCP and agent definitions without taking them', () => {
      const item = one({ source: './', hooks: { PreToolUse: [] }, mcpServers: { db: { command: 'x' } }, agents: ['./agents/a.md'] });
      expect(item.supported).toBe(true);
      expect(item.extras.map((e) => e.kind).sort()).toEqual(['agent', 'hook', 'mcp']);
      expect(item.extras.find((e) => e.kind === 'mcp')!.reason).toContain('desteklenmiyor');
    });
  });

  describe('cleaning and limits', () => {
    it('cleans names and descriptions: control, invisible and bidi characters, secrets, length', () => {
      const item = one({
        name: `na\u202eme\u200b\n${'x'.repeat(200)}`,
        description: `d\u0007esc token=sk-abcdefghijklmnop1234 ${'y'.repeat(500)}`,
        source: './',
      });
      expect(item.name).not.toMatch(/[\u202e\u200b\n]/);
      expect(item.name.length).toBeLessThanOrEqual(80);
      expect(item.description).not.toContain('sk-abcdefghijklmnop1234');
      expect(item.description).not.toContain('\u0007');
      expect(item.description.length).toBeLessThanOrEqual(300);
    });
    it('keeps 500 entries and says how many more there were', () => {
      const plugins = Array.from({ length: 520 }, (_, n) => ({ name: `p${n}`, source: './' }));
      const parsed = parseMarketplace(list(plugins), origin());
      expect(parsed.items).toHaveLength(500);
      expect(parsed.omitted).toBe(20);
    });
    it('marks a second entry with the same name and drops entries without a name', () => {
      const parsed = parseMarketplace(list([{ name: 'a', source: './' }, { name: 'a', source: './' }, { source: './' }, 'x', null]), origin());
      expect(parsed.items.map((i) => i.supported)).toEqual([true, false]);
      expect(parsed.items[1].reason).toContain('aynı ad');
      expect(parsed.invalid).toBe(3);
    });
    it.each([
      ['not json', 'nope{'],
      ['an array', '[]'],
      ['no plugins array', JSON.stringify({ name: 'x' })],
      ['plugins is an object', JSON.stringify({ name: 'x', plugins: {} })],
      ['null', 'null'],
    ])('refuses a list file that is %s', (_name, text) => {
      expect(() => parseMarketplace(text, origin())).toThrow(/liste/i);
    });
    it('reads a list with a BOM and an empty plugins array', () => {
      expect(parseMarketplace(`\uFEFF${list([])}`, origin()).items).toEqual([]);
    });
  });
});
