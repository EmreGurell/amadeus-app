import { BadRequestException, NotFoundException } from '@nestjs/common';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { AgentsService } from '../agents/agents.service';
import { createDb, type DrizzleDb } from '../db/client';
import { agents } from '../db/schema';
import { EventsService } from '../events/events.service';
import { SkillSecretsService } from './skill-secrets.service';
import { SkillsService } from './skills.service';

describe('SkillsService', () => {
  let db: DrizzleDb;
  let service: SkillsService;
  let fetchMock: jest.Mock;
  let secretsDir: string;
  let previousSecretsDir: string | undefined;
  let events: EventsService;

  const promptInput = {
    name: 'Örnek Skill',
    description: 'test skill',
    type: 'prompt' as const,
    source: 'authored' as const,
    content: '# SKILL.md\nSKILL_E2E_MARKER_test',
  };

  const mcpInput = {
    name: 'MCP Tool',
    description: 'test mcp',
    type: 'mcp' as const,
    source: 'authored' as const,
    connection: { transport: 'stdio', command: 'npx', args: ['-y', 'x'] },
  };

  beforeEach(() => {
    db = createDb(':memory:');
    secretsDir = mkdtempSync(join(tmpdir(), 'amadeus-skill-secrets-'));
    previousSecretsDir = process.env.AMADEUS_SECRETS_DIR;
    process.env.AMADEUS_SECRETS_DIR = secretsDir;
    events = new EventsService(db);
    service = new SkillsService(db, new SkillSecretsService(), new AgentsService(db, events), events);
    fetchMock = jest.fn().mockResolvedValue({ ok: true, status: 200 });
    global.fetch = fetchMock as unknown as typeof fetch;
    delete process.env.AMADEUS_GATEWAY_URL;
    delete process.env.AMADEUS_GATEWAY_TOKEN;
  });

  afterEach(() => {
    rmSync(secretsDir, { recursive: true, force: true });
    process.env.AMADEUS_SECRETS_DIR = previousSecretsDir;
  });

  it('tells the gateway which connections the chats with no bot may use', async () => {
    const connection = { transport: 'http', url: 'https://example.com/mcp' };
    const made = await service.create({ name: 'Uzak', description: 'd', type: 'mcp', source: 'authored', connection });
    expect(made.botless).toBe(false);
    const given = await service.update(made.id, { botless: true });
    expect(given.botless).toBe(true);
    expect(JSON.parse(fetchMock.mock.calls.at(-1)![1].body as string)).toMatchObject({ id: made.id, botless: true });
    expect((await service.update(made.id, { name: 'Uzak 2' })).botless).toBe(true);
    await expect(service.update(made.id, { botless: 'yes' as never })).rejects.toThrow('botless');
    await expect(service.create({ ...promptInput, botless: true })).rejects.toThrow('botless');
  });

  it('list() returns an empty array on a fresh database', () => {
    expect(service.list()).toEqual([]);
  });

  // M3 spec 3a's "ajana atanmış" state - list() is the only place this is
  // computed (get()/create()/update() return 0, see SkillView's doc comment).
  it('list() reports assigned_agent_count per skill, 0 when unassigned', async () => {
    seedAgent(db, 'hera');
    seedAgent(db, 'sage');
    const assignedToBoth = await service.create(promptInput);
    const assignedToOne = await service.create(mcpInput);
    const assignedToNone = await service.create({ ...promptInput, name: 'Kimseye atanmamış' });

    await service.assign('hera', assignedToBoth.id);
    await service.assign('sage', assignedToBoth.id);
    await service.assign('hera', assignedToOne.id);

    const byId = new Map(service.list().map((v) => [v.id, v]));
    expect(byId.get(assignedToBoth.id)?.assigned_agent_count).toBe(2);
    expect(byId.get(assignedToOne.id)?.assigned_agent_count).toBe(1);
    expect(byId.get(assignedToNone.id)?.assigned_agent_count).toBe(0);
  });

  it('list() drops an assignment count after unassign()', async () => {
    seedAgent(db, 'hera');
    const created = await service.create(promptInput);
    await service.assign('hera', created.id);
    expect(service.list()[0].assigned_agent_count).toBe(1);

    await service.unassign('hera', created.id);
    expect(service.list()[0].assigned_agent_count).toBe(0);
  });

  it('create() inserts a prompt skill, slugifies an id, and syncs to the gateway', async () => {
    const view = await service.create(promptInput);

    expect(view.id).toMatch(/^ornek-skill-[0-9a-f]{6}$/);
    expect(view.type).toBe('prompt');
    expect(
      view.content?.startsWith(
        '---\nname: ornek-skill\ndescription: "test skill"\n---\n',
      ),
    ).toBe(true);
    expect(view.content).toContain('SKILL_E2E_MARKER_test');
    expect(view.gateway_synced).toBe(true);
    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/skills',
      expect.objectContaining({ method: 'POST' }),
    );
  });

  it('create() inserts an mcp skill with a JSON connection', async () => {
    const view = await service.create(mcpInput);

    expect(view.type).toBe('mcp');
    expect(view.connection).toEqual(mcpInput.connection);
  });

  it('create() rejects type=prompt without content', async () => {
    await expect(
      service.create({ ...promptInput, content: undefined }),
    ).rejects.toThrow(BadRequestException);
  });

  it('create() rejects type=mcp without connection', async () => {
    await expect(
      service.create({ ...mcpInput, connection: undefined }),
    ).rejects.toThrow(BadRequestException);
  });

  it('create() rejects an unknown type', async () => {
    await expect(
      service.create({ ...promptInput, type: 'bogus' as never }),
    ).rejects.toThrow(BadRequestException);
  });

  it('create() rejects source=github without repo_url', async () => {
    await expect(
      service.create({ ...promptInput, source: 'github' }),
    ).rejects.toThrow(BadRequestException);
  });

  // A source=github type=prompt skill (e.g. a codex-only plugin repo with
  // no SKILL.md at all) doesn't need content up front - it's cloned at
  // materialize time. Only source=authored requires content directly.
  it('create() allows type=prompt + source=github without content', async () => {
    const view = await service.create({
      name: 'Codex Plugin Repo',
      description: 'd',
      type: 'prompt',
      source: 'github',
      repo_url: 'https://example.com/some/repo.git',
    });
    expect(view.content).toBeNull();
  });

  it('create() generates distinct ids for two skills with the same name', async () => {
    const a = await service.create(promptInput);
    const b = await service.create(promptInput);
    expect(a.id).not.toBe(b.id);
  });

  it('update() patches content and re-syncs', async () => {
    const created = await service.create(promptInput);
    fetchMock.mockClear();

    const updated = await service.update(created.id, { content: 'yeni içerik' });

    expect(updated.content).toContain('name: ornek-skill');
    expect(updated.content).toContain('# Örnek Skill\n\nyeni içerik');
    expect(fetchMock).toHaveBeenCalledWith(
      `http://localhost:8080/v1/skills/${created.id}`,
      expect.objectContaining({ method: 'PUT' }),
    );
  });

  it('update() keeps authored frontmatter aligned when name and description change', async () => {
    const created = await service.create(promptInput);

    const updated = await service.update(created.id, {
      name: 'Yeni İsim',
      description: 'Yeni açıklama',
    });

    expect(
      updated.content?.startsWith(
        '---\nname: yeni-isim\ndescription: "Yeni açıklama"\n---\n',
      ),
    ).toBe(true);
    expect(updated.content).toContain('SKILL_E2E_MARKER_test');
  });

  it('create() preserves optional frontmatter while canonicalizing discovery fields', async () => {
    const view = await service.create({
      ...promptInput,
      content:
        '---\nname: stale\ndescription: stale\nmetadata:\n  owner: product\n---\n\n# Existing\n\nBody',
    });

    expect(view.content).toContain('name: ornek-skill');
    expect(view.content).toContain('description: "test skill"');
    expect(view.content).toContain('metadata:\n  owner: product');
    expect(view.content).toContain('# Existing\n\nBody');
  });

  it('create() defaults active to true', async () => {
    const view = await service.create(promptInput);
    expect(view.active).toBe(true);
  });

  it('update() can set active=false without touching the assignment', async () => {
    seedAgent(db, 'hera');
    const created = await service.create(promptInput);
    await service.assign('hera', created.id);

    fetchMock.mockClear();
    const updated = await service.update(created.id, { active: false });

    expect(updated.active).toBe(false);
    const skillPush = fetchMock.mock.calls.find(([url]) => String(url).endsWith(`/v1/skills/${created.id}`));
    expect(JSON.parse((skillPush![1] as RequestInit).body as string).active).toBe(false);
    // agent_skills atama kaydı silinmedi - sadece gateway'e pushlanan görünüm
    // filtreleniyor (AgentsService.getActiveSkillIDs'in dokusu).
    expect(service.listForAgent('hera')).toHaveLength(1);
  });

  it('update() toggling active re-pushes every agent using this skill, excluding it from skill_ids when inactive', async () => {
    seedAgent(db, 'hera');
    const created = await service.create(promptInput);
    await service.assign('hera', created.id);
    fetchMock.mockClear();

    await service.update(created.id, { active: false });

    const agentPush = fetchMock.mock.calls.find(
      ([url, init]) =>
        (url as string) === 'http://localhost:8080/v1/agents/hera' &&
        (init as RequestInit).method === 'PUT',
    );
    expect(agentPush).toBeTruthy();
    const body = JSON.parse((agentPush![1] as RequestInit).body as string);
    expect(body.skill_ids).toEqual([]);
  });

  it('update() re-activating a skill re-includes it in the agent push', async () => {
    seedAgent(db, 'hera');
    const created = await service.create(promptInput);
    await service.assign('hera', created.id);
    await service.update(created.id, { active: false });
    fetchMock.mockClear();

    await service.update(created.id, { active: true });

    const agentPush = fetchMock.mock.calls.find(
      ([url, init]) =>
        (url as string) === 'http://localhost:8080/v1/agents/hera' &&
        (init as RequestInit).method === 'PUT',
    );
    const body = JSON.parse((agentPush![1] as RequestInit).body as string);
    expect(body.skill_ids).toEqual([created.id]);
  });

  it('update() throws NotFoundException for an unknown id', async () => {
    await expect(service.update('does-not-exist', { name: 'x' })).rejects.toThrow(
      NotFoundException,
    );
  });

  it('update() rejects clearing content on a type=prompt skill', async () => {
    const created = await service.create(promptInput);
    await expect(service.update(created.id, { content: '' })).rejects.toThrow(
      BadRequestException,
    );
  });

  it('remove() deletes the skill and syncs the deletion', async () => {
    const created = await service.create(promptInput);
    fetchMock.mockClear();

    await service.remove(created.id);

    expect(service.list()).toHaveLength(0);
    expect(fetchMock).toHaveBeenCalledWith(
      `http://localhost:8080/v1/skills/${created.id}`,
      expect.objectContaining({ method: 'DELETE' }),
    );
  });

  it('remove() also clears any agent_skills assignments for that skill', async () => {
    seedAgent(db, 'hera');
    const created = await service.create(promptInput);
    await service.assign('hera', created.id);

    await service.remove(created.id);

    expect(service.listForAgent('hera')).toHaveLength(0);
  });

  it('assign()/listForAgent()/unassign() round-trip', async () => {
    seedAgent(db, 'hera');
    const created = await service.create(promptInput);

    await service.assign('hera', created.id);
    expect(service.listForAgent('hera')).toHaveLength(1);
    expect(service.listForAgent('hera')[0].id).toBe(created.id);

    await service.unassign('hera', created.id);
    expect(service.listForAgent('hera')).toHaveLength(0);
  });

  it('assign() is idempotent', async () => {
    seedAgent(db, 'hera');
    const created = await service.create(promptInput);

    await service.assign('hera', created.id);
    await service.assign('hera', created.id);

    expect(service.listForAgent('hera')).toHaveLength(1);
  });

  // --- Amadeus#27 6a-4: change log ---

  it('records skills and agent_skills changes, including the delete cascade', async () => {
    seedAgent(db, 'hera');
    const created = await service.create(promptInput);
    await service.update(created.id, { description: 'new' });
    await service.assign('hera', created.id);
    await service.remove(created.id);

    expect(events.since(0).events.map((e) => [e.collection, e.entity_id, e.kind])).toEqual([
      ['skills', created.id, 'created'],
      ['skills', created.id, 'updated'],
      ['agent_skills', `hera:${created.id}`, 'created'],
      ['agent_skills', `hera:${created.id}`, 'deleted'],
      ['skills', created.id, 'deleted'],
    ]);
  });

  it('a repeated assign or a no-op unassign records nothing', async () => {
    seedAgent(db, 'hera');
    const created = await service.create(promptInput);
    await service.assign('hera', created.id);
    const after = events.head();

    await service.assign('hera', created.id);
    await service.unassign('hera', 'never-assigned');

    expect(events.head()).toBe(after);
  });

  it('assign() throws NotFoundException for an unknown skill', async () => {
    seedAgent(db, 'hera');
    await expect(service.assign('hera', 'does-not-exist')).rejects.toThrow(
      NotFoundException,
    );
  });

  it('assign() throws NotFoundException for an unknown agent', async () => {
    const created = await service.create(promptInput);
    await expect(service.assign('does-not-exist', created.id)).rejects.toThrow(
      NotFoundException,
    );
  });

  it('assign() pushes the agent skill_ids sync to the gateway', async () => {
    seedAgent(db, 'hera');
    const created = await service.create(promptInput);
    fetchMock.mockClear();

    await service.assign('hera', created.id);

    const call = fetchMock.mock.calls.find(
      ([url, init]) =>
        (url as string) === 'http://localhost:8080/v1/agents/hera' &&
        (init as RequestInit)?.method === 'PUT',
    );
    expect(call).toBeTruthy();
    const body = JSON.parse((call![1] as RequestInit).body as string);
    expect(body.skill_ids).toEqual([created.id]);
  });

  it('create() still succeeds when the gateway sync fails (DB is the source of truth)', async () => {
    fetchMock.mockRejectedValue(new Error('gateway unreachable'));

    const view = await service.create(promptInput);

    expect(view.gateway_synced).toBe(false);
    expect(service.list()).toHaveLength(1);
  });

  // --- AC8: MCP secrets never land as plaintext in the DB/API response ---

  it('create() redacts a raw env secret to a $SECRET: placeholder in the stored/returned connection', async () => {
    const view = await service.create({
      ...mcpInput,
      connection: {
        transport: 'stdio',
        command: 'npx',
        args: ['-y', 'x'],
        env: { API_KEY: 'sk-real-secret-value' },
      },
    });

    expect(view.connection).toEqual({
      transport: 'stdio',
      command: 'npx',
      args: ['-y', 'x'],
      env: { API_KEY: '$SECRET:API_KEY' },
    });
    // Direct row read - the raw secret must not appear anywhere in the DB.
    const raw = service.get(view.id);
    expect(JSON.stringify(raw)).not.toContain('sk-real-secret-value');
  });

  it('create() writes the real secret to a 0600 file under the secrets dir', async () => {
    const view = await service.create({
      ...mcpInput,
      connection: {
        transport: 'stdio',
        command: 'npx',
        args: [],
        env: { API_KEY: 'sk-real-secret-value' },
      },
    });

    const path = join(secretsDir, `skill-${view.id}-API_KEY.txt`);
    expect(readFileSync(path, 'utf8')).toBe('sk-real-secret-value');
  });

  it('the gateway push body carries the resolved real secret, not the placeholder', async () => {
    await service.create({
      ...mcpInput,
      connection: {
        transport: 'stdio',
        command: 'npx',
        args: [],
        env: { API_KEY: 'sk-real-secret-value' },
      },
    });

    const pushedBody = JSON.parse(fetchMock.mock.calls[0][1].body);
    expect(pushedBody.connection.env.API_KEY).toBe('sk-real-secret-value');
  });

  it('update() re-sending the placeholder unchanged does not overwrite the real secret file', async () => {
    const created = await service.create({
      ...mcpInput,
      connection: {
        transport: 'stdio',
        command: 'npx',
        args: [],
        env: { API_KEY: 'sk-real-secret-value' },
      },
    });

    // Frontend round-trip: GET returned the placeholder, PUT sends it back
    // unchanged alongside an unrelated field edit.
    await service.update(created.id, {
      description: 'updated description',
      connection: created.connection as object,
    });

    const path = join(secretsDir, `skill-${created.id}-API_KEY.txt`);
    expect(readFileSync(path, 'utf8')).toBe('sk-real-secret-value');
  });

  it('remove() deletes the skill secret files', async () => {
    const created = await service.create({
      ...mcpInput,
      connection: {
        transport: 'stdio',
        command: 'npx',
        args: [],
        env: { API_KEY: 'sk-real-secret-value' },
      },
    });
    const path = join(secretsDir, `skill-${created.id}-API_KEY.txt`);
    expect(() => readFileSync(path, 'utf8')).not.toThrow();

    await service.remove(created.id);

    expect(() => readFileSync(path, 'utf8')).toThrow();
  });

  it('create() redacts an http bearer_token_env value', async () => {
    const view = await service.create({
      name: 'HTTP MCP',
      description: 'd',
      type: 'mcp',
      source: 'authored',
      connection: {
        transport: 'http',
        url: 'https://example.com',
        bearer_token_env: 'raw-bearer-token',
      },
    });

    expect((view.connection as { bearer_token_env: string }).bearer_token_env).toBe(
      '$SECRET:bearer_token',
    );
    const path = join(secretsDir, `skill-${view.id}-bearer_token.txt`);
    expect(readFileSync(path, 'utf8')).toBe('raw-bearer-token');
  });

  const validPolicy = {
    version: 1 as const,
    revision: 'r1',
    servers: {
      github: {
        default: { effect: 'unknown' as const, approval: 'prompt' as const },
        tools: {
          get_file_contents: { effect: 'read' as const, approval: 'auto' as const },
          create_or_update_file: { effect: 'write' as const, approval: 'prompt' as const },
        },
      },
    },
  };

  it('create() accepts a valid mcp_policy and round-trips it through view and gateway push', async () => {
    const view = await service.create({ ...mcpInput, mcp_policy: validPolicy });

    expect(view.mcp_policy).toEqual(validPolicy);
    const pushedBody = JSON.parse(fetchMock.mock.calls[0][1].body);
    expect(pushedBody.mcp_policy).toEqual(validPolicy);
  });

  it('create() rejects mcp_policy on a type=prompt skill', async () => {
    await expect(
      service.create({ ...promptInput, mcp_policy: validPolicy }),
    ).rejects.toThrow(BadRequestException);
  });

  it('create() rejects an unknown mcp_policy field', async () => {
    await expect(
      service.create({
        ...mcpInput,
        mcp_policy: { ...validPolicy, extra: true },
      }),
    ).rejects.toThrow(BadRequestException);
  });

  it('create() rejects a server default of effect=read + approval=auto (no read-all wildcard)', async () => {
    await expect(
      service.create({
        ...mcpInput,
        mcp_policy: {
          version: 1,
          revision: 'r1',
          servers: {
            github: { default: { effect: 'read', approval: 'auto' } },
          },
        },
      }),
    ).rejects.toThrow(BadRequestException);
  });

  it('create() rejects approval=auto on a non-read tool', async () => {
    await expect(
      service.create({
        ...mcpInput,
        mcp_policy: {
          version: 1,
          revision: 'r1',
          servers: {
            github: {
              default: { effect: 'unknown', approval: 'prompt' },
              tools: { push_files: { effect: 'write', approval: 'auto' } },
            },
          },
        },
      }),
    ).rejects.toThrow(BadRequestException);
  });

  it('update() validates and persists a new mcp_policy', async () => {
    const created = await service.create(mcpInput);
    const updated = await service.update(created.id, { mcp_policy: validPolicy });
    expect(updated.mcp_policy).toEqual(validPolicy);
  });

  it('update() rejects mcp_policy left set after switching type away from mcp', async () => {
    const created = await service.create({ ...mcpInput, mcp_policy: validPolicy });
    await expect(
      service.update(created.id, { type: 'prompt', content: '# x' }),
    ).rejects.toThrow(BadRequestException);
  });

  it('update() clearing mcp_policy to null succeeds', async () => {
    const created = await service.create({ ...mcpInput, mcp_policy: validPolicy });
    const updated = await service.update(created.id, { mcp_policy: null });
    expect(updated.mcp_policy).toBeNull();
  });
});

function seedAgent(db: DrizzleDb, id: string): void {
  const now = new Date();
  db.insert(agents)
    .values({
      id,
      name: id,
      persona: 'p',
      task: 't',
      brand: 'claude',
      gateway_synced: false,
      created_at: now,
      updated_at: now,
    })
    .run();
}
