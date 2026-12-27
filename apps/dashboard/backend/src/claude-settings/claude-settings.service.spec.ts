import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Logger,
  NotFoundException,
} from '@nestjs/common';
import { createHash } from 'node:crypto';
import {
  mkdir,
  mkdtemp,
  readdir,
  readFile,
  realpath,
  rm,
  symlink,
  writeFile,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { AgentsService } from '../agents/agents.service';
import { createDb, type DrizzleDb } from '../db/client';
import { skills } from '../db/schema';
import { EventsService } from '../events/events.service';
import { SkillSecretsService } from '../skills/skill-secrets.service';
import { SkillsService } from '../skills/skills.service';
import { ClaudeSettingsService } from './claude-settings.service';

const LOCAL = { fromThisComputer: true };
const DEVICE = { fromThisComputer: false };
const TOKEN = 'literal-token-value-9f8e7d6c5b4a';
const BEARER = 'bearer-literal-1a2b3c4d5e6f';
const TYPED = 'typed-value-77aa88bb99cc';
const URL_SECRET = 'qsecret1234567890zz';

async function put(root: string, path: string, content: string) {
  await mkdir(dirname(join(root, path)), { recursive: true });
  await writeFile(join(root, path), content);
}

const skillFile = (name: string, body = 'Do the thing.') =>
  `---\nname: ${name}\ndescription: ${name} description\n---\n\n# ${name}\n\n${body}\n`;

async function treeHash(root: string): Promise<string> {
  const lines: string[] = [];
  const walk = async (dir: string) => {
    for (const entry of (await readdir(dir, { withFileTypes: true })).sort(
      (a, b) => (a.name < b.name ? -1 : 1),
    )) {
      const full = join(dir, entry.name);
      if (entry.isDirectory()) await walk(full);
      else if (entry.isFile())
        lines.push(
          `${full}:${createHash('sha256')
            .update(await readFile(full))
            .digest('hex')}`,
        );
      else lines.push(`${full}:link`);
    }
  };
  await walk(root);
  return lines.join('\n');
}

describe('claude settings import (H8.5c)', () => {
  let db: DrizzleDb;
  let service: ClaudeSettingsService;
  let skillSecrets: SkillSecretsService;
  let temp: string;
  let home: string;
  let secretsDir: string;
  let previousSecrets: string | undefined;
  let logged: string[];
  let spies: jest.SpyInstance[];

  const claudeJson = (value: unknown) =>
    writeFile(join(home, '.claude.json'), JSON.stringify(value));
  const rows = () => db.select().from(skills).all();
  const digestOf = async () => (await service.list(LOCAL)).digest;

  beforeEach(async () => {
    db = createDb(':memory:');
    temp = await mkdtemp(join(tmpdir(), 'amadeus-claude-settings-'));
    home = join(temp, 'home');
    secretsDir = join(temp, 'secrets');
    await mkdir(home, { recursive: true });
    previousSecrets = process.env.AMADEUS_SECRETS_DIR;
    process.env.AMADEUS_SECRETS_DIR = secretsDir;
    const events = new EventsService(db);
    skillSecrets = new SkillSecretsService();
    const skillsService = new SkillsService(
      db,
      skillSecrets,
      new AgentsService(db, events),
      events,
    );
    service = new ClaudeSettingsService(db, skillsService, {
      home,
      protectedDirs: [join(temp, 'data')],
    });
    global.fetch = jest.fn().mockResolvedValue({ ok: true, status: 200 });
    logged = [];
    const record = (...args: unknown[]) =>
      void logged.push(args.map(String).join(' '));
    spies = [
      jest.spyOn(Logger.prototype, 'log').mockImplementation(record),
      jest.spyOn(Logger.prototype, 'warn').mockImplementation(record),
      jest.spyOn(Logger.prototype, 'error').mockImplementation(record),
      jest.spyOn(console, 'log').mockImplementation(record),
      jest.spyOn(console, 'warn').mockImplementation(record),
      jest.spyOn(console, 'error').mockImplementation(record),
    ];
  });

  afterEach(async () => {
    for (const spy of spies) spy.mockRestore();
    process.env.AMADEUS_SECRETS_DIR = previousSecrets;
    await rm(temp, { recursive: true, force: true });
  });

  const everywhere = (...values: unknown[]) =>
    JSON.stringify(values) + logged.join('\n');

  async function seedSkills() {
    await put(home, '.claude/skills/alpha/SKILL.md', skillFile('alpha'));
    await put(home, '.claude/skills/beta/SKILL.md', skillFile('beta'));
    await put(home, '.claude/skills/beta/references/guide.md', 'extra');
  }

  const GLOBAL_SERVERS = {
    files: {
      command: 'npx',
      args: ['-y', '@x/files@1.2.3'],
      env: { API_KEY: TOKEN, LOG_LEVEL: 'info', REF: '${REF_VALUE}' },
    },
    remote: {
      type: 'http',
      url: 'https://mcp.example.com/sse',
      headers: { Authorization: `Bearer ${BEARER}` },
    },
    broken: { command: 'bash', args: ['-c', 'echo hi'] },
  };

  it('lists skills and connections from the home; a missing ~/.claude is empty, not an error', async () => {
    expect(await service.list(LOCAL)).toMatchObject({
      skills: [],
      connections: [],
      skipped: [],
      truncated: false,
    });
    await seedSkills();
    await claudeJson({
      mcpServers: GLOBAL_SERVERS,
      projects: {
        [join(home, 'work', 'app')]: {
          mcpServers: { local: { command: 'npx', args: ['-y', 'pkg@1.0.0'] } },
        },
        [join(home, 'empty')]: {},
      },
      userID: 'abc',
    });
    const list = await service.list(LOCAL);
    expect(
      list.skills.map((s) => [s.id, s.name, s.has_extra_files, s.status]),
    ).toEqual([
      ['alpha', 'alpha', false, 'yeni'],
      ['beta', 'beta', true, 'yeni'],
    ]);
    expect(list.skills[0]).toMatchObject({
      description: 'alpha description',
      warnings: [],
    });
    expect(
      list.connections.map((c) => [c.server, c.scope, c.supported, c.status]),
    ).toEqual([
      ['broken', 'genel', false, 'yeni'],
      ['files', 'genel', true, 'yeni'],
      ['remote', 'genel', true, 'yeni'],
      ['local', '~/work/app', true, 'yeni'],
    ]);
    const files = list.connections.find((c) => c.server === 'files')!;
    expect(files.stored_fields).toEqual(['API_KEY', 'LOG_LEVEL']);
    // Names only: a constant in a person's own file is not shown either.
    expect(files.fields).toEqual([
      { name: 'API_KEY', secret: true },
      { name: 'LOG_LEVEL', secret: false },
      { name: 'REF', secret: true },
    ]);
    // A "${VAR}" reference is not a stored value.
    expect(files.stored_fields).not.toContain('REF');
    expect(
      list.connections.find((c) => c.server === 'remote')!.stored_fields,
    ).toEqual(['Authorization']);
    expect(list.connections.find((c) => c.server === 'broken')!.reason).toBe(
      'komut bir kabuk',
    );
    expect(new Set(list.connections.map((c) => c.id)).size).toBe(4);
  });

  it('never puts a secret value in a response, an error or a log line', async () => {
    await seedSkills();
    await claudeJson({ mcpServers: GLOBAL_SERVERS });
    const list = await service.list(LOCAL);
    const outputs: unknown[] = [list];
    const ids = list.connections.map((c) => c.id);
    const byServer = (name: string) =>
      list.connections.find((c) => c.server === name)!.id;

    const imported = await service.importSelected(
      {
        digest: list.digest,
        skills: [],
        connections: [
          { id: byServer('files'), use_stored: ['API_KEY'] },
          { id: byServer('remote'), use_stored: ['Authorization'] },
          { id: byServer('broken') },
        ],
      },
      LOCAL,
    );
    outputs.push(imported);
    for (const body of [
      {
        digest: list.digest,
        connections: [
          { id: byServer('files'), values: { API_KEY: `${TOKEN}\n` } },
        ],
      },
      {
        digest: list.digest,
        connections: [{ id: byServer('files'), values: { NOPE: TOKEN } }],
      },
      {
        digest: list.digest,
        connections: [{ id: ids[0], use_stored: ['NOPE'] }],
      },
      { digest: 'stale' },
    ]) {
      const error = await service
        .importSelected(body, LOCAL)
        .catch((e: Error) => e);
      expect(error).toBeInstanceOf(Error);
      outputs.push((error as Error).message);
    }
    outputs.push(await service.skillBody('alpha', LOCAL));
    // The row and the gateway push may hold it only through the secret store.
    expect(everywhere(...outputs)).not.toContain(TOKEN);
    expect(everywhere(...outputs)).not.toContain(BEARER);
    expect(everywhere(...outputs)).not.toContain(URL_SECRET);
  });

  it('refuses a skill folder link outside the home and one into a hidden folder, accepts one inside the home', async () => {
    const outside = join(temp, 'outside', 'evil');
    await put(outside, 'SKILL.md', skillFile('evil'));
    await put(home, 'shared/good/SKILL.md', skillFile('good'));
    await put(home, '.agents/skills/hidden/SKILL.md', skillFile('hidden'));
    await mkdir(join(home, '.claude/skills'), { recursive: true });
    await symlink(outside, join(home, '.claude/skills/evil'));
    await symlink(join(home, 'shared/good'), join(home, '.claude/skills/good'));
    await symlink(
      join(home, '.agents/skills/hidden'),
      join(home, '.claude/skills/hidden'),
    );
    await symlink(join(temp, 'nowhere'), join(home, '.claude/skills/dangling'));
    const list = await service.list(LOCAL);
    expect(list.skills.map((s) => s.id)).toEqual(['good']);
    expect(
      Object.fromEntries(list.skipped.map((s) => [s.name, s.reason])),
    ).toEqual({
      dangling: 'bağ bozuk',
      evil: 'klasör ev dizininin dışında',
      hidden: 'bağlı klasör izin verilen bir yerde değil',
    });
    // The skill's extra files stay where they are: the note names the real folder.
    await put(home, 'shared/good/notes.md', 'x');
    const body = await service.skillBody('good', LOCAL);
    expect(body.body_lines.map((l) => l.text).join('\n')).toContain(
      JSON.stringify(await realpath(join(home, 'shared/good'))),
    );
  });

  it('follows a SKILL.md link inside the skills folder, not one to a forbidden place', async () => {
    const link = async (id: string, to: string) => {
      await mkdir(join(home, '.claude/skills', id), { recursive: true });
      await symlink(to, join(home, '.claude/skills', id, 'SKILL.md'));
    };
    await put(
      home,
      '.claude/skills/pack/tools/inner/SKILL.md',
      skillFile('inner'),
    );
    await put(home, '.claude/skills/pack/tools/inner/run.sh', 'x');
    await put(home, '.secret/SKILL.md', skillFile('hidden'));
    await put(temp, 'out/SKILL.md', skillFile('out'));
    await link('inner', join(home, '.claude/skills/pack/tools/inner/SKILL.md'));
    await link('hidden', join(home, '.secret/SKILL.md'));
    await link('out', join(temp, 'out/SKILL.md'));
    const list = await service.list(LOCAL);
    expect(list.skills.map((s) => [s.id, s.has_extra_files])).toEqual([
      ['inner', true],
    ]);
    expect(
      Object.fromEntries(list.skipped.map((s) => [s.name, s.reason])),
    ).toEqual({
      hidden: 'bağlı klasör izin verilen bir yerde değil',
      out: 'klasör ev dizininin dışında',
      pack: 'SKILL.md yok',
    });
    const body = await service.skillBody('inner', LOCAL);
    expect(body.body_lines.map((l) => l.text).join('\n')).toContain(
      'pack/tools/inner',
    );
  });

  it('a skills folder that is itself a link gets the linked folder check', async () => {
    await put(home, '.secret/skills/a/SKILL.md', skillFile('a'));
    await mkdir(join(home, '.claude'), { recursive: true });
    await symlink(join(home, '.secret/skills'), join(home, '.claude/skills'));
    const list = await service.list(LOCAL);
    expect(list.skills).toEqual([]);
    expect(list.skipped.map((s) => s.name)).toEqual(['a']);
  });

  it('an address with a query or fragment is not copied and its query is not shown', async () => {
    await claudeJson({
      mcpServers: {
        q: {
          type: 'http',
          url: `https://mcp.example.com/mcp?sid=${URL_SECRET}`,
        },
        f: { type: 'http', url: `https://mcp.example.com/mcp#${URL_SECRET}` },
      },
    });
    const list = await service.list(LOCAL);
    expect(list.connections.map((c) => c.supported)).toEqual([false, false]);
    expect(everywhere(list)).not.toContain(URL_SECRET);
    const result = await service.importSelected(
      {
        digest: list.digest,
        connections: list.connections.map((c) => ({ id: c.id })),
      },
      LOCAL,
    );
    expect(result.connections.map((r) => r.ok)).toEqual([false, false]);
    expect(rows()).toEqual([]);
  });

  it('refuses a SKILL.md linked to another kind of file, a skill that is too large and an empty one', async () => {
    await put(home, 'elsewhere/real.md', skillFile('linked'));
    await mkdir(join(home, '.claude/skills/linked'), { recursive: true });
    await symlink(
      join(home, 'elsewhere/real.md'),
      join(home, '.claude/skills/linked/SKILL.md'),
    );
    await put(
      home,
      '.claude/skills/big/SKILL.md',
      skillFile('big', 'x'.repeat(201 * 1024)),
    );
    await put(home, '.claude/skills/empty/SKILL.md', '  \n');
    await mkdir(join(home, '.claude/skills/nofile'), { recursive: true });
    await put(home, '.claude/skills/ok/SKILL.md', skillFile('ok'));
    const list = await service.list(LOCAL);
    expect(list.skills.map((s) => s.id)).toEqual(['ok']);
    expect(
      Object.fromEntries(list.skipped.map((s) => [s.name, s.reason])),
    ).toEqual({
      big: 'çok büyük',
      empty: 'boş dosya',
      linked: 'SKILL.md başka adlı bir dosyaya bağlı',
      nofile: 'SKILL.md yok',
    });
  });

  it('an unreadable .claude.json is skipped without quoting it', async () => {
    await writeFile(
      join(home, '.claude.json'),
      `{"mcpServers": {"x": ${TOKEN}`,
    );
    const list = await service.list(LOCAL);
    expect(list.connections).toEqual([]);
    expect(list.skipped).toEqual([
      { kind: 'connection', name: '.claude.json', reason: 'okunamadı' },
    ]);
    expect(everywhere(list)).not.toContain(TOKEN);
  });

  it('a changed file is 409 and adds nothing; unknown ids and fields are 400', async () => {
    await seedSkills();
    await claudeJson({ mcpServers: GLOBAL_SERVERS });
    const list = await service.list(LOCAL);
    await put(
      home,
      '.claude/skills/alpha/SKILL.md',
      skillFile('alpha', 'changed'),
    );
    const stale = await service
      .importSelected({ digest: list.digest, skills: ['alpha'] }, LOCAL)
      .catch((e: Error) => e);
    expect(stale).toBeInstanceOf(ConflictException);
    expect((stale as Error).message).toBe('Dosyalar değişti; listeyi yenile.');
    expect(rows()).toEqual([]);

    const digest = await digestOf();
    const bad = async (body: unknown) =>
      expect(
        await service.importSelected(body, LOCAL).catch((e: Error) => e),
      ).toBeInstanceOf(BadRequestException);
    await bad({ digest, skills: ['nope'] });
    await bad({ digest, connections: [{ id: 'nope' }] });
    await bad({ digest, skills: ['alpha', 'alpha'] });
    await bad({ digest, skills: 'alpha' });
    await bad({ digest, extra: 1 });
    await bad({ skills: [] });
    const files = list.connections.find((c) => c.server === 'files')!.id;
    await bad({ digest, connections: [{ id: files, values: { NOPE: 'x' } }] });
    await bad({ digest, connections: [{ id: files, use_stored: ['REF'] }] });
    await bad({
      digest,
      connections: [
        { id: files, use_stored: ['API_KEY'], values: { API_KEY: 'x' } },
      ],
    });
    // A request that fails validation adds nothing, even for the valid items in it.
    await bad({ digest, skills: ['alpha'], connections: [{ id: 'nope' }] });
    expect(rows()).toEqual([]);
  });

  it('use_stored copies the file value into the secret store; the row keeps only $SECRET:', async () => {
    await claudeJson({ mcpServers: GLOBAL_SERVERS });
    const list = await service.list(LOCAL);
    const id = (server: string) =>
      list.connections.find((c) => c.server === server)!.id;
    const result = await service.importSelected(
      {
        digest: list.digest,
        connections: [
          {
            id: id('files'),
            use_stored: ['API_KEY', 'LOG_LEVEL'],
            values: { REF: TYPED },
          },
          { id: id('remote'), use_stored: ['Authorization'] },
        ],
      },
      LOCAL,
    );
    expect(result.connections.map((r) => [r.ok, r.name])).toEqual([
      [true, 'files'],
      [true, 'remote'],
    ]);
    const files = rows().find((r) => r.name === 'files')!;
    const remote = rows().find((r) => r.name === 'remote')!;
    expect(files).toMatchObject({
      type: 'mcp',
      source: 'authored',
      plugin_id: null,
    });
    expect(files.connection).not.toContain(TOKEN);
    expect(files.connection).not.toContain(TYPED);
    const stored = JSON.parse(files.connection!) as {
      env: Record<string, string>;
    };
    expect(stored.env.API_KEY).toBe('$SECRET:API_KEY');
    expect(stored.env.REF).toBe('$SECRET:REF');
    expect(remote.connection).not.toContain(BEARER);
    expect(
      (JSON.parse(remote.connection!) as { bearer_token_env: string })
        .bearer_token_env,
    ).toBe('$SECRET:bearer_token');
    expect(
      (
        skillSecrets.resolveConnection(files.id, stored) as {
          env: Record<string, string>;
        }
      ).env,
    ).toMatchObject({ API_KEY: TOKEN, REF: TYPED, LOG_LEVEL: 'info' });
    expect(
      (
        skillSecrets.resolveConnection(
          remote.id,
          JSON.parse(remote.connection!) as unknown,
        ) as { bearer_token_env: string }
      ).bearer_token_env,
    ).toBe(BEARER);
    // The same connections now count as there.
    expect(
      (await service.list(LOCAL)).connections
        .filter((c) => c.supported)
        .map((c) => c.status),
    ).toEqual(['var', 'var']);
  });

  it('a "${VAR}" value is not copied: left empty it adds no value', async () => {
    await claudeJson({ mcpServers: { files: GLOBAL_SERVERS.files } });
    const list = await service.list(LOCAL);
    await service.importSelected(
      {
        digest: list.digest,
        connections: [
          { id: list.connections[0].id, use_stored: ['LOG_LEVEL'] },
        ],
      },
      LOCAL,
    );
    const env = (
      JSON.parse(rows()[0].connection!) as { env: Record<string, string> }
    ).env;
    // API_KEY was not asked for and REF has no value in the file.
    expect(env).toEqual({ LOG_LEVEL: '$SECRET:LOG_LEVEL' });
    expect(JSON.stringify(rows())).not.toContain('REF_VALUE');
  });

  it('one failing item does not stop or undo the others; same and clashing skills are told apart', async () => {
    await seedSkills();
    await claudeJson({ mcpServers: GLOBAL_SERVERS });
    const first = await service.list(LOCAL);
    const added = await service.importSelected(
      { digest: first.digest, skills: ['alpha'] },
      LOCAL,
    );
    expect(added.skills).toEqual([
      {
        id: 'alpha',
        ok: true,
        skill_id: expect.any(String) as string,
        name: 'alpha',
      },
    ]);
    expect(rows()[0]).toMatchObject({
      type: 'prompt',
      source: 'authored',
      plugin_id: null,
    });

    // alpha is there now (same name, same content); a different skill takes the name.
    await put(
      home,
      '.claude/skills/other/SKILL.md',
      skillFile('alpha', 'Another body.'),
    );
    const second = await service.list(LOCAL);
    expect(second.skills.map((s) => [s.id, s.status])).toEqual([
      ['alpha', 'ayni'],
      ['beta', 'yeni'],
      ['other', 'ad_cakisiyor'],
    ]);
    const connection = (server: string) =>
      second.connections.find((c) => c.server === server)!.id;
    const result = await service.importSelected(
      {
        digest: second.digest,
        skills: ['alpha', 'beta', 'other'],
        connections: [
          { id: connection('broken') },
          { id: connection('files') },
        ],
      },
      LOCAL,
    );
    expect(result.skills.map((r) => [r.id, r.ok, r.name ?? r.error])).toEqual([
      ['alpha', false, 'Zaten var.'],
      ['beta', true, 'beta'],
      ['other', true, 'alpha-2'],
    ]);
    expect(result.connections.map((r) => [r.ok, r.error ?? r.name])).toEqual([
      [false, 'Desteklenmiyor: komut bir kabuk.'],
      [true, 'files'],
    ]);
    // The skill with extra files says where they are, and the name clash is editable like any row.
    const beta = rows().find((r) => r.name === 'beta')!;
    expect(beta.content).toContain('Bu becerinin ek dosyaları şu klasörde:');
    expect(
      rows()
        .filter((r) => r.name.startsWith('alpha'))
        .map((r) => r.name)
        .sort(),
    ).toEqual(['alpha', 'alpha-2']);
    // Importing an already imported connection is refused with a clear item error.
    const third = await service.list(LOCAL);
    const again = await service.importSelected(
      { digest: third.digest, connections: [{ id: connection('files') }] },
      LOCAL,
    );
    expect(again.connections).toEqual([
      { id: connection('files'), ok: false, error: 'Zaten var.' },
    ]);
  });

  it('refuses a device or a proxied caller with 403, before reading anything', async () => {
    await seedSkills();
    for (const call of [
      () => service.list(DEVICE),
      () => service.list({}),
      () => service.skillBody('alpha', DEVICE),
      () => service.importSelected({ digest: 'x' }, DEVICE),
    ]) {
      expect(await call().catch((e: Error) => e)).toBeInstanceOf(
        ForbiddenException,
      );
    }
    expect(
      await service.skillBody('nope', LOCAL).catch((e: Error) => e),
    ).toBeInstanceOf(NotFoundException);
  });

  it('leaves Claude Code files byte-identical, including after an import', async () => {
    await seedSkills();
    await claudeJson({ mcpServers: GLOBAL_SERVERS });
    const before = await treeHash(home);
    const list = await service.list(LOCAL);
    await service.importSelected(
      {
        digest: list.digest,
        skills: ['alpha', 'beta'],
        connections: list.connections.map((c) => ({ id: c.id })),
      },
      LOCAL,
    );
    expect(await treeHash(home)).toBe(before);
  });
});
