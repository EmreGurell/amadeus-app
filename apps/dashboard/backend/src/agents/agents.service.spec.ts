import { BadRequestException, ConflictException, NotFoundException } from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import { SkillSecretsService } from '../skills/skill-secrets.service';
import { SkillsService } from '../skills/skills.service';
import { EventsService } from '../events/events.service';
import { AgentsService } from './agents.service';

describe('AgentsService', () => {
  let db: DrizzleDb;
  let service: AgentsService;
  let fetchMock: jest.Mock;
  let events: EventsService;

  beforeEach(() => {
    db = createDb(':memory:'); // fresh, unseeded schema per test
    events = new EventsService(db);
    service = new AgentsService(db, events);
    fetchMock = jest.fn().mockResolvedValue({ ok: true, status: 200 });
    global.fetch = fetchMock as unknown as typeof fetch;
    delete process.env.AMADEUS_GATEWAY_URL;
    delete process.env.AMADEUS_GATEWAY_TOKEN;
  });

  it('M10105 distinguishes explicit delegation off from an unconfigured legacy agent', async () => {
    await service.create({ id: 'legacy', name: 'Legacy', persona: 'p', task: 't', brand: 'claude' });
    expect(JSON.parse(fetchMock.mock.calls.at(-1)![1].body).delegation_configured).toBe(false);
    await service.update('legacy', { delegation_enabled: false });
    expect(JSON.parse(fetchMock.mock.calls.at(-1)![1].body)).toMatchObject({ delegation_configured: true, delegation_enabled: false, delegation_allowed_agents: [] });
    await service.update('legacy', { name: 'Renamed' });
    await service.pushSkillsSync('legacy');
    expect(JSON.parse(fetchMock.mock.calls.at(-1)![1].body).delegation_configured).toBe(true);
    await service.create({ id: 'off', name: 'Off', persona: 'p', task: 't', brand: 'claude', delegation_enabled: false, delegation_allowed_agents: [] });
    expect(JSON.parse(fetchMock.mock.calls.at(-1)![1].body).delegation_configured).toBe(true);
  });

  it('list() returns an empty array on a fresh database', () => {
    expect(service.list()).toEqual([]);
  });

  it('defaults approval_mode to ask and syncs the default', async () => {
    const view = await service.create({ id: 'coder', name: 'Coder', persona: 'p', task: 't', brand: 'claude' });
    expect(view.approval_mode).toBe('ask');
    expect(service.get('coder').approval_mode).toBe('ask');
    expect(JSON.parse(fetchMock.mock.calls[0][1].body).approval_mode).toBe('ask');
  });

  it.each(['ask', 'auto_risky', 'full_auto'])('persists %s across partial PUT and skill sync', async (mode) => {
    await service.create({ id: 'coder', name: 'Coder', persona: 'p', task: 't', brand: 'claude' });
    expect((await service.update('coder', { approval_mode: mode })).approval_mode).toBe(mode);
    expect((await service.update('coder', { name: 'Renamed' })).approval_mode).toBe(mode);
    await service.pushSkillsSync('coder');
    expect(service.list()[0].approval_mode).toBe(mode);
    expect(JSON.parse(fetchMock.mock.calls.at(-1)![1].body).approval_mode).toBe(mode);
  });

  it('rejects an invalid approval_mode with Turkish 400 before writing or syncing', async () => {
    await expect(service.create({ id: 'bad', name: 'Bad', persona: 'p', task: 't', brand: 'claude', approval_mode: 'automatic' }))
      .rejects.toThrow('approval_mode geçersiz');
    expect(fetchMock).not.toHaveBeenCalled();
    await service.create({ id: 'coder', name: 'Coder', persona: 'p', task: 't', brand: 'claude', approval_mode: 'auto_risky' });
    fetchMock.mockClear();
    const failure = service.update('coder', { approval_mode: 'invalid' });
    await expect(failure).rejects.toMatchObject({ status: 400 });
    expect(service.get('coder').approval_mode).toBe('auto_risky');
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('normalizes an empty approval_mode to ask', async () => {
    const view = await service.create({ id: 'coder', name: 'Coder', persona: 'p', task: 't', brand: 'claude', approval_mode: '' });
    expect(view.approval_mode).toBe('ask');
    await service.update('coder', { approval_mode: 'full_auto' });
    expect((await service.update('coder', { approval_mode: '' })).approval_mode).toBe('ask');
  });

  it('create() inserts an agent, syncs to the gateway, and returns it', async () => {
    const view = await service.create({
      id: 'sage',
      name: 'Sage',
      persona: 'calm planner',
      task: 'CEO',
      brand: 'claude',
      extra_args: ['--model', 'opus'],
    });

    expect(view.id).toBe('sage');
    expect(view.extra_args).toEqual(['--model', 'opus']);
    expect(view.gateway_synced).toBe(true);
    expect(service.list()).toHaveLength(1);

    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/agents',
      expect.objectContaining({ method: 'POST' }),
    );
  });

  it('create() strips legacy Claude permission args for Codex and preserves their write access meaning', async () => {
    const view = await service.create({
      id: 'codex-writer',
      name: 'Codex Writer',
      persona: 'p',
      task: 't',
      brand: 'codex',
      extra_args: ['--model', 'gpt', '--permission-mode', 'acceptEdits', '--trace'],
    });

    expect(view.extra_args).toEqual(['--model', 'gpt', '--trace']);
    expect(view.filesystem_access).toBe('workspace_rw');
    const body = JSON.parse((fetchMock.mock.calls[0][1] as { body: string }).body);
    expect(body.extra_args).toEqual(['--model', 'gpt', '--trace']);
    expect(body.filesystem_access).toBe('workspace_rw');
  });

  it('create() removes the legacy default mode but preserves explicit access and Claude args', async () => {
    const codex = await service.create({
      id: 'codex-readonly',
      name: 'Codex Readonly',
      persona: 'p',
      task: 't',
      brand: 'codex',
      extra_args: ['--permission-mode', 'default', '--trace'],
      filesystem_access: 'workspace_rw',
    });
    const claude = await service.create({
      id: 'claude-agent',
      name: 'Claude Agent',
      persona: 'p',
      task: 't',
      brand: 'claude',
      extra_args: ['--permission-mode', 'acceptEdits'],
    });

    expect(codex.extra_args).toEqual(['--trace']);
    expect(codex.filesystem_access).toBe('workspace_rw');
    expect(claude.extra_args).toEqual(['--permission-mode', 'acceptEdits']);
    expect(claude.filesystem_access).toBeNull();
  });

  it('update() normalizes incoming legacy args and fills an unset filesystem access', async () => {
    await service.create({ id: 'codex-agent', name: 'Codex', persona: 'p', task: 't', brand: 'codex' });

    const updated = await service.update('codex-agent', {
      extra_args: ['--permission-mode', 'acceptEdits', '--model', 'gpt'],
    });

    expect(updated.extra_args).toEqual(['--model', 'gpt']);
    expect(updated.filesystem_access).toBe('workspace_rw');
    const body = JSON.parse((fetchMock.mock.calls[1][1] as { body: string }).body);
    expect(body.extra_args).toEqual(['--model', 'gpt']);
    expect(body.filesystem_access).toBe('workspace_rw');
  });

  it('create() rejects a missing/blank required field', async () => {
    await expect(
      service.create({ id: '', name: 'X', persona: 'p', task: 't', brand: 'claude' }),
    ).rejects.toThrow(BadRequestException);
    expect(service.list()).toHaveLength(0);
  });

  it('create() rejects reserved brand namespace IDs and IDs containing tildes before writing or syncing', async () => {
    for (const id of ['brand:codex', '~brand-codex', 'cod~er']) {
      await expect(
        service.create({ id, name: 'Collision', persona: 'p', task: 't', brand: 'codex' }),
      ).rejects.toThrow(BadRequestException);
    }

    expect(service.list()).toHaveLength(0);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('create() rejects a duplicate id without calling the gateway', async () => {
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    fetchMock.mockClear();

    await expect(
      service.create({ id: 'sage', name: 'Sage 2', persona: 'p', task: 't', brand: 'claude' }),
    ).rejects.toThrow(ConflictException);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('create() still succeeds when the gateway sync fails (DB is the source of truth)', async () => {
    fetchMock.mockRejectedValue(new Error('gateway unreachable'));

    const view = await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });

    expect(view.gateway_synced).toBe(false);
    expect(service.list()).toHaveLength(1);
  });

  it('create() treats a 409 from the gateway as already-synced', async () => {
    fetchMock.mockResolvedValue({ ok: false, status: 409 });

    const view = await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });

    expect(view.gateway_synced).toBe(true);
  });

  it('update() patches fields, syncs to the gateway, and returns the new view', async () => {
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    fetchMock.mockClear();

    const updated = await service.update('sage', { name: 'Sage Renamed' });

    expect(updated.name).toBe('Sage Renamed');
    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/agents/sage',
      expect.objectContaining({ method: 'PUT' }),
    );
  });

  it('update() throws NotFoundException for an unknown id', async () => {
    await expect(service.update('does-not-exist', { name: 'X' })).rejects.toThrow(NotFoundException);
  });

  it('update() rejects reserved brand namespace IDs and IDs containing tildes before looking up or syncing', async () => {
    for (const id of ['brand:codex', '~brand-codex', 'cod~er']) {
      await expect(service.update(id, { name: 'Collision' })).rejects.toThrow(BadRequestException);
    }
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('remove() deletes the agent and syncs the deletion to the gateway', async () => {
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    fetchMock.mockClear();

    await service.remove('sage');

    expect(service.list()).toHaveLength(0);
    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/agents/sage',
      expect.objectContaining({ method: 'DELETE' }),
    );
  });

  it('remove() throws NotFoundException for an unknown id', async () => {
    await expect(service.remove('does-not-exist')).rejects.toThrow(NotFoundException);
  });

  it('list() and get() persist gateway_synced=false after a failed sync, not just the write response', async () => {
    fetchMock.mockRejectedValue(new Error('gateway unreachable'));
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });

    expect(service.list()[0].gateway_synced).toBe(false);
    expect(service.get('sage').gateway_synced).toBe(false);
  });

  it('list() and get() reflect gateway_synced flipping to true on a later successful update', async () => {
    fetchMock.mockRejectedValueOnce(new Error('gateway unreachable'));
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    expect(service.get('sage').gateway_synced).toBe(false);

    fetchMock.mockResolvedValue({ ok: true, status: 200 });
    await service.update('sage', { name: 'Sage v2' });

    expect(service.list()[0].gateway_synced).toBe(true);
    expect(service.get('sage').gateway_synced).toBe(true);
  });

  // --- Amadeus#27 6a-4: every write shows up in the change log ---

  it('create/update/remove each record one agents event', async () => {
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    await service.update('sage', { name: 'Sage v2' });
    await service.remove('sage');

    expect(events.since(0).events.map((e) => [e.collection, e.entity_id, e.kind])).toEqual([
      ['agents', 'sage', 'created'],
      ['agents', 'sage', 'updated'],
      ['agents', 'sage', 'deleted'],
    ]);
  });

  it('an unreachable gateway still records the change (the DB write happened)', async () => {
    fetchMock.mockRejectedValue(new Error('gateway unreachable'));
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    expect(events.since(0).events).toHaveLength(1);
  });

  it('a rejected write records nothing', async () => {
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    const after = events.head();
    await expect(
      service.create({ id: 'sage', name: 'Dup', persona: 'p', task: 't', brand: 'claude' }),
    ).rejects.toThrow(ConflictException);
    await expect(service.update('missing', { name: 'x' })).rejects.toThrow(NotFoundException);
    expect(events.head()).toBe(after);
  });

  // --- Amadeus#13: skill_ids is a live join, not a stored column ---

  it('create() returns an empty skill_ids (no assignments exist yet)', async () => {
    const view = await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    expect(view.skill_ids).toEqual([]);
  });

  it('get()/list() reflect a skill assigned via SkillsService', async () => {
    const skillsService = new SkillsService(db, new SkillSecretsService(), service, events);
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    const skill = await skillsService.create({
      name: 'Test Skill', description: 'd', type: 'prompt', source: 'authored', content: '# x',
    });

    await skillsService.assign('sage', skill.id);

    expect(service.get('sage').skill_ids).toEqual([skill.id]);
    expect(service.list()[0].skill_ids).toEqual([skill.id]);
  });

  it('list() scopes skill_ids per agent (no cross-agent leakage)', async () => {
    const skillsService = new SkillsService(db, new SkillSecretsService(), service, events);
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    await service.create({ id: 'hera', name: 'Hera', persona: 'p', task: 't', brand: 'claude' });
    const skill = await skillsService.create({
      name: 'Test Skill', description: 'd', type: 'prompt', source: 'authored', content: '# x',
    });
    await skillsService.assign('sage', skill.id);

    const byId = Object.fromEntries(service.list().map((a) => [a.id, a.skill_ids]));
    expect(byId.sage).toEqual([skill.id]);
    expect(byId.hera).toEqual([]);
  });

  it('unassign() is reflected on the next get()', async () => {
    const skillsService = new SkillsService(db, new SkillSecretsService(), service, events);
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    const skill = await skillsService.create({
      name: 'Test Skill', description: 'd', type: 'prompt', source: 'authored', content: '# x',
    });
    await skillsService.assign('sage', skill.id);
    expect(service.get('sage').skill_ids).toEqual([skill.id]);

    await skillsService.unassign('sage', skill.id);

    expect(service.get('sage').skill_ids).toEqual([]);
  });

  it('update() re-sends existing skill_ids in the gateway push body (does not regress them to empty)', async () => {
    const skillsService = new SkillsService(db, new SkillSecretsService(), service, events);
    await service.create({ id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'claude' });
    const skill = await skillsService.create({
      name: 'Test Skill', description: 'd', type: 'prompt', source: 'authored', content: '# x',
    });
    await skillsService.assign('sage', skill.id);
    fetchMock.mockClear();

    await service.update('sage', { name: 'Sage Renamed' });

    const call = fetchMock.mock.calls[0];
    const body = JSON.parse((call[1] as { body: string }).body);
    expect(body.skill_ids).toEqual([skill.id]);
  });

  // Regression test for a real bug (Amadeus#20, 2026-09-01): account_id/
  // allow_local_fallback were agents.yaml-only until now, never round-tripped
  // through this service or the gateway push body - an update that only
  // touched an unrelated field (like name here) would have silently dropped
  // them at the gateway (internal/httpapi's handler used to rebuild
  // agents.Agent from just the fields it knew about).
  it('update() re-sends existing account_id/allow_local_fallback (does not regress them)', async () => {
    await service.create({
      id: 'crook',
      name: 'Crook',
      persona: 'p',
      task: 'Commit işleri',
      brand: 'ollama',
      account_id: 'ollama-qwen3-8b',
      allow_local_fallback: true,
    });
    fetchMock.mockClear();

    const updated = await service.update('crook', { name: 'Crook Renamed' });

    expect(updated.account_id).toBe('ollama-qwen3-8b');
    expect(updated.allow_local_fallback).toBe(true);

    const call = fetchMock.mock.calls[0];
    const body = JSON.parse((call[1] as { body: string }).body);
    expect(body.account_id).toBe('ollama-qwen3-8b');
    expect(body.allow_local_fallback).toBe(true);
  });

  // Agent screen redesign (2026-09-11): agent_type/filesystem_access/
  // workspace_mode/delegation_*/memory_*/secret_ids round-trip the same way
  // engine/skill_ids already do above.
  it('create() persists and returns the new policy fields', async () => {
    const view = await service.create({
      id: 'architect',
      name: 'Architect',
      persona: 'p',
      task: 'system design',
      brand: 'claude',
      agent_type: 'specialist',
      filesystem_access: 'read_only',
      workspace_mode: 'isolated_worktree',
      delegation_enabled: true,
      delegation_allowed_agents: ['coder', 'reviewer'],
      memory_read_scopes: ['project', 'decisions'],
      memory_write_policy: 'propose',
      secret_ids: ['GITHUB_TOKEN'],
    });

    expect(view.agent_type).toBe('specialist');
    expect(view.filesystem_access).toBe('read_only');
    expect(view.workspace_mode).toBe('isolated_worktree');
    expect(view.delegation_enabled).toBe(true);
    expect(view.delegation_allowed_agents).toEqual(['coder', 'reviewer']);
    expect(view.memory_read_scopes).toEqual(['project', 'decisions']);
    expect(view.memory_write_policy).toBe('propose');
    expect(view.secret_ids).toEqual(['GITHUB_TOKEN']);

    const body = JSON.parse((fetchMock.mock.calls[0][1] as { body: string }).body);
    expect(body.agent_type).toBe('specialist');
    expect(body.delegation_allowed_agents).toEqual(['coder', 'reviewer']);
    expect(body.secret_ids).toEqual(['GITHUB_TOKEN']);
  });

  it('create() rejects an invalid filesystem_access', async () => {
    await expect(
      service.create({
        id: 'bad',
        name: 'Bad',
        persona: 'p',
        task: 't',
        brand: 'claude',
        filesystem_access: 'sudo',
      }),
    ).rejects.toThrow(BadRequestException);
    expect(service.list()).toHaveLength(0);
  });

  it('update() re-sends existing policy fields (does not regress them)', async () => {
    await service.create({
      id: 'architect',
      name: 'Architect',
      persona: 'p',
      task: 't',
      brand: 'claude',
      agent_type: 'specialist',
      delegation_enabled: true,
      delegation_allowed_agents: ['coder'],
    });
    fetchMock.mockClear();

    const updated = await service.update('architect', { name: 'Architect Renamed' });

    expect(updated.agent_type).toBe('specialist');
    expect(updated.delegation_enabled).toBe(true);
    expect(updated.delegation_allowed_agents).toEqual(['coder']);

    const body = JSON.parse((fetchMock.mock.calls[0][1] as { body: string }).body);
    expect(body.agent_type).toBe('specialist');
    expect(body.delegation_allowed_agents).toEqual(['coder']);
  });

  // Pass 3 (agent screen, 2026-09-11): disabled/model/delegation_max_depth/
  // timeout_seconds/max_turns round-trip the same way the Pass 1 fields do
  // above - disabled is the one field here whose default matters: omitted on
  // create, it must come back false (an agent is active unless someone
  // explicitly turns it off), matching internal/agents.Agent's zero-value
  // contract on the Go side.
  it('create() defaults disabled to false and persists/returns the new Pass 3 fields', async () => {
    const view = await service.create({
      id: 'reviewer',
      name: 'Reviewer',
      persona: 'p',
      task: 'review diffs',
      brand: 'claude',
      model: 'opus',
      delegation_max_depth: 2,
      timeout_seconds: 900,
      max_turns: 40,
    });

    expect(view.disabled).toBe(false);
    expect(view.model).toBe('opus');
    expect(view.delegation_max_depth).toBe(2);
    expect(view.timeout_seconds).toBe(900);
    expect(view.max_turns).toBe(40);

    const body = JSON.parse((fetchMock.mock.calls[0][1] as { body: string }).body);
    expect(body.disabled).toBe(false);
    expect(body.model).toBe('opus');
    expect(body.delegation_max_depth).toBe(2);
  });

  it('update() can disable an agent, and re-sends disabled=true on an unrelated later update', async () => {
    await service.create({ id: 'reviewer', name: 'Reviewer', persona: 'p', task: 't', brand: 'claude' });
    fetchMock.mockClear();

    const disabled = await service.update('reviewer', { disabled: true });
    expect(disabled.disabled).toBe(true);
    let body = JSON.parse((fetchMock.mock.calls[0][1] as { body: string }).body);
    expect(body.disabled).toBe(true);

    fetchMock.mockClear();
    const renamed = await service.update('reviewer', { name: 'Reviewer Renamed' });
    expect(renamed.disabled).toBe(true);
    body = JSON.parse((fetchMock.mock.calls[0][1] as { body: string }).body);
    expect(body.disabled).toBe(true);
  });
});
