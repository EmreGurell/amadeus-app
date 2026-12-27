// H8.2-1 fix round 1: review findings.
import { existsSync } from 'node:fs';
import { mkdir, mkdtemp, readdir, rm, symlink, truncate, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { AgentsService } from '../agents/agents.service';
import { createDb, type DrizzleDb } from '../db/client';
import { skills } from '../db/schema';
import { EventsService } from '../events/events.service';
import { SkillSecretsService } from '../skills/skill-secrets.service';
import { SkillsService } from '../skills/skills.service';
import { installedContent } from './plugin-scan';
import { readRegularFile, type GitRunner } from './plugin-source';
import { PluginsController } from './plugins.controller';
import { PluginsService } from './plugins.service';

const SHA = 'c'.repeat(40);
const URL_A = 'https://example.com/acme/demo.git';
const LOCAL = { fromThisComputer: true };

async function put(root: string, path: string, content: string) {
  await mkdir(dirname(join(root, path)), { recursive: true });
  await writeFile(join(root, path), content);
}

async function textPackage(root: string) {
  await put(root, 'skills/greet/SKILL.md', '---\nname: greet\ndescription: Selam ver\n---\nSelam.\n');
  await put(root, 'commands/summarize.md', 'Özetle.\n');
}

describe('PluginsService hardening', () => {
  let db: DrizzleDb;
  let service: PluginsService;
  let skillsService: SkillsService;
  let fetchMock: jest.Mock;
  let temp: string;
  let home: string;
  let backendDir: string;
  let pluginsDir: string;
  let gitCalls: Array<{ args: string[]; env: NodeJS.ProcessEnv }>;
  let gitImpl: GitRunner;

  const git: GitRunner = async (args, options) => {
    gitCalls.push({ args, env: options.env });
    return gitImpl(args, options);
  };
  const serve = (files: (dir: string) => Promise<void>): GitRunner => async (args, options) => {
    if (args.includes('clone')) await files(args[args.length - 1]);
    return args.includes('rev-parse') ? `${SHA}\n` : '';
  };
  const create = () =>
    new PluginsService(db, skillsService, { dir: pluginsDir, dataDir: backendDir, home, git, sizePollMs: 20 });

  beforeEach(async () => {
    db = createDb(':memory:');
    temp = await mkdtemp(join(tmpdir(), 'amadeus-plugins-hard-'));
    home = join(temp, 'home');
    backendDir = join(temp, 'backend');
    pluginsDir = join(backendDir, 'plugins');
    await mkdir(home);
    await mkdir(backendDir);
    gitCalls = [];
    gitImpl = serve(textPackage);
    const events = new EventsService(db);
    skillsService = new SkillsService(db, new SkillSecretsService(), new AgentsService(db, events), events);
    service = create();
    fetchMock = jest.fn().mockResolvedValue({ ok: true, status: 200 });
    global.fetch = fetchMock as unknown as typeof fetch;
  });

  afterEach(async () => {
    for (const plugin of await service.list()) await service.remove(plugin.id).catch(() => {});
    await rm(temp, { recursive: true, force: true });
  });

  describe('git configuration isolation', () => {
    it('reads no user or system config, helper, attributes file or fsmonitor', async () => {
      await service.inspect(URL_A);
      for (const call of gitCalls) {
        // Only these keys: a failure must not print the whole environment.
        const { GIT_CONFIG_GLOBAL, GIT_CONFIG_SYSTEM, GIT_CONFIG_NOSYSTEM, GIT_ATTR_NOSYSTEM } = call.env;
        expect([GIT_CONFIG_GLOBAL, GIT_CONFIG_SYSTEM, GIT_CONFIG_NOSYSTEM, GIT_ATTR_NOSYSTEM]).toEqual([
          '/dev/null', '/dev/null', '1', '1',
        ]);
        expect(call.args).toEqual(
          expect.arrayContaining(['credential.helper=', 'core.attributesFile=/dev/null', 'core.fsmonitor=false']),
        );
      }
    });

    it('says private repositories are not supported when git fails', async () => {
      gitImpl = async () => {
        throw new Error('git exit 128');
      };
      await expect(service.inspect(URL_A)).rejects.toThrow('Özel depolar henüz desteklenmiyor; depoyu indirip klasör yolunu ver.');
    });
  });

  describe('folder sources', () => {
    const refused = 'Klasörden kurulum yalnız bu bilgisayardaki uygulamadan yapılabilir.';

    it('are refused unless the request comes from this computer', async () => {
      const source = join(temp, 'source');
      await textPackage(source);
      await expect(service.inspect(source)).rejects.toThrow(refused);
      await expect(service.inspect(source, { fromThisComputer: false })).rejects.toThrow(refused);
      await expect(service.inspect(URL_A)).resolves.toBeDefined();
      await expect(service.inspect(source, LOCAL)).resolves.toBeDefined();
    });

    it('refuses the root, the home, the data directory and hidden home directories', async () => {
      await mkdir(join(home, '.config/pack'), { recursive: true });
      await mkdir(join(home, 'work/.hidden'), { recursive: true });
      await mkdir(join(backendDir, 'inner'));
      await symlink(join(home, '.config'), join(temp, 'link'));
      for (const path of [
        '/', home, '~root-is-not-expanded', temp, backendDir, join(backendDir, 'inner'),
        join(home, '.config'), join(home, '.config/pack'), join(home, 'work/.hidden'), join(temp, 'link'),
      ]) {
        await expect(service.inspect(path, LOCAL)).rejects.toThrow(/klasör/);
      }
      expect(await readdir(join(pluginsDir, 'staging')).catch(() => [])).toEqual([]);
    });

    it('accepts an ordinary directory under home', async () => {
      await textPackage(join(home, 'work/pack'));
      await expect(service.inspect(join(home, 'work/pack'), LOCAL)).resolves.toBeDefined();
    });

    it.each([
      ['the desktop session over direct loopback', 'user', '127.0.0.1', {}, true],
      ['a paired device', 'device', '127.0.0.1', {}, false],
      ['the legacy service token', 'legacy', '127.0.0.1', {}, false],
      ['a session from another machine', 'user', '100.64.0.2', {}, false],
      ['a session through a proxy', 'user', '127.0.0.1', { 'x-forwarded-for': '100.64.0.2' }, false],
    ])('controller: %s', async (_label, kind, remoteAddress, headers, expected) => {
      const inspectRequest = jest.fn();
      const controller = new PluginsController({ inspectRequest } as unknown as PluginsService);
      controller.inspect({ source: '/x' }, {
        amadeusIdentity: { kind, id: 'i', name: 'n' },
        socket: { remoteAddress },
        headers,
      } as never);
      expect(inspectRequest).toHaveBeenCalledWith({ source: '/x' }, { fromThisComputer: expected });
    });
  });

  describe('reading package files', () => {
    it('never follows a link swapped in after the listing', async () => {
      await writeFile(join(temp, 'secret'), 'SECRET');
      await symlink(join(temp, 'secret'), join(temp, 'link'));
      await expect(readRegularFile(join(temp, 'link'), 100)).rejects.toMatchObject({ code: 'ELOOP' });
    });

    it('applies the size limit before reading and skips non-regular files', async () => {
      await writeFile(join(temp, 'big'), 'x'.repeat(11));
      await expect(readRegularFile(join(temp, 'big'), 10)).rejects.toThrow('50 MiB');
      await expect(readRegularFile(temp, 10)).resolves.toBeNull();
      await expect(readRegularFile(join(temp, 'big'), 11)).resolves.toMatchObject({ executable: false });
    });
  });

  describe('neutralising frontmatter', () => {
    const head = '---\nname: x\ndescription: d\n';
    const out = (text: string) => installedContent(text, 'x', 'd');
    const permissionLine = /^[ \t]*(allowed-tools|Allowed-Tools)[ \t]*:/m;

    it.each([
      ['a bare CR', `${head}version: 1\rallowed-tools: Bash\n---\nbody\n`],
      ['U+2028', `${head}version: 1\u2028allowed-tools: Bash\n---\nbody\n`],
      ['U+2029', `${head}version: 1\u2029allowed-tools: Bash\n---\nbody\n`],
      ['U+0085', `${head}version: 1\u0085allowed-tools: Bash\n---\nbody\n`],
      ['a BOM', `\uFEFF${head}allowed-tools: Bash\n---\nbody\n`],
      ['a multi line list', `${head}allowed-tools:\n  - Bash\n- Write\n---\nbody\n`],
      ['indentation under metadata', `${head}metadata:\n  allowed-tools: Bash\n---\nbody\n`],
      ['capital letters', `${head}Allowed-Tools: Bash\n---\nbody\n`],
    ])('comments out permission keys behind %s', (_label, text) => {
      const result = out(text);
      expect(result).not.toBe(text);
      expect(result).not.toMatch(permissionLine);
      expect(result).not.toMatch(/[\r\u0085\u2028\u2029\uFEFF]/);
      expect(result).not.toMatch(/^[ \t]*- (Bash|Write)/m);
      expect(result).toContain('body');
    });

    it('comments out every line of a multi line value', () => {
      const result = out(`${head}metadata:\n  a: 1\n\n  b: 2\nlicense: |\n  text\n---\nbody\n`);
      expect(result).toContain('# metadata:\n#   a: 1\n#   b: 2\n# license: |\n#   text\n---');
    });

    it.each(['|', '>', '{a: 1}', '[a]', '&a x', '*a', '!!str x'])('rewrites a value starting %s', (value) => {
      const text = `${head}license: ${value}\n---\nbody\n`;
      expect(out(text)).toContain(`# license: ${value}`);
    });

    it('keeps plain single line frontmatter byte for byte', () => {
      const text = `${head}# note\nlicense: MIT\n\nversion: 1.0\n---\nbody\n`;
      expect(out(text)).toBe(text);
      expect(out(text.replace(/\n/g, '\r\n'))).toBe(text.replace(/\n/g, '\r\n'));
    });
  });

  describe('masking', () => {
    it('refuses a query string in the address', async () => {
      for (const bad of [`${URL_A}?token=abc`, `${URL_A}?#main`]) {
        await expect(service.inspect(bad)).rejects.toThrow('Adres sorgu parametresi içeremez.');
      }
      expect(gitCalls).toEqual([]);
    });

    it('masks and shortens names and descriptions', async () => {
      const secret = 'ghp_abcdefghij1234567890';
      gitImpl = serve(async (dir) => {
        await put(dir, '.claude-plugin/plugin.json', JSON.stringify({ name: `p ${secret}`, description: `${secret} ${'a '.repeat(400)}` }));
        await put(dir, 'skills/s/SKILL.md', `---\nname: s ${secret}\ndescription: ${secret} ${'b '.repeat(400)}\n---\nx\n`);
        await put(dir, `commands/${secret}.md`, `token=${secret}\n`);
        await put(dir, `agents/${secret}.md`, 'x');
      });
      const found = await service.inspect(URL_A);
      const { install, ...rest } = found;
      const shown = JSON.stringify([rest, install.map((i) => [i.name, i.description])]);
      expect(shown).not.toContain(secret);
      expect(found.description.length).toBeLessThanOrEqual(300);
      for (const item of install) expect(item.description.length).toBeLessThanOrEqual(300);
    });
  });

  describe('quotas', () => {
    it('runs one inspection at a time', async () => {
      let release!: () => void;
      const gate = new Promise<void>((done) => (release = done));
      const files = serve(textPackage);
      gitImpl = async (args, options) => {
        await gate;
        return files(args, options);
      };
      const first = service.inspect(URL_A);
      await expect(service.inspect(URL_A)).rejects.toThrow('Başka bir inceleme sürüyor.');
      release();
      await first;
      await expect(service.inspect(URL_A)).resolves.toBeDefined();
    });

    it('keeps at most five pending inspections, dropping the oldest', async () => {
      const ids: string[] = [];
      for (let i = 0; i < 6; i++) ids.push((await service.inspect(URL_A)).inspection_id);
      expect((await readdir(join(pluginsDir, 'staging'))).sort()).toEqual(ids.slice(1).sort());
      await expect(service.install(ids[0])).rejects.toThrow('bulunamadı');
      await expect(service.install(ids[1])).resolves.toBeDefined();
    });

    const writeHuge = async (dir: string) => {
      await mkdir(dir, { recursive: true });
      await writeFile(join(dir, 'pack'), '');
      await truncate(join(dir, 'pack'), 200 * 1024 * 1024 + 1); // sparse
    };

    it('kills git while the download is over 200 MiB', async () => {
      let killed = false;
      gitImpl = async (args, options) => {
        await writeHuge(args[args.length - 1]);
        return new Promise((_done, fail) => {
          options.signal?.addEventListener('abort', () => {
            killed = true;
            fail(new Error('killed'));
          });
        });
      };
      await expect(service.inspect(URL_A)).rejects.toThrow('Depo çok büyük.');
      expect(killed).toBe(true);
      expect(await readdir(join(pluginsDir, 'staging'))).toEqual([]);
    }, 10_000);

    it('refuses an oversized download that finishes between two measurements', async () => {
      gitImpl = serve(writeHuge);
      await expect(service.inspect(URL_A)).rejects.toThrow('Depo çok büyük.');
    });
  });

  describe('install', () => {
    it('never removes a plugin directory that has no database row (H8.2-3 review 2)', async () => {
      const { plugin } = await service.install((await service.inspect(URL_A)).inspection_id);
      const orphan = join(pluginsDir, 'demo-abc123', SHA);
      await put(orphan, 'skills/a/SKILL.md', 'x');
      await put(pluginsDir, 'other/keep', 'x');
      await put(pluginsDir, 'mine-abc123/keep', 'x');
      await create().onModuleInit();
      expect((await readdir(pluginsDir)).sort()).toEqual([plugin.id, 'demo-abc123', 'mine-abc123', 'other'].sort());
      expect(existsSync(join(orphan, 'skills/a/SKILL.md'))).toBe(true);
      expect(existsSync(join(pluginsDir, plugin.id, SHA))).toBe(true);
    });

    it('counts skills and commands apart and the parts the gateway did not get', async () => {
      const first = await service.install((await service.inspect(URL_A)).inspection_id);
      expect(first).toMatchObject({ skills_installed: 1, commands_installed: 1, unsynced: 0 });
      await service.remove(first.plugin.id);
      fetchMock.mockRejectedValue(new Error('down'));
      const second = await service.install((await service.inspect(URL_A)).inspection_id);
      expect(second.unsynced).toBe(2);
      expect(db.select().from(skills).all()).toHaveLength(2);
      // Back up, so afterEach can remove the read-only files.
      fetchMock.mockResolvedValue({ ok: true, status: 200 });
    });
  });
});
