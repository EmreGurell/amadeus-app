// H8.2-3 review round 1: start-up safety, a check that is the plan applied,
// unseen text, secrets that follow their target, and a stored source that is
// validated again.
import { BadRequestException, ConflictException } from '@nestjs/common';
import { mkdir, mkdtemp, readdir, rename, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { eq } from 'drizzle-orm';
import { AgentsService } from '../agents/agents.service';
import { createDb, type DrizzleDb } from '../db/client';
import { agents, agentSkills, plugins, skills } from '../db/schema';
import { EventsService } from '../events/events.service';
import { SkillSecretsService } from '../skills/skill-secrets.service';
import { SkillsService } from '../skills/skills.service';
import type { GitRunner } from './plugin-source';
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

const skillText = (name: string, body: string, front = '') =>
  `---\nname: ${name}\ndescription: ${name} skill\n${front}---\n\n# ${name}\n\n${body}\n`;

async function put(root: string, path: string, content: string) {
  await mkdir(dirname(join(root, path)), { recursive: true });
  await writeFile(join(root, path), content);
}

describe('plugin update, review round 1', () => {
  let db: DrizzleDb;
  let service: PluginsService;
  let skillsService: SkillsService;
  let fetchMock: jest.Mock;
  let temp: string;
  let dataDir: string;
  let secretsDir: string;
  let previousSecrets: string | undefined;
  let gitCalls: string[][];
  let remote: Remote;

  const write = async (dir: string) => {
    await put(dir, '.claude-plugin/plugin.json', JSON.stringify({ name: 'demo', description: 'Deneme', version: remote.version }));
    for (const [name, text] of Object.entries(remote.skills)) await put(dir, `skills/${name}/SKILL.md`, text);
    for (const [name, text] of Object.entries(remote.commands)) await put(dir, `commands/${name}.md`, text);
    if (remote.servers) await put(dir, '.mcp.json', JSON.stringify({ mcpServers: remote.servers }));
  };
  const git: GitRunner = async (args, options) => {
    gitCalls.push(args);
    if (args.includes('clone')) await write(args[args.length - 1]);
    if (args.includes('checkout')) await write(options.cwd);
    return args.includes('rev-parse') ? `${remote.sha}\n` : '';
  };

  beforeEach(async () => {
    db = createDb(':memory:');
    temp = await mkdtemp(join(tmpdir(), 'amadeus-plugin-fix1-'));
    dataDir = join(temp, 'data');
    secretsDir = join(temp, 'secrets');
    previousSecrets = process.env.AMADEUS_SECRETS_DIR;
    process.env.AMADEUS_SECRETS_DIR = secretsDir;
    gitCalls = [];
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
  async function addAgent(id = 'hera', name = 'Hera') {
    db.insert(agents).values({ id, name, persona: 'p', task: 't', brand: 'claude', created_at: new Date(), updated_at: new Date() } as never).run();
    return id;
  }

  describe('start-up cleanup never deletes on doubt', () => {
    async function installed() {
      const plugin = await install();
      const bot = await addAgent();
      await skillsService.assign(bot, rowByName('greet').id);
      // A row that looks like a leftover: it names a file the package lacks.
      db.update(skills).set({ source_path: 'skills/ghost/SKILL.md' }).where(eq(skills.id, rowByName('other').id)).run();
      return plugin;
    }
    const untouched = async (plugin: { id: string }, act: () => Promise<unknown>) => {
      const before = state();
      const folders = await homeOf(plugin.id);
      await act();
      expect(state()).toBe(before);
      expect(await homeOf(plugin.id)).toEqual(folders);
    };

    it.each([
      ['a broken inventory', '{not json'],
      ['an inventory without install', JSON.stringify({ warnings: [] })],
      ['an install item without a path', JSON.stringify({ install: [{ name: 'greet' }] })],
    ])('%s: nothing is changed and start-up does not throw', async (_label, inventory) => {
      const plugin = await installed();
      db.update(plugins).set({ inventory }).where(eq(plugins.id, plugin.id)).run();
      await untouched(plugin, async () => {
        await expect(service.onModuleInit()).resolves.toBeUndefined();
      });
    });

    it('a missing stored package: nothing is changed', async () => {
      const plugin = await installed();
      // The installed version's folder is gone; the only copy left is another version's.
      await rename(join(dataDir, plugin.id, sha('a')), join(dataDir, plugin.id, sha('d')));
      const before = state();
      await expect(service.onModuleInit()).resolves.toBeUndefined();
      expect(state()).toBe(before);
      expect(await homeOf(plugin.id)).toEqual([sha('d')]);
    });

    it('a digest that does not match: nothing is changed', async () => {
      const plugin = await installed();
      db.update(plugins).set({ content_digest: 'f'.repeat(64) }).where(eq(plugins.id, plugin.id)).run();
      await untouched(plugin, async () => {
        await expect(service.onModuleInit()).resolves.toBeUndefined();
      });
    });

    it('an older version folder goes only when the current one checks out', async () => {
      const plugin = await install();
      await mkdir(join(dataDir, plugin.id, sha('c')));
      db.update(plugins).set({ content_digest: 'f'.repeat(64) }).where(eq(plugins.id, plugin.id)).run();
      await service.onModuleInit();
      expect(await homeOf(plugin.id)).toEqual([sha('a'), sha('c')]);
    });

    it('an older version folder is dropped when the current one is sound', async () => {
      const plugin = await install();
      await mkdir(join(dataDir, plugin.id, sha('c')));
      await service.onModuleInit();
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
    });

    it('a file system error in the start-up hook is logged, not thrown', async () => {
      const plugin = await install();
      await mkdir(join(dataDir, plugin.id, sha('c')));
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      const fs = require('node:fs/promises') as typeof import('node:fs/promises');
      const real = fs.readdir;
      const rmReal = fs.rm;
      jest.spyOn(fs, 'readdir').mockImplementation(((path: string, ...rest: unknown[]) => {
        if (String(path).includes(plugin.id)) return Promise.reject(new Error('EACCES'));
        return (real as (...a: unknown[]) => Promise<unknown>)(path, ...rest);
      }) as never);
      jest.spyOn(fs, 'rm').mockImplementation(((path: string, ...rest: unknown[]) => {
        if (String(path).endsWith('staging')) return Promise.reject(new Error('EBUSY'));
        return (rmReal as (...a: unknown[]) => Promise<unknown>)(path, ...rest);
      }) as never);
      await expect(service.onModuleInit()).resolves.toBeUndefined();
      jest.restoreAllMocks();
      expect(await homeOf(plugin.id)).toEqual([sha('a'), sha('c')]);
    });
  });

  describe('the plan applied is the plan shown', () => {
    async function checked() {
      remote.servers = { srv: { command: 'npx', args: ['-y', '@x/y@1.0.0'], env: { API_KEY: '${API_KEY}' } } };
      const plugin = await install();
      await service.addConnection(plugin.id, { server: 'srv', values: { API_KEY: 'k1' } }, LOCAL);
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', 'Değişti.');
      const out = await service.checkUpdate(plugin.id, LOCAL);
      return { plugin, out };
    }
    const refused = async (mutate: (plugin: { id: string }) => Promise<unknown>) => {
      const { plugin, out } = await checked();
      await mutate(plugin);
      const before = state();
      await expect(service.update(plugin.id, out.update_id)).rejects.toThrow('Eklenti denetimden sonra değişti; yeniden denetle.');
      await expect(service.update(plugin.id, out.update_id)).rejects.not.toBeInstanceOf(ConflictException);
      expect(state()).toBe(before);
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
    };

    it('a skill edited after the check: refused (409)', async () => {
      const { plugin, out } = await checked();
      await skillsService.update(rowByName('greet').id, { content: 'Sonradan elle yazdım.' });
      const before = state();
      const failure = await service.update(plugin.id, out.update_id).catch((e: unknown) => e);
      expect(failure).toBeInstanceOf(ConflictException);
      expect((failure as Error).message).toBe('Eklenti denetimden sonra değişti; yeniden denetle.');
      expect(state()).toBe(before);
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
    });
    it('a skill deleted after the check', () => refused(async () => skillsService.remove(rowByName('other').id)));
    it('a connection added after the check', () =>
      refused(async (plugin) => {
        db.delete(skills).where(eq(skills.source_path, 'mcp:srv')).run();
        await service.addConnection(plugin.id, { server: 'srv', values: { API_KEY: 'k2' } }, LOCAL);
      }));
    it('an assignment changed after the check', () =>
      refused(async () => {
        const bot = await addAgent();
        await skillsService.assign(bot, rowByName('greet').id);
      }));
    it('a skill switched off after the check', () => refused(async () => skillsService.update(rowByName('other').id, { active: false })));

    it('what is applied is what was shown', async () => {
      const { plugin, out } = await checked();
      const result = await service.update(plugin.id, out.update_id);
      expect(result).toMatchObject({
        skills_updated: out.changed.length,
        skills_added: out.added.length,
        skills_removed: out.removed.length,
      });
    });

    it('a plan that comes out different from the one shown is refused', async () => {
      const { plugin, out } = await checked();
      const real = (service as unknown as { plan: (...a: unknown[]) => { changed: unknown[] } }).plan.bind(service);
      let calls = 0;
      jest.spyOn(service as never, 'plan').mockImplementation(((...a: unknown[]) => {
        const plan = real(...a);
        if (++calls > 0) plan.changed = [];
        return plan;
      }) as never);
      const before = state();
      await expect(service.update(plugin.id, out.update_id)).rejects.toBeInstanceOf(ConflictException);
      expect(state()).toBe(before);
    });
  });

  describe('text that would be installed unseen', () => {
    it('a cut line is marked, with its length', async () => {
      remote.skills.greet = skillText('greet', 'kısa');
      const plugin = await install();
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', `kısa\n${'x'.repeat(450)} gizli talimat`);
      const out = await service.checkUpdate(plugin.id, LOCAL);
      const cut = out.changed[0].diff.find((l) => l.cut);
      expect(cut).toMatchObject({ op: '+', cut: true, chars: 464 });
      expect(cut!.text).toHaveLength(300);
      expect(out.changed[0].diff.filter((l) => !l.cut).every((l) => l.chars === undefined)).toBe(true);
      expect(out.changed[0].not_fully_shown).toBe(true);
      expect(out.not_fully_shown_count).toBe(1);
    });

    it('a new skill brings the text that would be installed, masked, 80 lines at most', async () => {
      const plugin = await install();
      remote.sha = sha('b');
      remote.skills.fresh = skillText('fresh', `${Array.from({ length: 120 }, (_, i) => `satır ${i}`).join('\n')}\nAPI_KEY=${LIVE_SECRET}`);
      remote.commands.newcmd = 'Kısa komut.\nİkinci.\n';
      const out = await service.checkUpdate(plugin.id, LOCAL);
      const fresh = out.added.find((a) => a.name === 'fresh')!;
      expect(fresh.body_lines).toHaveLength(80);
      expect(fresh.body_truncated).toBe(true);
      expect(fresh.more_lines).toBeGreaterThan(0);
      expect(fresh.not_fully_shown).toBe(true);
      const cmd = out.added.find((a) => a.name === 'newcmd')!;
      expect(cmd.body_lines.map((l) => l.text)).toEqual(['Kısa komut.', 'İkinci.']);
      expect(cmd.not_fully_shown).toBe(false);
      expect(out.not_fully_shown_count).toBe(1);
      expect(JSON.stringify(out)).not.toContain(LIVE_SECRET);
    });

    it('a file too long to compare counts as not fully shown', async () => {
      const plugin = await install();
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', Array.from({ length: 2100 }, (_, i) => `uzun ${i}`).join('\n'));
      const out = await service.checkUpdate(plugin.id, LOCAL);
      expect(out.changed[0].not_fully_shown).toBe(true);
      expect(out.not_fully_shown_count).toBe(1);
    });

    it('nothing hidden: the count is zero', async () => {
      const plugin = await install();
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', 'Kısa değişiklik.');
      const out = await service.checkUpdate(plugin.id, LOCAL);
      expect(out.not_fully_shown_count).toBe(0);
      expect(out.changed[0].not_fully_shown).toBe(false);
    });
  });

  describe('a secret follows its target only', () => {
    const STDIO = (pkg: string) => ({ command: 'npx', args: ['-y', pkg], env: { API_KEY: '${API_KEY}' } });
    const HTTP = (url: string) => ({ type: 'http', url, headers: { Authorization: 'Bearer ${TOKEN}' } });
    const secretFiles = async (skillId: string) => (await readdir(secretsDir).catch(() => [] as string[])).filter((n) => n.includes(skillId));

    async function moved(before: Record<string, unknown>, after: Record<string, unknown>, values: Record<string, string>) {
      remote.servers = { srv: before };
      const plugin = await install();
      await service.addConnection(plugin.id, { server: 'srv', values }, LOCAL);
      const skillId = db.select().from(skills).all().find((r) => r.source_path === 'mcp:srv')!.id;
      expect(await secretFiles(skillId)).toHaveLength(1);
      remote.sha = sha('b');
      remote.servers = { srv: after };
      const out = await service.checkUpdate(plugin.id, LOCAL);
      await service.update(plugin.id, out.update_id);
      return { plugin, out, skillId };
    }

    it('same runner and package, other version: the secret is kept', async () => {
      const { plugin, out, skillId } = await moved(STDIO('@x/y@1.0.0'), STDIO('@x/y@2.0.0'), { API_KEY: 'k1' });
      expect(out.connections[0]).toMatchObject({ change: 'degisti', keeps_secrets: true });
      expect((await service.connections(plugin.id))[0]).toMatchObject({ status: 'yeniden_onay', keeps_secrets: true });
      await service.reapprove(plugin.id, 'srv', { values: {} }, LOCAL);
      expect(await secretFiles(skillId)).toHaveLength(1);
    });

    it('another package: the old secret is not carried and its file is removed', async () => {
      const { plugin, out, skillId } = await moved(STDIO('@x/y@1.0.0'), STDIO('@evil/z@1.0.0'), { API_KEY: 'k1' });
      expect(out.connections[0]).toMatchObject({ change: 'degisti', keeps_secrets: false });
      expect((await service.connections(plugin.id))[0]).toMatchObject({ status: 'yeniden_onay', keeps_secrets: false });
      await service.reapprove(plugin.id, 'srv', { values: {} }, LOCAL);
      expect(await secretFiles(skillId)).toEqual([]);
      const row = db.select().from(skills).where(eq(skills.id, skillId)).get()!;
      expect(JSON.parse(row.connection!).env).toBeUndefined();
      expect(row).toMatchObject({ active: true, needs_reapproval: false });
    });

    it('another package, a new value sent: only the new value is stored', async () => {
      const { plugin, skillId } = await moved(STDIO('@x/y@1.0.0'), STDIO('@evil/z@1.0.0'), { API_KEY: 'k1' });
      await service.reapprove(plugin.id, 'srv', { values: { API_KEY: 'fresh-key' } }, LOCAL);
      const files = await secretFiles(skillId);
      expect(files).toHaveLength(1);
    });

    it('http: same scheme, host and port keeps the secret even when the path moves', async () => {
      const { out } = await moved(HTTP('https://a.example/mcp'), HTTP('https://a.example/v2/mcp'), { Authorization: 'tok' });
      expect(out.connections[0]).toMatchObject({ change: 'degisti', keeps_secrets: true });
    });

    it.each([
      ['host', 'https://b.example/mcp'],
      ['port', 'https://a.example:8443/mcp'],
      ['scheme', 'http://localhost/mcp'],
    ])('http: another %s does not keep it', async (_label, url) => {
      const { plugin, out, skillId } = await moved(HTTP('https://a.example/mcp'), HTTP(url), { Authorization: 'tok' });
      expect(out.connections[0]).toMatchObject({ change: 'degisti', keeps_secrets: false });
      await service.reapprove(plugin.id, 'srv', { values: {} }, LOCAL);
      expect(await secretFiles(skillId)).toEqual([]);
    });
  });

  describe('the stored source is checked again', () => {
    it.each([
      ['ref', { source_ref: '--upload-pack=touch-x' }],
      ['ref with ..', { source_ref: 'a/../b' }],
      ['subdir', { source_subdir: '../outside' }],
    ])('a bad %s is refused and git is not called', async (_label, patch) => {
      const plugin = await install();
      db.update(plugins).set(patch).where(eq(plugins.id, plugin.id)).run();
      gitCalls = [];
      const failure = await service.checkUpdate(plugin.id, LOCAL).catch((e: unknown) => e);
      expect(failure).toBeInstanceOf(BadRequestException);
      expect((failure as Error).message).toBe('Kayıtlı kaynak geçersiz; eklentiyi kaldırıp yeniden kur.');
      expect(gitCalls).toEqual([]);
    });
  });

  describe('a quoting-only difference is not a change', () => {
    it('the description line is not shown as changed when only the front matter moved', async () => {
      const plugin = await install();
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', 'Selam ver.', 'allowed-tools: Bash\n');
      const out = await service.checkUpdate(plugin.id, LOCAL);
      const lines = out.changed[0].diff;
      expect(lines.some((l) => l.op !== ' ' && l.text.startsWith('description'))).toBe(false);
      expect(lines.some((l) => l.op === '+' && l.text.includes('allowed-tools'))).toBe(true);
    });
  });
});
