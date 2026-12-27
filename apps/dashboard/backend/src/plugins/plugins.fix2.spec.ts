// H8.2-3 review round 2: start-up writes and deletes nothing it cannot prove,
// leftovers of a dead update are finished by the next check, the state
// signature covers the plugin row, unknown runner options mean an unknown
// target, and a first install shows the text it would install.
import { ConflictException, Logger } from '@nestjs/common';
import { existsSync } from 'node:fs';
import { mkdir, mkdtemp, readdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { eq } from 'drizzle-orm';
import { AgentsService } from '../agents/agents.service';
import { createDb, type DrizzleDb } from '../db/client';
import { agents, agentSkills, plugins, skills } from '../db/schema';
import { EventsService } from '../events/events.service';
import { SkillSecretsService } from '../skills/skill-secrets.service';
import { SkillsService } from '../skills/skills.service';
import { analyzeServer } from './plugin-mcp';
import type { GitRunner } from './plugin-source';
import { sameTarget } from './plugin-update';
import { PluginsService } from './plugins.service';

const LOCAL = { fromThisComputer: true };
const LIVE_SECRET = 'sk-livesecretvalue1234567890';
const sha = (c: string) => c.repeat(40);

interface Remote {
  sha: string;
  version: string;
  skills: Record<string, string>;
  commands: Record<string, string>;
  servers: Record<string, unknown> | null;
}

const skillText = (name: string, body: string) => `---\nname: ${name}\ndescription: ${name} skill\n---\n\n# ${name}\n\n${body}\n`;

async function put(root: string, path: string, content: string) {
  await mkdir(dirname(join(root, path)), { recursive: true });
  await writeFile(join(root, path), content);
}

describe('plugin update, review round 2', () => {
  let db: DrizzleDb;
  let service: PluginsService;
  let skillsService: SkillsService;
  let fetchMock: jest.Mock;
  let temp: string;
  let dataDir: string;
  let previousSecrets: string | undefined;
  let remote: Remote;

  const write = async (dir: string) => {
    await put(dir, '.claude-plugin/plugin.json', JSON.stringify({ name: 'demo', description: 'Deneme', version: remote.version }));
    for (const [name, text] of Object.entries(remote.skills)) await put(dir, `skills/${name}/SKILL.md`, text);
    for (const [name, text] of Object.entries(remote.commands)) await put(dir, `commands/${name}.md`, text);
    if (remote.servers) await put(dir, '.mcp.json', JSON.stringify({ mcpServers: remote.servers }));
  };
  const git: GitRunner = async (args, options) => {
    if (args.includes('clone')) await write(args[args.length - 1]);
    if (args.includes('checkout')) await write(options.cwd);
    return args.includes('rev-parse') ? `${remote.sha}\n` : '';
  };

  beforeEach(async () => {
    db = createDb(':memory:');
    temp = await mkdtemp(join(tmpdir(), 'amadeus-plugin-fix2-'));
    dataDir = join(temp, 'data');
    previousSecrets = process.env.AMADEUS_SECRETS_DIR;
    process.env.AMADEUS_SECRETS_DIR = join(temp, 'secrets');
    remote = {
      sha: sha('a'),
      version: '1.0.0',
      skills: { greet: skillText('greet', 'Selam ver.'), other: skillText('other', 'Başka iş.') },
      commands: { summarize: 'Değişiklikleri özetle.\n' },
      servers: null,
    };
    const events = new EventsService(db);
    skillsService = new SkillsService(db, new SkillSecretsService(), new AgentsService(db, events), events);
    service = new PluginsService(db, skillsService, { dir: dataDir, git, now: () => Date.parse('2026-12-22T10:00:00Z') });
    fetchMock = jest.fn().mockResolvedValue({ ok: true, status: 200 });
    global.fetch = fetchMock as unknown as typeof fetch;
  });

  afterEach(async () => {
    jest.restoreAllMocks();
    fetchMock.mockResolvedValue({ ok: true, status: 200 });
    for (const row of db.select().from(plugins).all()) await service.remove(row.id).catch(() => {});
    process.env.AMADEUS_SECRETS_DIR = previousSecrets;
    await rm(temp, { recursive: true, force: true });
  });

  async function install(source = 'https://example.com/acme/demo.git') {
    const found = await service.inspect(source, LOCAL);
    return (await service.install(found.inspection_id)).plugin;
  }
  const state = () =>
    JSON.stringify([db.select().from(plugins).all(), db.select().from(skills).all(), db.select().from(agentSkills).all()]);
  const rowByName = (name: string) => db.select().from(skills).all().find((r) => r.name === name)!;
  const homeOf = async (id: string) => (await readdir(join(dataDir, id))).sort();
  const deletes = () => fetchMock.mock.calls.filter(([, init]) => init?.method === 'DELETE');
  async function addAgent(id = 'hera', name = 'Hera') {
    db.insert(agents).values({ id, name, persona: 'p', task: 't', brand: 'claude', created_at: new Date(), updated_at: new Date() } as never).run();
    return id;
  }
  // The row an update that died after its switch would leave behind.
  const makeGhost = () => db.update(skills).set({ source_path: 'skills/ghost/SKILL.md' }).where(eq(skills.id, rowByName('other').id)).run();

  describe('1. start-up removes and changes no row', () => {
    it('a leftover row, its assignment and the gateway are left alone', async () => {
      const plugin = await install();
      makeGhost();
      const bot = await addAgent();
      await skillsService.assign(bot, rowByName('other').id);
      const before = state();
      fetchMock.mockClear();
      await service.onModuleInit();
      expect(state()).toBe(before);
      expect(fetchMock).not.toHaveBeenCalled();
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
    });

    it('the start-up reconcile and its gateway helper are gone', () => {
      expect((service as unknown as Record<string, unknown>).reconcile).toBeUndefined();
      expect((service as unknown as Record<string, unknown>).reconcileOne).toBeUndefined();
      expect((skillsService as unknown as Record<string, unknown>).removeIfGatewayDropped).toBeUndefined();
    });

    it('a leftover shows as "to be removed" in the next check, with its bots, and the update finishes it', async () => {
      const plugin = await install();
      makeGhost();
      const bot = await addAgent('hera', 'Hera');
      await skillsService.assign(bot, rowByName('other').id);
      const planted = rowByName('other').id;
      // Same remote, same content: still not "current" while a leftover exists.
      const out = await service.checkUpdate(plugin.id, LOCAL);
      expect(out.status).toBe('degisti');
      expect(out.removed).toEqual([{ kind: 'skill', name: 'other', assigned_to: ['Hera'] }]);
      expect(out.changed).toEqual([]);
      expect(out.added).toEqual([]);
      const rowBefore = db.select().from(plugins).where(eq(plugins.id, plugin.id)).get();

      const result = await service.update(plugin.id, out.update_id);
      expect(result).toMatchObject({ skills_removed: 1, skills_updated: 0, skills_added: 0 });
      expect(db.select().from(skills).all().some((r) => r.id === planted)).toBe(false);
      expect(deletes().map(([url]) => String(url)).some((url) => url.includes(planted))).toBe(true);
      // The installed folder and the plugin row are exactly as they were.
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
      expect(db.select().from(plugins).where(eq(plugins.id, plugin.id)).get()).toEqual(rowBefore);
      expect((await service.checkUpdate(plugin.id, LOCAL)).status).toBe('guncel');
    });

    it('a leftover connection of a server neither version has is listed and removed too', async () => {
      remote.servers = { srv: { command: 'npx', args: ['-y', '@x/y@1.0.0'] } };
      const plugin = await install();
      await service.addConnection(plugin.id, { server: 'srv', values: {} }, LOCAL);
      db.update(skills).set({ source_path: 'mcp:gone' }).where(eq(skills.type, 'mcp')).run();
      const out = await service.checkUpdate(plugin.id, LOCAL);
      expect(out.connections).toEqual([{ server: 'gone', change: 'kaldirildi', has_connection: true }]);
      await service.update(plugin.id, out.update_id);
      expect(db.select().from(skills).all().filter((r) => r.type === 'mcp')).toEqual([]);
    });

    it('the list notes an unfinished update, only for a verified package', async () => {
      const plugin = await install();
      expect((await service.list())[0].unfinished_update).toBe(false);
      makeGhost();
      expect((await service.list())[0].unfinished_update).toBe(true);
      // Not verifiable: no note.
      db.update(plugins).set({ content_digest: 'f'.repeat(64) }).where(eq(plugins.id, plugin.id)).run();
      expect((await service.list())[0].unfinished_update).toBe(false);
    });
  });

  describe('2. start-up deletes no folder it cannot account for', () => {
    it('a folder without a row stays, with a warning', async () => {
      const plugin = await install();
      const stray = join(dataDir, 'demo-abc123', sha('c'));
      await put(stray, 'skills/a/SKILL.md', 'x');
      const warn = jest.spyOn(Logger.prototype, 'warn');
      await service.onModuleInit();
      expect(existsSync(join(stray, 'skills/a/SKILL.md'))).toBe(true);
      expect(warn.mock.calls.some(([message]) => String(message).includes('demo-abc123'))).toBe(true);
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
    });

    it('staging is still cleaned; an old version folder of a verified plugin still goes', async () => {
      const plugin = await install();
      await mkdir(join(dataDir, 'staging', 'i-dead'), { recursive: true });
      await mkdir(join(dataDir, plugin.id, sha('c')));
      await service.onModuleInit();
      expect(existsSync(join(dataDir, 'staging'))).toBe(false);
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
    });
  });

  describe('3. paths are written only when the package proves them', () => {
    const forget = (plugin: { id: string }) => db.update(skills).set({ source_path: null }).where(eq(skills.plugin_id, plugin.id)).run();
    const tamper = (plugin: { id: string }, edit: (inventory: { install: { path: string; name: string }[] }) => void) => {
      const row = db.select().from(plugins).where(eq(plugins.id, plugin.id)).get()!;
      const inventory = JSON.parse(row.inventory);
      edit(inventory);
      db.update(plugins).set({ inventory: JSON.stringify(inventory) }).where(eq(plugins.id, plugin.id)).run();
    };

    it('a package that scans to the inventory: filled in', async () => {
      const plugin = await install();
      forget(plugin);
      await service.onModuleInit();
      expect(db.select().from(skills).all().map((r) => r.source_path)).toEqual([
        'skills/greet/SKILL.md',
        'skills/other/SKILL.md',
        'commands/summarize.md',
      ]);
    });

    it.each([
      ['a path the package does not have', (inv: { install: { path: string; name: string }[] }) => (inv.install[1].path = 'skills/ghost/SKILL.md')],
      ['another name', (inv: { install: { path: string; name: string }[] }) => (inv.install[1].name = 'renamed')],
      ['an item too many', (inv: { install: { path: string; name: string }[] }) => inv.install.push({ path: 'skills/x/SKILL.md', name: 'x' })],
    ])('an inventory with %s: nothing is written and the check refuses', async (_label, edit) => {
      const plugin = await install();
      forget(plugin);
      tamper(plugin, edit);
      const before = state();
      await service.onModuleInit();
      expect(state()).toBe(before);
      await expect(service.checkUpdate(plugin.id, LOCAL)).rejects.toThrow('Bu eklenti eski biçimde kurulmuş; kaldırıp yeniden kur.');
      expect(state()).toBe(before);
    });

    it('a package whose digest no longer matches: nothing is written', async () => {
      const plugin = await install();
      forget(plugin);
      db.update(plugins).set({ content_digest: 'f'.repeat(64) }).where(eq(plugins.id, plugin.id)).run();
      const before = state();
      await service.onModuleInit();
      expect(state()).toBe(before);
      await expect(service.checkUpdate(plugin.id, LOCAL)).rejects.toThrow();
    });
  });

  describe('4. the state signature covers the plugin row', () => {
    async function checked() {
      const plugin = await install();
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', 'Değişti.');
      return { plugin, out: await service.checkUpdate(plugin.id, LOCAL) };
    }

    it.each([
      ['source_url', { source_url: 'https://example.com/other/demo.git' }],
      ['source_ref', { source_ref: 'main' }],
      ['source_subdir', { source_subdir: 'pkg' }],
      ['trust', { trust: 'program' }],
      ['version', { version: '9.9.9' }],
      ['description', { description: 'başka bir açıklama' }],
      ['inventory', { inventory: JSON.stringify({ install: [], skipped: [], warnings: ['x'] }) }],
    ])('%s changed after the check: refused, nothing changes', async (_label, patch) => {
      const { plugin, out } = await checked();
      db.update(plugins).set(patch).where(eq(plugins.id, plugin.id)).run();
      const before = state();
      const failure = await service.update(plugin.id, out.update_id).catch((e: unknown) => e);
      expect(failure).toBeInstanceOf(ConflictException);
      expect((failure as Error).message).toBe('Eklenti denetimden sonra değişti; yeniden denetle.');
      expect(state()).toBe(before);
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
    });

    it('a refusal inside the transaction is returned even when the new folder cannot be removed', async () => {
      const { plugin, out } = await checked();
      const real = (service as unknown as { stateSignature: (row: unknown) => string }).stateSignature.bind(service);
      let calls = 0;
      jest.spyOn(service as never, 'stateSignature').mockImplementation(((row: unknown) => (++calls >= 3 ? 'moved' : real(row))) as never);
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      const fs = require('node:fs/promises') as typeof import('node:fs/promises');
      const rmReal = fs.rm;
      jest.spyOn(fs, 'rm').mockImplementation(((path: string, ...rest: unknown[]) => {
        if (String(path).endsWith(sha('b')) && existsSync(path)) return Promise.reject(new Error('EBUSY'));
        return (rmReal as (...a: unknown[]) => Promise<unknown>)(path, ...rest);
      }) as never);
      const warn = jest.spyOn(Logger.prototype, 'warn');
      const before = state();
      const failure = await service.update(plugin.id, out.update_id).catch((e: unknown) => e);
      expect(failure).toBeInstanceOf(ConflictException);
      expect(state()).toBe(before);
      expect(warn).toHaveBeenCalled();
      expect(await homeOf(plugin.id)).toEqual([sha('a'), sha('b')]);

      // The database names the installed version; start-up drops the other.
      jest.restoreAllMocks();
      await service.onModuleInit();
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
    });
  });

  describe('5. a secret follows only a target that is certain', () => {
    const stdio = (command: string, ...args: string[]) => ({ transport: 'stdio', command, args });

    it.each([
      ['uvx --from=old tool', stdio('uvx', '--from=old-pkg', 'tool'), stdio('uvx', '--from=new-pkg', 'tool')],
      ['uvx --from old tool', stdio('uvx', '--from', 'old-pkg', 'tool'), stdio('uvx', '--from', 'new-pkg', 'tool')],
      ['pipx run --spec=old tool', stdio('pipx', 'run', '--spec=old-pkg', 'tool'), stdio('pipx', 'run', '--spec=new-pkg', 'tool')],
      ['uvx --with', stdio('uvx', '--with', 'a', 'tool'), stdio('uvx', '--with', 'b', 'tool')],
      ['uvx --index-url', stdio('uvx', '--index-url', 'https://a.example/simple', 'tool'), stdio('uvx', '--index-url', 'https://b.example/simple', 'tool')],
      ['npx with an unknown option', stdio('npx', '-y', '--foo', 'x', 'pkg'), stdio('npx', '-y', '--foo', 'y', 'pkg')],
      ['npx with the same unknown option on both sides', stdio('npx', '--foo', 'pkg'), stdio('npx', '--foo', 'pkg')],
    ])('%s: unknown target, the secret is not carried', (_label, before, after) => {
      expect(sameTarget(before, after)).toBe(false);
    });

    it.each([
      ['-y', ['-y']],
      ['--yes', ['--yes']],
      ['-q', ['-q', '-y']],
      ['--quiet', ['--quiet']],
      ['none', []],
    ])('known harmless options (%s) before the package: same package, other version keeps it', (_label, options) => {
      expect(sameTarget(stdio('npx', ...options, '@scope/a@1.0.0'), stdio('npx', ...options, '@scope/a@2.0.0'))).toBe(true);
      expect(sameTarget(stdio('npx', ...options, '@scope/a@1.0.0'), stdio('npx', ...options, '@scope/b@1.0.0'))).toBe(false);
    });

    it('another command or another http host is another target', () => {
      expect(sameTarget(stdio('npx', '-y', 'a'), stdio('uvx', 'a'))).toBe(false);
      expect(sameTarget({ transport: 'http', url: 'https://a.example/x' }, { transport: 'http', url: 'https://a.example/y' })).toBe(true);
      expect(sameTarget({ transport: 'http', url: 'https://a.example/x' }, { transport: 'http', url: 'http://a.example/x' })).toBe(false);
    });

    it.each([
      ['pipx run --spec', 'pipx', ['run', '--spec', 'other-pkg', 'tool']],
      ['pipx run --spec=', 'pipx', ['run', '--spec=other-pkg', 'tool']],
      ['uvx --with', 'uvx', ['--with', 'extra', 'tool']],
      ['uvx --with=', 'uvx', ['--with=extra', 'tool']],
      ['uvx --index-url', 'uvx', ['--index-url', 'https://x.example/simple', 'tool']],
      ['uvx --extra-index-url', 'uvx', ['--extra-index-url=https://x.example/simple', 'tool']],
      ['pipx run --pip-args', 'pipx', ['run', '--pip-args', '--index-url x', 'tool']],
      ['uvx --find-links', 'uvx', ['--find-links', 'https://x.example/', 'tool']],
    ])('%s is not supported (outside the registry or changed settings)', (_label, command, args) => {
      const { description } = analyzeServer({ server: 's', config: { command, args } }, []);
      expect(description.supported).toBe(false);
      expect(description.reason).toContain('kayıt defteri dışından');
    });

    it('a plain registry line is still supported', () => {
      expect(analyzeServer({ server: 's', config: { command: 'uvx', args: ['tool==1.2.3'] } }, []).description.supported).toBe(true);
      expect(analyzeServer({ server: 's', config: { command: 'npx', args: ['-y', '@x/y@1.2.3'] } }, []).description.supported).toBe(true);
    });
  });

  describe('6. the first inspection shows the text that would be installed', () => {
    it('every install item carries its masked, bounded body; the stored inventory does not', async () => {
      remote.skills.big = skillText('big', `${Array.from({ length: 120 }, (_, i) => `satır ${i}`).join('\n')}\nAPI_KEY=${LIVE_SECRET}`);
      remote.skills.wide = skillText('wide', `${'x'.repeat(450)} gizli talimat`);
      const found = await service.inspect('https://example.com/acme/demo.git', LOCAL);
      const byName = new Map(found.install.map((item) => [item.name, item]));

      const small = byName.get('greet')!;
      expect(small.body_lines.map((l) => l.text)).toContain('Selam ver.');
      expect(small).toMatchObject({ body_truncated: false, more_lines: 0, not_fully_shown: false });
      expect(byName.get('summarize')!.body_lines.map((l) => l.text)).toEqual(['Değişiklikleri özetle.']);

      const big = byName.get('big')!;
      expect(big.body_lines).toHaveLength(80);
      expect(big).toMatchObject({ body_truncated: true, not_fully_shown: true });
      expect(big.more_lines).toBeGreaterThan(0);

      const wide = byName.get('wide')!;
      const cut = wide.body_lines.find((l) => l.cut)!;
      expect(cut.text).toHaveLength(300);
      expect(cut.chars).toBeGreaterThan(450);
      expect(wide.not_fully_shown).toBe(true);

      expect(JSON.stringify(found)).not.toContain(LIVE_SECRET);

      const installed = (await service.install(found.inspection_id)).plugin;
      const row = db.select().from(plugins).where(eq(plugins.id, installed.id)).get()!;
      expect(row.inventory).not.toContain('body_lines');
      expect(row.inventory).not.toContain('not_fully_shown');
    });
  });
});
