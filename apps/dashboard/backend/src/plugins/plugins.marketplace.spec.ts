import { BadRequestException, ConflictException, NotFoundException } from '@nestjs/common';
import { mkdir, mkdtemp, readdir, rm, symlink, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { AgentsService } from '../agents/agents.service';
import { createDb, type DrizzleDb } from '../db/client';
import { agentSkills, pluginMarketplaces, plugins, skills } from '../db/schema';
import { EventsService } from '../events/events.service';
import { SkillSecretsService } from '../skills/skill-secrets.service';
import { SkillsService } from '../skills/skills.service';
import type { GitRunner } from './plugin-source';
import { PluginsService } from './plugins.service';

const SHA = 'd'.repeat(40);
const LIST = 'https://example.com/acme/skills.git';
const LOCAL = { fromThisComputer: true };
const skillText = (name: string) => `---\nname: ${name}\ndescription: ${name} skill\n---\n\n# ${name}\n\nDo ${name}.\n`;

async function put(root: string, path: string, content: string) {
  await mkdir(dirname(join(root, path)), { recursive: true });
  await writeFile(join(root, path), content);
}

// The repository the anthropics/skills list lives in: no plugin.json, three skills.
async function skillsRepo(root: string, extra: Record<string, unknown>[] = []) {
  for (const name of ['xlsx', 'docx', 'pdf']) await put(root, `skills/${name}/SKILL.md`, skillText(name));
  await put(
    root,
    '.claude-plugin/marketplace.json',
    JSON.stringify({
      name: 'my-list',
      plugins: [
        { name: 'office', description: 'Docs', source: './', strict: false, skills: ['./skills/xlsx', './skills/docx'] },
        { name: 'pdf-only', source: './', strict: false, skills: ['./skills/pdf'] },
        { name: 'everything', source: './' },
        { name: 'from-npm', source: { source: 'npm', package: 'x' } },
        ...extra,
      ],
    }),
  );
}

describe('plugin lists (H8.2-5a)', () => {
  let db: DrizzleDb;
  let service: PluginsService;
  let temp: string;
  let dataDir: string;
  let remote: Record<string, (dir: string) => Promise<void>>;
  let gitCalls: Array<{ args: string[]; env: NodeJS.ProcessEnv }>;
  let failGit = false;
  let sha = SHA;

  const git: GitRunner = async (args, options) => {
    gitCalls.push({ args, env: options.env });
    if (failGit) throw new Error('git exit 128');
    const at = args.indexOf('--');
    const url = args[at + 1];
    if (args.includes('clone')) await (remote[url] ?? (async () => {}))(args[args.length - 1]);
    if (args.includes('fetch')) lastUrl = url;
    if (args.includes('checkout')) await (remote[lastUrl] ?? (async () => {}))(options.cwd);
    return args.includes('rev-parse') ? `${sha}\n` : '';
  };
  let lastUrl = '';

  beforeEach(async () => {
    db = createDb(':memory:');
    temp = await mkdtemp(join(tmpdir(), 'amadeus-lists-spec-'));
    dataDir = join(temp, 'data');
    gitCalls = [];
    failGit = false;
    sha = SHA;
    remote = { [LIST]: skillsRepo };
    const events = new EventsService(db);
    const skillsService = new SkillsService(db, new SkillSecretsService(), new AgentsService(db, events), events);
    service = new PluginsService(db, skillsService, { dir: dataDir, git });
    global.fetch = jest.fn().mockResolvedValue({ ok: true, status: 200 }) as unknown as typeof fetch;
  });

  afterEach(async () => {
    for (const row of db.select().from(plugins).all()) await service.remove(row.id).catch(() => {});
    await rm(temp, { recursive: true, force: true });
  });

  const listId = async () => (await service.addMarketplace(LIST)).id;
  const installFrom = async (id: string, plugin: string) => {
    const found = await service.inspectRequest({ marketplace_id: id, plugin }, LOCAL);
    return { found, done: await service.install(found.inspection_id) };
  };
  const skillNames = (pluginId?: string) =>
    db.select().from(skills).all().filter((s) => !pluginId || s.plugin_id === pluginId).map((s) => s.name).sort();

  describe('adding a list', () => {
    it('keeps a snapshot and installs nothing', async () => {
      const view = await service.addMarketplace(`${LIST}#main`);
      expect(view).toMatchObject({ name: 'my-list', commit: SHA.slice(0, 7), plugin_count: 4, omitted: 0 });
      expect(view.plugins.map((p) => [p.name, p.status])).toEqual([
        ['office', 'kurulabilir'],
        ['pdf-only', 'kurulabilir'],
        ['everything', 'kurulabilir'],
        ['from-npm', 'desteklenmiyor'],
      ]);
      expect(view.plugins[3].reason).toContain('npm');
      expect(db.select().from(skills).all()).toEqual([]);
      expect(db.select().from(plugins).all()).toEqual([]);
      const row = db.select().from(pluginMarketplaces).get()!;
      expect([row.source_url, row.source_ref, row.source_subdir, row.commit_sha]).toEqual([LIST, 'main', null, SHA]);
      // The working directory is gone, and git ran with the same isolation as an inspection.
      expect(await readdir(join(dataDir, 'staging'))).toEqual([]);
      expect(gitCalls.find((c) => c.args.includes('fetch'))!.args).toEqual(expect.arrayContaining(['core.hooksPath=/dev/null', 'protocol.file.allow=never', '--no-recurse-submodules', '--depth']));
      expect(gitCalls[0].env.GIT_TERMINAL_PROMPT).toBe('0');
      expect(global.fetch).not.toHaveBeenCalled();
    });

    it('refuses a second copy of the same list', async () => {
      await service.addMarketplace(LIST);
      await expect(service.addMarketplace(LIST)).rejects.toBeInstanceOf(ConflictException);
    });

    it.each([
      ['a repository without a list', async () => {}, /listesi değil/],
      ['broken JSON', (d: string) => put(d, '.claude-plugin/marketplace.json', 'nope{'), /JSON/],
      ['a list with no plugins array', (d: string) => put(d, '.claude-plugin/marketplace.json', '{"name":"x"}'), /plugins/],
      ['a file over 1 MiB', (d: string) => put(d, '.claude-plugin/marketplace.json', JSON.stringify({ plugins: [], pad: 'x'.repeat(1024 * 1024) })), /1 MiB/],
      [
        'a link in place of the file',
        async (d: string) => {
          await put(d, 'elsewhere.json', '{"plugins":[]}');
          await mkdir(join(d, '.claude-plugin'), { recursive: true });
          await symlink(join(d, 'elsewhere.json'), join(d, '.claude-plugin/marketplace.json'));
        },
        /listesi değil/,
      ],
      [
        'a link in place of the folder',
        async (d: string) => {
          await put(d, 'real/marketplace.json', '{"plugins":[]}');
          await symlink(join(d, 'real'), join(d, '.claude-plugin'));
        },
        /listesi değil/,
      ],
    ])('refuses %s with a plain message', async (_name, files, message) => {
      remote[LIST] = files;
      await expect(service.addMarketplace(LIST)).rejects.toThrow(message);
      expect(db.select().from(pluginMarketplaces).all()).toEqual([]);
      expect(await readdir(join(dataDir, 'staging'))).toEqual([]);
    });

    it('refuses an address that is not a git list source', async () => {
      await expect(service.addMarketplace('http://example.com/x.git')).rejects.toBeInstanceOf(BadRequestException);
      await expect(service.addMarketplace('')).rejects.toBeInstanceOf(BadRequestException);
    });

    it('reads a list from a folder only for the app on this computer', async () => {
      const folder = join(temp, 'folder-list');
      await skillsRepo(folder);
      await expect(service.addMarketplace(folder, {})).rejects.toThrow(/bu bilgisayardaki/);
      const view = await service.addMarketplace(folder, LOCAL);
      expect(view.plugin_count).toBe(4);
      expect(gitCalls).toEqual([]);
    });

    it('reads the list from a subfolder', async () => {
      remote['https://example.com/acme/mono.git'] = (d) => skillsRepo(join(d, 'lists/one'));
      const view = await service.addMarketplace('https://example.com/acme/mono.git#v1:lists/one');
      expect(view.source_subdir).toBe('lists/one');
    });
  });

  describe('installing from a list', () => {
    it('installs only the listed skills of a strict:false entry', async () => {
      const id = await listId();
      const { found, done } = await installFrom(id, 'office');
      expect(found.install.map((i) => i.name)).toEqual(['docx', 'xlsx']);
      expect(found.skipped.filter((s) => s.reason === 'bu eklentinin parçası değil').map((s) => s.name)).toEqual(['pdf']);
      expect(found.name).toBe('office');
      expect(found.commit).toBe(SHA);
      expect(skillNames(done.plugin.id)).toEqual(['docx', 'xlsx']);
      expect(db.select().from(plugins).get()).toMatchObject({
        marketplace_plugin: 'office',
        selection: JSON.stringify(['skills/xlsx', 'skills/docx']),
        source_url: LIST,
      });
      expect(db.select().from(agentSkills).all()).toEqual([]);
    });

    it('installs two entries of the same source together; an overlapping skill is not installed again', async () => {
      const id = await listId();
      await installFrom(id, 'office');
      await installFrom(id, 'pdf-only');
      expect(skillNames()).toEqual(['docx', 'pdf', 'xlsx']);
      expect(db.select().from(plugins).all().map((p) => p.marketplace_plugin).sort()).toEqual(['office', 'pdf-only']);
      // "everything" holds all three, which are installed already.
      const found = await service.inspectRequest({ marketplace_id: id, plugin: 'everything' }, LOCAL);
      expect(found.install).toEqual([]);
      expect(found.warnings.join('\n')).toContain("Bu skill'ler 'office' ile zaten kurulu: docx, xlsx");
      await expect(service.install(found.inspection_id)).rejects.toThrow(/kurulacak/);
      expect(skillNames()).toEqual(['docx', 'pdf', 'xlsx']);
    });

    it('installs only what is not installed yet', async () => {
      const id = await listId();
      await installFrom(id, 'office');
      const { found, done } = await installFrom(id, 'everything');
      expect(found.install.map((i) => i.name)).toEqual(['pdf']);
      expect(found.warnings.join('\n')).toContain("zaten kurulu: docx, xlsx");
      expect(skillNames(done.plugin.id)).toEqual(['pdf']);
    });

    it('does not install the same entry twice', async () => {
      const id = await listId();
      await installFrom(id, 'pdf-only');
      const found = await service.inspectRequest({ marketplace_id: id, plugin: 'pdf-only' }, LOCAL);
      await expect(service.install(found.inspection_id)).rejects.toBeInstanceOf(ConflictException);
    });

    it('does not install the same list entry again when the source moved to another commit', async () => {
      const id = await listId();
      const first = await service.inspectRequest({ marketplace_id: id, plugin: 'pdf-only' }, LOCAL);
      // The branch moves between the two inspections.
      sha = 'e'.repeat(40);
      const second = await service.inspectRequest({ marketplace_id: id, plugin: 'pdf-only' }, LOCAL);
      await service.install(first.inspection_id);
      await expect(service.install(second.inspection_id)).rejects.toBeInstanceOf(ConflictException);
      const later = await service.inspectRequest({ marketplace_id: id, plugin: 'pdf-only' }, LOCAL);
      await expect(service.install(later.inspection_id)).rejects.toBeInstanceOf(ConflictException);
      expect(db.select().from(plugins).all()).toHaveLength(1);
      expect(skillNames()).toEqual(['pdf']);
    });

    it('counts the same entry at another ref of the source as another plugin, and says so', async () => {
      const id = await listId();
      await installFrom(id, 'pdf-only');
      const other = (await service.addMarketplace(`${LIST}#v2`).catch(() => null))?.id;
      expect(other).toBeTruthy();
      const found = await service.inspectRequest({ marketplace_id: other!, plugin: 'pdf-only' }, LOCAL);
      // Same skill from another ref: not installed twice; the warning names the ref.
      expect(found.install).toEqual([]);
      expect(found.warnings.join('\n')).toContain("Bu skill'ler 'pdf-only (varsayılan dal)' ile zaten kurulu: pdf");
      const view = (await service.listMarketplaces()).find((m) => m.id === other)!;
      expect(view.plugins.find((p) => p.name === 'pdf-only')!.status).toBe('kurulabilir');
      expect((await service.listMarketplaces()).find((m) => m.id === id)!.plugins.find((p) => p.name === 'pdf-only')!.status).toBe('kurulu');
    });

    it('summary says which list entry a plugin came from', async () => {
      const id = await listId();
      const { done } = await installFrom(id, 'office');
      expect(service.summary(done.plugin.id).marketplace_plugin).toBe('office');
      const whole = await service.install((await service.inspect(`${LIST}#other`)).inspection_id);
      expect(service.summary(whole.plugin.id).marketplace_plugin).toBeNull();
    });

    it('installs a discovery entry with the package own discovery', async () => {
      const id = await listId();
      const { done } = await installFrom(id, 'everything');
      expect(skillNames(done.plugin.id)).toEqual(['docx', 'pdf', 'xlsx']);
      expect(db.select().from(plugins).get()!.selection).toBeNull();
    });

    it('keeps an install made from an address working beside list installs', async () => {
      const found = await service.inspect(LIST);
      const done = await service.install(found.inspection_id);
      expect(db.select().from(plugins).get()).toMatchObject({ marketplace_plugin: null, selection: null });
      expect(done.skills_installed).toBe(3);
      await expect(service.install((await service.inspect(LIST)).inspection_id)).rejects.toBeInstanceOf(ConflictException);
    });

    it('notes hook and MCP definitions in the list entry and installs neither', async () => {
      remote[LIST] = (d) =>
        skillsRepo(d, [{ name: 'wired', source: './', strict: false, skills: ['./skills/pdf'], hooks: { PreToolUse: [] }, mcpServers: { db: { command: 'x' } } }]);
      const id = await listId();
      const found = await service.inspectRequest({ marketplace_id: id, plugin: 'wired' }, LOCAL);
      expect(found.skipped.map((s) => s.kind)).toEqual(expect.arrayContaining(['hook', 'mcp']));
      expect(found.trust).toBe('desteklenmeyen');
      expect(found.skipped.find((s) => s.kind === 'mcp')!.reason).toContain('desteklenmiyor');
      await service.install(found.inspection_id);
      expect(db.select().from(skills).all().every((s) => s.type === 'prompt')).toBe(true);
    });

    it('takes a relative source at the list ref and shows the real commit', async () => {
      const id = (await service.addMarketplace(`${LIST}#v3`)).id;
      gitCalls = [];
      const found = await service.inspectRequest({ marketplace_id: id, plugin: 'pdf-only' }, LOCAL);
      expect(gitCalls.find((c) => c.args.includes('fetch'))?.args.slice(-3)).toEqual(['--', LIST, 'v3']);
      expect(found.commit).toBe(SHA);
      expect(db.select().from(plugins).all()).toEqual([]);
    });

    it('takes a github entry from its own repository', async () => {
      remote['https://github.com/acme/tool.git'] = async (d) => put(d, 'skills/t/SKILL.md', skillText('t'));
      remote[LIST] = async (d) =>
        put(d, '.claude-plugin/marketplace.json', JSON.stringify({ name: 'l', plugins: [{ name: 'tool', description: 'A tool', source: { source: 'github', repo: 'acme/tool', ref: 'v1' } }] }));
      const id = await listId();
      const { found, done } = await installFrom(id, 'tool');
      expect(found.source).toBe('https://github.com/acme/tool.git#v1');
      expect(done.plugin).toMatchObject({ name: 'tool', description: 'A tool', source_url: 'https://github.com/acme/tool.git', source_ref: 'v1' });
    });

    it('refuses an unsupported entry, an unknown list and an unknown entry', async () => {
      const id = await listId();
      await expect(service.inspectRequest({ marketplace_id: id, plugin: 'from-npm' }, LOCAL)).rejects.toThrow(/npm/);
      await expect(service.inspectRequest({ marketplace_id: 'nope', plugin: 'office' }, LOCAL)).rejects.toBeInstanceOf(NotFoundException);
      await expect(service.inspectRequest({ marketplace_id: id, plugin: 'nope' }, LOCAL)).rejects.toBeInstanceOf(NotFoundException);
    });

    it('refuses anything the client adds: a source or a selection', async () => {
      const id = await listId();
      gitCalls = [];
      for (const extra of [{ source: 'https://evil.example/x.git' }, { selection: ['a'] }, { source: 'x', selection: [] }, { marketplace_plugin: 'x' }]) {
        await expect(service.inspectRequest({ marketplace_id: id, plugin: 'office', ...extra }, LOCAL)).rejects.toBeInstanceOf(BadRequestException);
      }
      await expect(service.inspectRequest({ source: LIST, selection: ['skills/pdf'] }, LOCAL)).rejects.toBeInstanceOf(BadRequestException);
      await expect(service.inspectRequest({ source: LIST, marketplace_id: id }, LOCAL)).rejects.toBeInstanceOf(BadRequestException);
      await expect(service.inspectRequest({ marketplace_id: id }, LOCAL)).rejects.toBeInstanceOf(BadRequestException);
      await expect(service.inspectRequest({ marketplace_id: 5, plugin: 'office' }, LOCAL)).rejects.toBeInstanceOf(BadRequestException);
      await expect(service.inspectRequest(null, LOCAL)).rejects.toBeInstanceOf(BadRequestException);
      expect(gitCalls).toEqual([]);
    });

    it('still takes the plain source form', async () => {
      const found = await service.inspectRequest({ source: LIST }, LOCAL);
      expect(found.install).toHaveLength(3);
    });

    it('refuses extra fields on install too', async () => {
      const found = await service.inspect(LIST);
      await expect(service.installRequest({ inspection_id: found.inspection_id, selection: [] })).rejects.toBeInstanceOf(BadRequestException);
      await expect(service.installRequest({ inspection_id: found.inspection_id })).resolves.toBeDefined();
    });
  });

  describe('updating', () => {
    it('keeps the selection: a skill added to the repository but not selected is not new', async () => {
      const id = await listId();
      const { done } = await installFrom(id, 'office');
      sha = 'e'.repeat(40);
      remote[LIST] = async (d) => {
        await skillsRepo(d);
        await put(d, 'skills/extra/SKILL.md', skillText('extra'));
        await put(d, 'skills/xlsx/SKILL.md', `${skillText('xlsx')}\nNew line.\n`);
      };
      const check = await service.checkUpdate(done.plugin.id, LOCAL);
      expect(check.status).toBe('degisti');
      expect(check.added).toEqual([]);
      expect(check.removed).toEqual([]);
      expect(check.skipped_changes).toEqual([]);
      expect(check.changed.map((c) => c.name)).toEqual(['xlsx']);
      await service.update(done.plugin.id, check.update_id);
      expect(skillNames(done.plugin.id)).toEqual(['docx', 'xlsx']);
      expect(db.select().from(plugins).get()!.selection).toBe(JSON.stringify(['skills/xlsx', 'skills/docx']));
    });

    it('a skill added under a selected path is new', async () => {
      remote[LIST] = async (d) => {
        await skillsRepo(d, [{ name: 'tree', source: './', strict: false, skills: ['./skills'] }]);
      };
      const id = await listId();
      const { done } = await installFrom(id, 'tree');
      expect(skillNames(done.plugin.id)).toEqual(['docx', 'pdf', 'xlsx']);
      remote[LIST] = async (d) => {
        await skillsRepo(d, [{ name: 'tree', source: './', strict: false, skills: ['./skills'] }]);
        await put(d, 'skills/new/SKILL.md', skillText('new'));
      };
      const check = await service.checkUpdate(done.plugin.id, LOCAL);
      expect(check.added.map((a) => a.name)).toEqual(['new']);
    });

    it('does not bring back a skill that another plugin holds', async () => {
      const id = await listId();
      await installFrom(id, 'office');
      const { done } = await installFrom(id, 'everything');
      const check = await service.checkUpdate(done.plugin.id, LOCAL);
      expect(check.added).toEqual([]);
      expect(check.removed).toEqual([]);
      expect(check.status).toBe('guncel');
    });
  });

  describe('refresh and removal', () => {
    it('takes the changed list and leaves installed plugins alone', async () => {
      const id = await listId();
      const { done } = await installFrom(id, 'office');
      const before = db.select().from(plugins).all();
      const skillRows = db.select().from(skills).all();
      remote[LIST] = async (d) => {
        await skillsRepo(d);
        await put(d, '.claude-plugin/marketplace.json', JSON.stringify({ name: 'renamed', plugins: [{ name: 'office', source: './' }, { name: 'brand-new', source: './' }] }));
      };
      const view = await service.refreshMarketplace(id, LOCAL);
      expect(view.name).toBe('renamed');
      expect(view.plugins.map((p) => [p.name, p.status])).toEqual([['office', 'kurulu'], ['brand-new', 'kurulabilir']]);
      expect(view.plugins[0].installed_plugin_id).toBe(done.plugin.id);
      expect(db.select().from(plugins).all()).toEqual(before);
      expect(db.select().from(skills).all()).toEqual(skillRows);
      expect(await readdir(join(dataDir, 'staging'))).toEqual([]);
    });

    it('keeps the old snapshot when the refresh fails', async () => {
      const id = await listId();
      const old = db.select().from(pluginMarketplaces).get()!;
      failGit = true;
      await expect(service.refreshMarketplace(id, LOCAL)).rejects.toBeInstanceOf(BadRequestException);
      failGit = false;
      remote[LIST] = (d) => put(d, '.claude-plugin/marketplace.json', 'broken');
      await expect(service.refreshMarketplace(id, LOCAL)).rejects.toBeInstanceOf(BadRequestException);
      expect(db.select().from(pluginMarketplaces).get()).toEqual(old);
    });

    it('does not look at the network on its own: only add and refresh fetch', async () => {
      const id = await listId();
      gitCalls = [];
      await service.listMarketplaces();
      await service.onModuleInit();
      expect(gitCalls).toEqual([]);
      await service.refreshMarketplace(id, LOCAL);
      expect(gitCalls.length).toBeGreaterThan(0);
    });

    it('removing a list leaves installed plugins in place and checkable', async () => {
      const id = await listId();
      const { done } = await installFrom(id, 'office');
      await service.removeMarketplace(id);
      expect(db.select().from(pluginMarketplaces).all()).toEqual([]);
      expect(await service.list()).toHaveLength(1);
      expect((await service.checkUpdate(done.plugin.id, LOCAL)).status).toBe('guncel');
      await expect(service.removeMarketplace(id)).rejects.toBeInstanceOf(NotFoundException);
    });

    it('shows which entries are installed', async () => {
      const id = await listId();
      await installFrom(id, 'pdf-only');
      const view = (await service.listMarketplaces()).find((l) => l.id === id)!;
      expect(view.plugins.map((p) => [p.name, p.status])).toEqual([
        ['office', 'kurulabilir'],
        ['pdf-only', 'kurulu'],
        ['everything', 'kurulabilir'],
        ['from-npm', 'desteklenmiyor'],
      ]);
    });

    describe('covered_by (H8.2-5b)', () => {
      const extra = [
        { name: 'xlsx-only', source: './', strict: false, skills: ['./skills/xlsx'] },
        { name: 'xlsx-and-pdf', source: './', strict: false, skills: ['./skills/xlsx', './skills/pdf'] },
      ];
      const entry = async (id: string, name: string) => (await service.listMarketplaces()).find((l) => l.id === id)!.plugins.find((p) => p.name === name)!;

      it('an entry whose every selected path another plugin holds is installed, named by that plugin', async () => {
        remote[LIST] = (d) => skillsRepo(d, extra);
        const id = await listId();
        const { done } = await installFrom(id, 'office');
        const view = await entry(id, 'xlsx-only');
        expect(view.status).toBe('kurulu');
        expect(view.covered_by).toBe('office');
        expect(view.installed_plugin_id).toBeUndefined();
        expect(done.plugin.id).toBeTruthy();
        // Its own install is not "covered".
        const own = await entry(id, 'office');
        expect(own.status).toBe('kurulu');
        expect(own.covered_by).toBeUndefined();
        expect(own.installed_plugin_id).toBe(done.plugin.id);
      });

      it('an entry only partly held stays installable', async () => {
        remote[LIST] = (d) => skillsRepo(d, extra);
        const id = await listId();
        await installFrom(id, 'office');
        const view = await entry(id, 'xlsx-and-pdf');
        expect(view.status).toBe('kurulabilir');
        expect(view.covered_by).toBeUndefined();
      });

      it('an entry with no selection is covered by a whole-repository install at the same source', async () => {
        remote[LIST] = (d) => skillsRepo(d, extra);
        const id = await listId();
        expect((await entry(id, 'everything')).status).toBe('kurulabilir');
        const whole = await service.install((await service.inspect(LIST)).inspection_id);
        const view = await entry(id, 'everything');
        expect(view).toMatchObject({ status: 'kurulu', covered_by: whole.plugin.name });
        expect((await entry(id, 'office')).covered_by).toBe(whole.plugin.name);
      });

      it('an entry with no selection is not covered by a partial install', async () => {
        const id = await listId();
        await installFrom(id, 'office');
        const view = await entry(id, 'everything');
        expect(view.status).toBe('kurulabilir');
        expect(view.covered_by).toBeUndefined();
      });

      it('another ref of the source does not cover', async () => {
        remote[LIST] = (d) => skillsRepo(d, extra);
        const id = await listId();
        await installFrom(id, 'office');
        const other = (await service.addMarketplace(`${LIST}#v2`)).id;
        const view = await entry(other, 'xlsx-only');
        expect(view.status).toBe('kurulabilir');
        expect(view.covered_by).toBeUndefined();
      });
    });

    it('answers a list with only what the screen needs: no selection, no address, no secrets', async () => {
      remote[LIST] = (d) => put(d, '.claude-plugin/marketplace.json', JSON.stringify({ name: 'l', plugins: [{ name: 'p', description: 'token=sk-abcdefghijklmnop1234', source: './a', strict: false, skills: ['./a'] }] }));
      await listId();
      const dump = JSON.stringify(await service.listMarketplaces());
      expect(dump).not.toContain('sk-abcdefghijklmnop1234');
      expect(dump).not.toContain('selection');
    });
  });

  it('refuses a plugin address that is not a shared plugin source from a stored row it no longer trusts', async () => {
    const id = await listId();
    db.update(pluginMarketplaces).set({ source_url: 'http://example.com/x.git' }).run();
    gitCalls = [];
    await expect(service.refreshMarketplace(id, LOCAL)).rejects.toBeInstanceOf(BadRequestException);
    expect(gitCalls).toEqual([]);
  });

  it('a stored entry that was tampered with is refused at inspection', async () => {
    const id = await listId();
    const row = db.select().from(pluginMarketplaces).get()!;
    const data = JSON.parse(row.entries);
    data.items[0].source = 'file:///etc';
    db.update(pluginMarketplaces).set({ entries: JSON.stringify(data) }).run();
    await expect(service.inspectRequest({ marketplace_id: id, plugin: 'office' }, LOCAL)).rejects.toBeInstanceOf(BadRequestException);
  });
});
