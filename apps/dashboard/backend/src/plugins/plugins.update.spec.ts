import { BadRequestException, ConflictException, NotFoundException } from '@nestjs/common';
import { chmod, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from 'node:fs/promises';
import { existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { AgentsService } from '../agents/agents.service';
import { createDb, type DrizzleDb } from '../db/client';
import { agents, agentSkills, plugins, skills } from '../db/schema';
import { EventsService } from '../events/events.service';
import { SkillSecretsService } from '../skills/skill-secrets.service';
import { SkillsService } from '../skills/skills.service';
import type { GitRunner } from './plugin-source';
import { PluginsService } from './plugins.service';
import { eq } from 'drizzle-orm';

const LOCAL = { fromThisComputer: true };
const LIVE_SECRET = 'sk-livesecretvalue1234567890';
const sha = (c: string) => c.repeat(40);

interface Remote {
  sha: string;
  version: string;
  skills: Record<string, string>;
  commands: Record<string, string>;
  servers: Record<string, unknown> | null;
  extra: Record<string, string>;
}

const skillText = (name: string, body: string, front = '') =>
  `---\nname: ${name}\ndescription: ${name} skill\n${front}---\n\n# ${name}\n\n${body}\n`;

async function put(root: string, path: string, content: string) {
  await mkdir(dirname(join(root, path)), { recursive: true });
  await writeFile(join(root, path), content);
}

describe('plugin update (H8.2-3)', () => {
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
  let gate: Promise<void> | null;
  let processSpies: jest.SpyInstance[];

  const write = async (dir: string) => {
    await put(dir, '.claude-plugin/plugin.json', JSON.stringify({ name: 'demo', description: 'Deneme', version: remote.version }));
    for (const [name, text] of Object.entries(remote.skills)) await put(dir, `skills/${name}/SKILL.md`, text);
    for (const [name, text] of Object.entries(remote.commands)) await put(dir, `commands/${name}.md`, text);
    if (remote.servers) await put(dir, '.mcp.json', JSON.stringify({ mcpServers: remote.servers }));
    for (const [path, text] of Object.entries(remote.extra)) await put(dir, path, text);
  };

  const git: GitRunner = async (args, options) => {
    gitCalls.push(args);
    if (gate && args.includes('clone')) await gate;
    if (args.includes('clone')) await write(args[args.length - 1]);
    if (args.includes('checkout')) await write(options.cwd);
    return args.includes('rev-parse') ? `${remote.sha}\n` : '';
  };

  beforeEach(async () => {
    db = createDb(':memory:');
    temp = await mkdtemp(join(tmpdir(), 'amadeus-plugin-update-'));
    dataDir = join(temp, 'data');
    secretsDir = join(temp, 'secrets');
    previousSecrets = process.env.AMADEUS_SECRETS_DIR;
    process.env.AMADEUS_SECRETS_DIR = secretsDir;
    gitCalls = [];
    gate = null;
    remote = {
      sha: sha('a'),
      version: '1.0.0',
      skills: { greet: skillText('greet', 'Selam ver.'), other: skillText('other', 'Başka iş.') },
      commands: { summarize: 'Değişiklikleri özetle.\n' },
      servers: null,
      extra: {},
    };
    const events = new EventsService(db);
    skillsService = new SkillsService(db, new SkillSecretsService(), new AgentsService(db, events), events);
    service = new PluginsService(db, skillsService, { dir: dataDir, git, now: () => Date.parse('2026-12-22T10:00:00Z') });
    fetchMock = jest.fn().mockResolvedValue({ ok: true, status: 200 });
    global.fetch = fetchMock as unknown as typeof fetch;
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const cp = require('node:child_process') as typeof import('node:child_process');
    processSpies = (['spawn', 'exec', 'execFile', 'fork', 'spawnSync', 'execSync', 'execFileSync'] as const).map((name) =>
      jest.spyOn(cp, name).mockImplementation((() => {
        throw new Error(`process started: ${name}`);
      }) as never),
    );
  });

  afterEach(async () => {
    jest.restoreAllMocks();
    for (const row of db.select().from(plugins).all()) await service.remove(row.id).catch(() => {});
    process.env.AMADEUS_SECRETS_DIR = previousSecrets;
    await rm(temp, { recursive: true, force: true });
  });

  async function install(source = 'https://example.com/acme/demo.git') {
    const found = await service.inspect(source, LOCAL);
    return (await service.install(found.inspection_id)).plugin;
  }
  const snapshot = () => JSON.stringify([db.select().from(plugins).all(), db.select().from(skills).all()]);
  const rowByName = (name: string) => db.select().from(skills).all().find((r) => r.name === name)!;
  const homeOf = async (id: string) => (await readdir(join(dataDir, id))).sort();
  const methods = (name: string) => fetchMock.mock.calls.filter(([, init]) => init.method === name).map(([url]) => String(url));

  async function addAgent(id = 'hera', name = 'Hera') {
    db.insert(agents).values({ id, name, persona: 'p', task: 't', brand: 'claude', created_at: new Date(), updated_at: new Date() } as never).run();
    return id;
  }

  describe('check', () => {
    it('says "guncel" and changes nothing, even at a new commit with the same content', async () => {
      const plugin = await install();
      const before = snapshot();
      remote.sha = sha('b');
      fetchMock.mockClear();
      const out = await service.checkUpdate(plugin.id, LOCAL);
      expect(out.status).toBe('guncel');
      expect(out.update_id).toBeUndefined();
      expect(snapshot()).toBe(before);
      expect(fetchMock).not.toHaveBeenCalled();
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
      expect(await readdir(join(dataDir, 'staging'))).toEqual([]);
    });

    it('a plugin installed at a full sha is "sabit" and git is not called', async () => {
      const plugin = await install(`https://example.com/acme/demo.git#${sha('a')}`);
      expect(db.select().from(plugins).get()!.source_ref).toBe(sha('a'));
      const calls = gitCalls.length;
      const out = await service.checkUpdate(plugin.id, LOCAL);
      expect(out.status).toBe('sabit');
      expect(out.message).toContain('kaldırıp yeni sürümü kur');
      expect(gitCalls.length).toBe(calls);
    });

    it('asks git for the branch given at install, and for the default branch when the row has none', async () => {
      const plugin = await install('https://example.com/acme/demo.git#release');
      expect(db.select().from(plugins).get()!.source_ref).toBe('release');
      gitCalls = [];
      remote.version = '1.1.0';
      remote.skills.greet = skillText('greet', 'Yeni.');
      await service.checkUpdate(plugin.id, LOCAL);
      const fetched = gitCalls.find((args) => args.includes('fetch'))!;
      expect(fetched.at(-1)).toBe('release');

      db.update(plugins).set({ source_ref: null }).where(eq(plugins.id, plugin.id)).run();
      gitCalls = [];
      await service.checkUpdate(plugin.id, LOCAL);
      expect(gitCalls.some((args) => args.includes('clone'))).toBe(true);
      expect(gitCalls.some((args) => args.includes('fetch'))).toBe(false);
    });

    it('a folder source is read again only from the app on this computer', async () => {
      const folder = join(temp, 'folder');
      remote.sha = '';
      await write(folder);
      const plugin = await install(folder);
      await expect(service.checkUpdate(plugin.id, { fromThisComputer: false })).rejects.toBeInstanceOf(BadRequestException);
      expect((await service.checkUpdate(plugin.id, LOCAL)).status).toBe('guncel');
      remote.skills.greet = skillText('greet', 'Başka.');
      await write(folder);
      const out = await service.checkUpdate(plugin.id, LOCAL);
      expect(out.status).toBe('degisti');
      expect(out.changed.map((c) => c.name)).toEqual(['greet']);
    });

    it('shows changed, new and removed skills and commands with line diffs, marks local edits, lists bots', async () => {
      const plugin = await install();
      const bot = await addAgent();
      await skillsService.assign(bot, rowByName('other').id);
      // Toggling rewraps the saved text; that is not a local edit.
      await service.setActive(plugin.id, false);
      await service.setActive(plugin.id, true);
      await skillsService.update(rowByName('summarize').id, { content: 'Elle yazdığım komut.' });

      remote.sha = sha('b');
      remote.version = '1.1.0';
      remote.skills = {
        greet: skillText('greet', `Selam ver.\nİkinci satır.\nAPI_KEY=${LIVE_SECRET}`, 'allowed-tools: Bash\n'),
        fresh: skillText('fresh', 'Yeni skill.'),
      };
      remote.commands = { summarize: 'Değişiklikleri özetle ve sırala.\n', newcmd: 'Yeni komut.\n' };
      remote.servers = { srv: { command: 'npx', args: ['-y', 'x@1.0.0'] } };
      remote.extra = { 'hooks/hooks.json': JSON.stringify({ hooks: { Stop: [{ hooks: [{ type: 'command', command: 'echo hi' }] }] } }) };

      const before = snapshot();
      fetchMock.mockClear();
      const out = await service.checkUpdate(plugin.id, LOCAL);
      expect(out).toMatchObject({
        status: 'degisti',
        from: { commit: 'aaaaaaa', version: '1.0.0' },
        to: { commit: 'bbbbbbb', version: '1.1.0' },
        trust_from: 'talimat',
        trust_to: 'desteklenmeyen',
      });
      expect(out.update_id).toEqual(expect.any(String));
      const greet = out.changed.find((c) => c.name === 'greet')!;
      expect(greet).toMatchObject({ kind: 'skill', edited_locally: false, truncated: false });
      expect(greet.diff.filter((l) => l.op === '+').map((l) => l.text)).toEqual(
        expect.arrayContaining(['# allowed-tools: Bash', 'İkinci satır.']),
      );
      expect(greet.diff.some((l) => l.op === ' ')).toBe(true);
      const summarize = out.changed.find((c) => c.name === 'summarize')!;
      expect(summarize).toMatchObject({ kind: 'command', edited_locally: true });
      expect(summarize.diff).toEqual(expect.arrayContaining([{ op: '-', text: 'Değişiklikleri özetle.' }, { op: '+', text: 'Değişiklikleri özetle ve sırala.' }]));
      expect(out.added.map((a) => [a.kind, a.name])).toEqual([['skill', 'fresh'], ['command', 'newcmd']]);
      expect(out.removed).toEqual([{ kind: 'skill', name: 'other', assigned_to: ['Hera'] }]);
      expect(out.connections).toEqual([
        { server: 'srv', change: 'yeni', new: expect.objectContaining({ command_line: 'npx -y x@1.0.0' }), has_connection: false },
      ]);
      expect(out.skipped_changes.map((s) => [s.change, s.kind])).toEqual([['yeni', 'hook']]);
      expect(out.warnings.length).toBeGreaterThan(0);
      expect(JSON.stringify(out)).not.toContain(LIVE_SECRET);

      // A check writes nothing: no record, no file, no gateway call.
      expect(snapshot()).toBe(before);
      expect(fetchMock).not.toHaveBeenCalled();
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
      for (const spy of processSpies) expect(spy).not.toHaveBeenCalled();
    });

    it('cuts a long diff to 80 lines and says how many are left; a file over 2000 lines is not compared', async () => {
      remote.skills.greet = skillText('greet', Array.from({ length: 300 }, (_, i) => `satır ${i}`).join('\n'));
      const plugin = await install();
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', Array.from({ length: 300 }, (_, i) => `yeni ${i}`).join('\n'));
      const out = await service.checkUpdate(plugin.id, LOCAL);
      const greet = out.changed[0];
      expect(greet.diff).toHaveLength(80);
      expect(greet.truncated).toBe(true);
      expect(greet.more_lines).toBeGreaterThan(0);

      remote.sha = sha('c');
      remote.skills.greet = skillText('greet', Array.from({ length: 2100 }, (_, i) => `uzun ${i}`).join('\n'));
      const big = (await service.checkUpdate(plugin.id, LOCAL)).changed[0];
      expect(big.diff).toEqual([]);
      expect(big.note).toMatch(/^Fark gösterilemiyor, \d+ → 21\d\d satır$/);
    });

    it('a check takes the one inspection slot and its staged copy counts toward the five', async () => {
      const plugin = await install();
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', 'Değişti.');
      let release!: () => void;
      gate = new Promise<void>((resolve) => (release = resolve));
      const running = service.inspect('https://example.com/acme/other.git');
      await expect(service.checkUpdate(plugin.id, LOCAL)).rejects.toBeInstanceOf(ConflictException);
      release();
      await running;
      gate = null;
      const out = await service.checkUpdate(plugin.id, LOCAL);
      // Four more inspections push the oldest (the staged update) out of the five.
      for (let i = 0; i < 5; i++) await service.inspect('https://example.com/acme/other.git');
      await expect(service.update(plugin.id, out.update_id)).rejects.toBeInstanceOf(NotFoundException);
    });
  });

  describe('apply', () => {
    async function prepared() {
      const plugin = await install();
      const bot = await addAgent();
      for (const name of ['greet', 'other', 'summarize']) await skillsService.assign(bot, rowByName(name).id);
      remote.sha = sha('b');
      remote.version = '1.1.0';
      remote.skills = {
        greet: skillText('greet', 'Selam ver, yeni.', 'allowed-tools: Bash\n'),
        fresh: skillText('fresh', 'Yeni skill.'),
      };
      remote.commands = { summarize: 'Yeni özet.\n' };
      return { plugin, bot };
    }

    it('updates in place: ids, assignments and active stay; new text is defused; new is unassigned; removed is gone', async () => {
      const { plugin, bot } = await prepared();
      const greetBefore = rowByName('greet');
      const summarizeBefore = rowByName('summarize');
      const otherId = rowByName('other').id;
      await skillsService.update(summarizeBefore.id, { active: false });
      const out = await service.checkUpdate(plugin.id, LOCAL);
      fetchMock.mockClear();

      const result = await service.update(plugin.id, out.update_id);
      expect(result).toMatchObject({ skills_updated: 2, skills_added: 1, skills_removed: 1, unsynced: 0, cleanup_failed: 0 });
      expect(result.plugin).toMatchObject({ commit: 'bbbbbbb', version: '1.1.0', active: true });

      const greet = rowByName('greet');
      expect(greet.id).toBe(greetBefore.id);
      expect(greet.content).toContain('# allowed-tools: Bash');
      expect(greet.content).toContain('Selam ver, yeni.');
      expect(greet.source_path).toBe('skills/greet/SKILL.md');
      const summarize = rowByName('summarize');
      expect(summarize.id).toBe(summarizeBefore.id);
      expect(summarize.content).toBe('Yeni özet.\n');
      expect(summarize.active).toBe(false); // switched off one by one: stays off
      expect(rowByName('fresh').active).toBe(true);
      expect(db.select().from(skills).all().find((r) => r.id === otherId)).toBeUndefined();

      const links = db.select().from(agentSkills).where(eq(agentSkills.agent_id, bot)).all().map((l) => l.skill_id).sort();
      expect(links).toEqual([greet.id, summarize.id].sort());

      const row = db.select().from(plugins).get()!;
      expect(row).toMatchObject({ commit_sha: sha('b'), version: '1.1.0' });
      expect(JSON.parse(row.inventory).install.map((i: { name: string }) => i.name)).toEqual(['fresh', 'greet', 'summarize']);
      expect(await homeOf(plugin.id)).toEqual([sha('b')]);
      expect(methods('PUT')).toHaveLength(2);
      expect(methods('POST')).toHaveLength(1);
      // The existing removal path announces the delete twice; only "other" goes.
      expect([...new Set(methods('DELETE'))]).toEqual([expect.stringContaining(`/${otherId}`)]);
      expect((await service.checkUpdate(plugin.id, LOCAL)).status).toBe('guncel');
      for (const spy of processSpies) expect(spy).not.toHaveBeenCalled();
    });

    it('a plugin that is off stays off and adds its new skills off', async () => {
      const { plugin } = await prepared();
      await service.setActive(plugin.id, false);
      const out = await service.checkUpdate(plugin.id, LOCAL);
      await service.update(plugin.id, out.update_id);
      expect(rowByName('fresh').active).toBe(false);
      expect(rowByName('greet').active).toBe(false);
      expect(db.select().from(plugins).get()!.active).toBe(false);
    });

    it('refuses an unknown id, another plugin\'s id, a changed copy, and a second use', async () => {
      const { plugin } = await prepared();
      await expect(service.update(plugin.id, 'i-nope')).rejects.toBeInstanceOf(NotFoundException);
      await expect(service.update(plugin.id, undefined)).rejects.toBeInstanceOf(NotFoundException);

      const out = await service.checkUpdate(plugin.id, LOCAL);
      await expect(service.update('other-abc123', out.update_id)).rejects.toBeInstanceOf(NotFoundException);
      await expect(service.install(out.update_id)).rejects.toBeInstanceOf(NotFoundException);

      // The staged copy was altered after the check.
      const tree = join(dataDir, 'staging', out.update_id!, 'tree');
      await chmod(join(tree, 'skills/greet/SKILL.md'), 0o600);
      await writeFile(join(tree, 'skills/greet/SKILL.md'), skillText('greet', 'Sonradan değiştirildi.'));
      const before = snapshot();
      await expect(service.update(plugin.id, out.update_id)).rejects.toThrow('Paket denetimden sonra değişmiş');
      expect(snapshot()).toBe(before);
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
      await expect(service.update(plugin.id, out.update_id)).rejects.toBeInstanceOf(NotFoundException);
    });

    it('two updates at once: one goes through, the other is refused', async () => {
      const { plugin } = await prepared();
      const out = await service.checkUpdate(plugin.id, LOCAL);
      const settled = await Promise.allSettled([service.update(plugin.id, out.update_id), service.update(plugin.id, out.update_id)]);
      expect(settled.map((s) => s.status).sort()).toEqual(['fulfilled', 'rejected']);
      expect(db.select().from(plugins).get()!.commit_sha).toBe(sha('b'));
    });

    it('a check made before another update went through is refused', async () => {
      const { plugin } = await prepared();
      const first = await service.checkUpdate(plugin.id, LOCAL);
      // A different state of the plugin since the check.
      db.update(plugins).set({ content_digest: 'f'.repeat(64) }).where(eq(plugins.id, plugin.id)).run();
      await expect(service.update(plugin.id, first.update_id)).rejects.toThrow('denetimden sonra değişti');
    });

    it('a database failure leaves the old version and removes the new folder', async () => {
      const { plugin } = await prepared();
      const out = await service.checkUpdate(plugin.id, LOCAL);
      const before = snapshot();
      jest.spyOn(db, 'transaction').mockImplementation(() => {
        throw new Error('disk full');
      });
      await expect(service.update(plugin.id, out.update_id)).rejects.toThrow('disk full');
      expect(snapshot()).toBe(before);
      expect(await homeOf(plugin.id)).toEqual([sha('a')]);
    });
  });

  describe('connections', () => {
    const STDIO = (version: string, env: Record<string, string> = { API_KEY: '${API_KEY}' }) => ({
      command: 'npx',
      args: ['-y', `@x/y@${version}`],
      env,
    });
    async function withConnections() {
      remote.servers = {
        same: STDIO('1.0.0'),
        moved: STDIO('1.0.0', { API_KEY: '${API_KEY}', REGION: 'eu' }),
        gone: STDIO('1.0.0'),
        broken: STDIO('1.0.0'),
      };
      const plugin = await install();
      for (const server of ['same', 'moved', 'gone', 'broken']) {
        await service.addConnection(plugin.id, { server, values: { API_KEY: `key-${server}` } }, LOCAL);
      }
      return plugin;
    }
    const connRow = (server: string) => db.select().from(skills).all().find((r) => r.source_path === `mcp:${server}`);

    async function updateConnections() {
      const plugin = await withConnections();
      remote.sha = sha('b');
      remote.servers = {
        same: STDIO('1.0.0'),
        moved: { command: 'npx', args: ['-y', '@x/y@2.0.0'], env: { API_KEY: '${API_KEY}', NEW_TOKEN: '${NEW_TOKEN}' } },
        broken: { command: 'bash', args: ['-c', 'echo hi'] },
        added: STDIO('1.0.0'),
      };
      const out = await service.checkUpdate(plugin.id, LOCAL);
      return { plugin, out };
    }

    it('lists what changes per server, with the old and new line, and no secret', async () => {
      const { out } = await updateConnections();
      expect(out.connections.map((c) => [c.server, c.change, c.has_connection])).toEqual([
        ['moved', 'degisti', true],
        ['broken', 'degisti', true],
        ['added', 'yeni', false],
        ['gone', 'kaldirildi', true],
      ]);
      const moved = out.connections[0];
      expect(moved.old).toMatchObject({ command_line: 'npx -y @x/y@1.0.0', env_names: ['API_KEY', 'REGION'] });
      expect(moved.new).toMatchObject({ command_line: 'npx -y @x/y@2.0.0', env_names: ['API_KEY', 'NEW_TOKEN'] });
      expect(out.connections[1].new).toMatchObject({ supported: false });
      expect(JSON.stringify(out)).not.toContain('key-same');
    });

    it('an update never moves a connection to a new definition by itself', async () => {
      const { plugin, out } = await updateConnections();
      const oldMoved = connRow('moved')!;
      const goneId = connRow('gone')!.id;
      expect(await readFile(join(secretsDir, `skill-${goneId}-API_KEY.txt`), 'utf8')).toBe('key-gone');
      const result = await service.update(plugin.id, out.update_id);
      expect(result).toMatchObject({ connections_removed: 1, connections_reapproval: 2 });

      const same = connRow('same')!;
      expect(same).toMatchObject({ active: true, needs_reapproval: false });
      const moved = connRow('moved')!;
      expect(moved).toMatchObject({ active: false, needs_reapproval: true, id: oldMoved.id });
      expect(JSON.parse(moved.connection!).args).toEqual(['-y', '@x/y@1.0.0']);
      expect(connRow('broken')).toMatchObject({ active: false, needs_reapproval: true });
      expect(connRow('gone')).toBeUndefined();
      expect(existsSync(join(secretsDir, `skill-${goneId}-API_KEY.txt`))).toBe(false);
      expect(connRow('added')).toBeUndefined();
      expect(db.select().from(skills).all().filter((r) => r.type === 'mcp')).toHaveLength(3);

      const list = await service.connections(plugin.id);
      expect(list.map((c) => [c.server, c.status])).toEqual([
        ['same', 'eklendi'],
        ['moved', 'yeniden_onay'],
        ['broken', 'yeniden_onay'],
        ['added', 'eklenmedi'],
      ]);
      for (const spy of processSpies) expect(spy).not.toHaveBeenCalled();
    });

    it('only the re-approval turns a switched off connection back on', async () => {
      const { plugin, out } = await updateConnections();
      await service.update(plugin.id, out.update_id);
      const moved = connRow('moved')!;
      await service.setActive(plugin.id, false);
      await service.setActive(plugin.id, true);
      expect(connRow('moved')!.active).toBe(false);
      await expect(skillsService.update(moved.id, { active: true })).rejects.toThrow('yeniden onay');
      expect(connRow('moved')!.active).toBe(false);
      // Turning it off, or editing around it, is still fine.
      await skillsService.update(moved.id, { description: 'başka açıklama' });
    });

    it('re-approval installs the new definition, keeps the secret of the same name, asks for the new name', async () => {
      const { plugin, out } = await updateConnections();
      await service.update(plugin.id, out.update_id);
      const moved = connRow('moved')!;
      fetchMock.mockClear();
      await expect(service.reapprove(plugin.id, 'moved', { values: {} }, { fromThisComputer: false })).rejects.toThrow('bu bilgisayardaki');
      await service.reapprove(plugin.id, 'moved', { values: { NEW_TOKEN: 'brand-new-value' } }, LOCAL);
      const done = connRow('moved')!;
      expect(done).toMatchObject({ id: moved.id, active: true, needs_reapproval: false });
      expect(JSON.parse(done.connection!)).toEqual({
        transport: 'stdio',
        command: 'npx',
        args: ['-y', '@x/y@2.0.0'],
        env: { API_KEY: '$SECRET:API_KEY', NEW_TOKEN: '$SECRET:NEW_TOKEN' },
      });
      expect(await readFile(join(secretsDir, `skill-${moved.id}-API_KEY.txt`), 'utf8')).toBe('key-moved');
      expect(await readFile(join(secretsDir, `skill-${moved.id}-NEW_TOKEN.txt`), 'utf8')).toBe('brand-new-value');
      expect(existsSync(join(secretsDir, `skill-${moved.id}-REGION.txt`))).toBe(false);
      expect(methods('PUT')).toHaveLength(1);
      expect((await service.connections(plugin.id))[1].status).toBe('eklendi');
      // Nothing is waiting any more.
      await expect(service.reapprove(plugin.id, 'moved', { values: {} }, LOCAL)).rejects.toThrow('yeniden onay beklemiyor');
      for (const spy of processSpies) expect(spy).not.toHaveBeenCalled();
    });

    it('a new definition that is not supported cannot be approved; it can be removed', async () => {
      const { plugin, out } = await updateConnections();
      await service.update(plugin.id, out.update_id);
      await expect(service.reapprove(plugin.id, 'broken', { values: {} }, LOCAL)).rejects.toThrow('Bu sunucu eklenemez');
      expect(connRow('broken')).toMatchObject({ active: false, needs_reapproval: true });
      expect(await service.removeConnection(plugin.id, 'broken')).toEqual({ status: 'deleted' });
      expect(connRow('broken')).toBeUndefined();
      await expect(service.removeConnection(plugin.id, 'broken')).rejects.toBeInstanceOf(NotFoundException);
    });

    it('a connection the update does not touch keeps its secrets and assignments', async () => {
      const plugin = await withConnections();
      const bot = await addAgent();
      await skillsService.assign(bot, connRow('same')!.id);
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', 'Başka.');
      const out = await service.checkUpdate(plugin.id, LOCAL);
      expect(out.connections).toEqual([]);
      await service.update(plugin.id, out.update_id);
      expect(connRow('same')).toMatchObject({ active: true, needs_reapproval: false });
      expect(db.select().from(agentSkills).all().map((l) => l.skill_id)).toContain(connRow('same')!.id);
    });
  });

  describe('files and start-up', () => {
    it('start-up keeps the folder of an updated plugin and drops stale versions on either side of the switch', async () => {
      const plugin = await install();
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', 'Değişti.');
      const out = await service.checkUpdate(plugin.id, LOCAL);
      await service.update(plugin.id, out.update_id);

      await service.onModuleInit();
      expect(await homeOf(plugin.id)).toEqual([sha('b')]);
      expect((await service.connections(plugin.id)).length).toBe(0);

      // Died after the switch, before the old folder went: it is the old one that goes.
      await mkdir(join(dataDir, plugin.id, sha('a')));
      // Died before the switch: the new folder is the stray one.
      await mkdir(join(dataDir, plugin.id, sha('c')));
      await service.onModuleInit();
      expect(await homeOf(plugin.id)).toEqual([sha('b')]);
      expect((await service.checkUpdate(plugin.id, LOCAL)).status).toBe('guncel');
    });

    it('a crash after the switch but before the removals is finished by the next check, not at start-up', async () => {
      const plugin = await install();
      remote.sha = sha('b');
      remote.skills = { greet: skillText('greet', 'Değişti.') };
      remote.commands = {};
      const out = await service.checkUpdate(plugin.id, LOCAL);
      jest.spyOn(skillsService, 'removeWithCleanup').mockRejectedValueOnce(new Error('process died'));
      await expect(service.update(plugin.id, out.update_id)).rejects.toThrow('process died');
      // Records already say "new version"; the removed skills are still there.
      expect(db.select().from(plugins).get()!.commit_sha).toBe(sha('b'));
      expect(db.select().from(skills).all().map((r) => r.name).sort()).toEqual(['greet', 'other', 'summarize']);

      jest.restoreAllMocks();
      // Start-up removes nothing.
      await service.onModuleInit();
      expect(db.select().from(skills).all().map((r) => r.name).sort()).toEqual(['greet', 'other', 'summarize']);
      // The next check lists them as to be removed; updating completes it.
      const again = await service.checkUpdate(plugin.id, LOCAL);
      expect(again.status).toBe('degisti');
      expect(again.removed.map((r) => r.name).sort()).toEqual(['other', 'summarize']);
      await service.update(plugin.id, again.update_id);
      expect(db.select().from(skills).all().map((r) => r.name)).toEqual(['greet']);
      expect(await homeOf(plugin.id)).toEqual([sha('b')]);
      expect((await service.checkUpdate(plugin.id, LOCAL)).status).toBe('guncel');
    });

    it('rows installed before this version are matched to their files at start-up', async () => {
      const plugin = await install();
      db.update(skills).set({ source_path: null }).where(eq(skills.plugin_id, plugin.id)).run();
      await service.onModuleInit();
      expect(db.select().from(skills).all().map((r) => [r.name, r.source_path])).toEqual([
        ['greet', 'skills/greet/SKILL.md'],
        ['other', 'skills/other/SKILL.md'],
        ['summarize', 'commands/summarize.md'],
      ]);
    });

    it('matches by name when the user deleted one; refuses when it cannot tell', async () => {
      const plugin = await install();
      db.update(skills).set({ source_path: null }).where(eq(skills.plugin_id, plugin.id)).run();
      await skillsService.remove(rowByName('other').id);
      remote.sha = sha('b');
      remote.skills.greet = skillText('greet', 'Değişti.');
      const out = await service.checkUpdate(plugin.id, LOCAL);
      expect(out.changed.map((c) => c.name)).toEqual(['greet']);
      expect(out.removed).toEqual([]);

      db.update(skills).set({ source_path: null }).where(eq(skills.plugin_id, plugin.id)).run();
      db.update(skills).set({ name: 'benim adım' }).where(eq(skills.name, 'greet')).run();
      await expect(service.checkUpdate(plugin.id, LOCAL)).rejects.toThrow('eski biçimde kurulmuş');
    });

    it('install records the package path of every skill and the ref', async () => {
      const plugin = await install('https://example.com/acme/demo.git#main');
      expect(db.select().from(skills).all().map((r) => r.source_path)).toEqual([
        'skills/greet/SKILL.md',
        'skills/other/SKILL.md',
        'commands/summarize.md',
      ]);
      expect(db.select().from(plugins).where(eq(plugins.id, plugin.id)).get()!.source_ref).toBe('main');
    });
  });
});
