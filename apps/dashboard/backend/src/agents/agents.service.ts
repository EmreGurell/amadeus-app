import {
  BadRequestException,
  ConflictException,
  Inject,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { and, eq } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import {
  agentAvatars,
  agentSkills,
  agents,
  skills,
  type AgentRow,
} from '../db/schema';
import { validateAvatarInput, type PutAvatarInput } from './agent-avatar';
import { normalizeLegacyClaudePermissionArgs } from './agent-args';
import { EventsService } from '../events/events.service';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';

// The engine modes the gateway understands (Amadeus#20). Mirrors
// agents.EngineMode in Go; the two must stay in step. Empty/null means
// "derive from the serving account", which is what every agent created before
// Amadeus#20 is.
const VALID_ENGINES = new Set(['cli', 'native', 'bridge']);
const VALID_APPROVAL_MODES = new Set(['ask', 'auto_risky', 'full_auto']);
const DEFAULT_APPROVAL_MODE = 'ask';
// Mirrors internal/agents.Valid* on the Go side (agent screen redesign,
// 2026-09-11) - kept as the same kind of Set so a typo is rejected here
// rather than surfacing later as an agent that silently keeps its old value.
const VALID_AGENT_TYPES = new Set(['orchestrator', 'specialist', 'worker', 'utility']);
const VALID_FILESYSTEM_ACCESS = new Set(['none', 'read_only', 'workspace_rw', 'full']);
const VALID_WORKSPACE_MODES = new Set(['none', 'shared', 'isolated_worktree', 'temporary', 'read_only']);
const VALID_MEMORY_WRITE_POLICIES = new Set(['none', 'propose', 'direct']);
const RESERVED_AGENT_ID_PREFIX = 'brand:';
const RESERVED_AGENT_ID_SEPARATOR = '~';

export interface CreateAgentInput {
  id: string;
  name: string;
  persona: string;
  task: string;
  brand: string;
  account_id?: string | null;
  extra_args?: string[];
  allow_local_fallback?: boolean;
  engine?: string | null;
  approval_mode?: string | null;
  // agent_type/filesystem_access/workspace_mode/delegation_*/memory_*/
  // secret_ids (agent screen redesign, 2026-09-11): persisted preferences
  // only - see internal/agents.Agent's doc comments for what, if anything,
  // currently reads each one on the gateway side.
  agent_type?: string | null;
  filesystem_access?: string | null;
  workspace_mode?: string | null;
  delegation_enabled?: boolean;
  delegation_allowed_agents?: string[];
  memory_read_scopes?: string[];
  memory_write_policy?: string | null;
  // H4.1c: enforced by the gateway (the shared memory layer is kept away
  // from the agent's sessions). Boolean only; absent keeps the stored value
  // (false for a new agent).
  memory_isolated?: boolean;
  secret_ids?: string[];
  // disabled/model/delegation_max_depth/timeout_seconds/max_turns (agent
  // screen Pass 3, 2026-09-11). disabled and model are the two fields in
  // this whole interface the gateway actually enforces - see schema.ts's
  // own note on the `disabled` column for why it isn't named `enabled`.
  disabled?: boolean;
  model?: string | null;
  delegation_max_depth?: number | null;
  timeout_seconds?: number | null;
  max_turns?: number | null;
}

export type UpdateAgentInput = Partial<Omit<CreateAgentInput, 'id'>>;

// AgentView is what the API always returns (list/get/create/update alike):
// extra_args parsed back to an array (the DB stores it JSON-encoded), and
// gateway_synced read from the persisted column so a row whose last push to
// the gateway failed keeps showing that on GET /agents too, not just on the
// write response - the frontend's "senkron bekliyor" badge (spec's Edge
// Cases section, Amadeus#9/issue #9) needs it there. gateway_synced is
// informational only: the DB write is never rolled back on a sync failure.
// skill_ids (Amadeus#13) is NOT a column on the agents row - it's a live
// join against agent_skills, always freshly computed (never denormalized
// onto AgentRow), since SkillsService.assign/unassign are the only writers
// of that table and this service must reflect their state on every read.
export interface AgentView {
  id: string;
  name: string;
  persona: string;
  task: string;
  brand: string;
  account_id: string | null;
  extra_args: string[];
  allow_local_fallback: boolean;
  engine: string | null;
  approval_mode: string;
  skill_ids: string[];
  agent_type: string | null;
  filesystem_access: string | null;
  workspace_mode: string | null;
  delegation_enabled: boolean;
  delegation_allowed_agents: string[];
  memory_read_scopes: string[];
  memory_write_policy: string | null;
  memory_isolated: boolean;
  secret_ids: string[];
  disabled: boolean;
  model: string | null;
  delegation_max_depth: number | null;
  timeout_seconds: number | null;
  max_turns: number | null;
  created_at: Date;
  updated_at: Date;
  gateway_synced: boolean;
  // M12: first 16 hex of sha256(avatar PNG), or null when the agent has no
  // stored avatar. Clients use it as a cache key for GET /agents/:id/avatar.
  avatar_rev: string | null;
}

// AVATAR_REV_COLUMNS is the only projection list()/get() read from
// agent_avatars - never the image blob, so listing agents stays cheap no
// matter how many avatars are stored.
export const AVATAR_REV_COLUMNS = {
  agent_id: agentAvatars.agent_id,
  rev: agentAvatars.rev,
};

export interface AvatarImage {
  image: Buffer;
  rev: string;
}

const REQUIRED_FIELDS: (keyof Omit<CreateAgentInput, 'extra_args'>)[] = [
  'id',
  'name',
  'persona',
  'task',
  'brand',
];

function assertNonEmptyString(value: unknown, field: string): void {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException(`${field} boş olamaz`);
  }
}

function assertAgentIDNotReserved(id: string): void {
  if (id.startsWith(RESERVED_AGENT_ID_PREFIX) || id.includes(RESERVED_AGENT_ID_SEPARATOR)) {
    throw new BadRequestException(`id "${id}" brand: öneki ve ~ karakteri için ayrılmıştır`);
  }
}

// validatePolicyEnums checks the four new enum fields (agent screen redesign,
// 2026-09-11) the same way engine already is above - shared by create/update
// since both accept the same optional, possibly-empty-string shape.
function validatePolicyEnums(input: {
  approval_mode?: string | null;
  agent_type?: string | null;
  filesystem_access?: string | null;
  workspace_mode?: string | null;
  memory_write_policy?: string | null;
}): void {
  if (input.approval_mode != null && input.approval_mode !== '' && !VALID_APPROVAL_MODES.has(input.approval_mode)) {
    throw new BadRequestException('approval_mode geçersiz - ask, auto_risky veya full_auto olmalı');
  }
  if (input.agent_type != null && input.agent_type !== '' && !VALID_AGENT_TYPES.has(input.agent_type)) {
    throw new BadRequestException(
      `agent_type "${input.agent_type}" geçersiz - orchestrator, specialist, worker veya utility olmalı`,
    );
  }
  if (
    input.filesystem_access != null &&
    input.filesystem_access !== '' &&
    !VALID_FILESYSTEM_ACCESS.has(input.filesystem_access)
  ) {
    throw new BadRequestException(
      `filesystem_access "${input.filesystem_access}" geçersiz - none, read_only, workspace_rw veya full olmalı`,
    );
  }
  if (
    input.workspace_mode != null &&
    input.workspace_mode !== '' &&
    !VALID_WORKSPACE_MODES.has(input.workspace_mode)
  ) {
    throw new BadRequestException(
      `workspace_mode "${input.workspace_mode}" geçersiz - shared, isolated_worktree, temporary veya read_only olmalı`,
    );
  }
  if (
    input.memory_write_policy != null &&
    input.memory_write_policy !== '' &&
    !VALID_MEMORY_WRITE_POLICIES.has(input.memory_write_policy)
  ) {
    throw new BadRequestException(
      `memory_write_policy "${input.memory_write_policy}" geçersiz - none, propose veya direct olmalı`,
    );
  }
}

// validateMemoryIsolated (H4.1c): a boolean or absent. null, a string such
// as "true", 0/1 are refused rather than coerced - a value the caller did
// not mean must not silently open or close the shared layer.
function validateMemoryIsolated(input: { memory_isolated?: unknown }): void {
  if (input.memory_isolated !== undefined && typeof input.memory_isolated !== 'boolean') {
    throw new BadRequestException('memory_isolated geçersiz - true veya false olmalı');
  }
}

function toView(
  row: AgentRow,
  skillIds: string[],
  avatarRev: string | null,
): AgentView {
  return {
    id: row.id,
    name: row.name,
    persona: row.persona,
    task: row.task,
    brand: row.brand,
    account_id: row.account_id,
    extra_args: row.extra_args ? (JSON.parse(row.extra_args) as string[]) : [],
    allow_local_fallback: row.allow_local_fallback,
    engine: row.engine,
    approval_mode: row.approval_mode || DEFAULT_APPROVAL_MODE,
    skill_ids: skillIds,
    agent_type: row.agent_type,
    filesystem_access: row.filesystem_access,
    workspace_mode: row.workspace_mode,
    delegation_enabled: row.delegation_enabled,
    delegation_allowed_agents: row.delegation_allowed_agents
      ? (JSON.parse(row.delegation_allowed_agents) as string[])
      : [],
    memory_read_scopes: row.memory_read_scopes ? (JSON.parse(row.memory_read_scopes) as string[]) : [],
    memory_write_policy: row.memory_write_policy,
    memory_isolated: row.memory_isolated,
    secret_ids: row.secret_ids ? (JSON.parse(row.secret_ids) as string[]) : [],
    disabled: row.disabled,
    model: row.model,
    delegation_max_depth: row.delegation_max_depth,
    timeout_seconds: row.timeout_seconds,
    max_turns: row.max_turns,
    created_at: row.created_at,
    updated_at: row.updated_at,
    gateway_synced: row.gateway_synced,
    avatar_rev: avatarRev,
  };
}

// policyGatewayFields builds the 8 new-field slice of a gateway push body
// (agent screen redesign, 2026-09-11) from a stored row. Pulled out because
// pushSkillsSync/create/update each re-send an agent's FULL current view to
// the gateway (never a partial patch - see pushSkillsSync's own doc comment
// on why), so all three need the identical mapping; a mismatch between them
// is exactly the kind of "PUT silently drops a field" bug Engine/SkillIDs
// already learned from.
function policyGatewayFields(row: AgentRow) {
  return {
    approval_mode: row.approval_mode || DEFAULT_APPROVAL_MODE,
    agent_type: row.agent_type ?? '',
    filesystem_access: row.filesystem_access ?? '',
    workspace_mode: row.workspace_mode ?? '',
    // NULL means no policy was saved; [] is an explicit empty target list.
    delegation_configured: row.delegation_enabled || row.delegation_allowed_agents !== null || (row.delegation_max_depth ?? 0) > 0,
    delegation_enabled: row.delegation_enabled,
    delegation_allowed_agents: row.delegation_allowed_agents
      ? (JSON.parse(row.delegation_allowed_agents) as string[])
      : [],
    memory_read_scopes: row.memory_read_scopes ? (JSON.parse(row.memory_read_scopes) as string[]) : [],
    memory_write_policy: row.memory_write_policy ?? '',
    // H4.1c: always sent, false included - the gateway's PUT is a full
    // replace, and an absent field would also read as false there.
    memory_isolated: row.memory_isolated,
    secret_ids: row.secret_ids ? (JSON.parse(row.secret_ids) as string[]) : [],
    disabled: row.disabled,
    model: row.model ?? '',
    delegation_max_depth: row.delegation_max_depth ?? 0,
    timeout_seconds: row.timeout_seconds ?? 0,
    max_turns: row.max_turns ?? 0,
  };
}

@Injectable()
export class AgentsService {
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly events: EventsService,
  ) {}

  list(): AgentView[] {
    const rows = this.db.select().from(agents).all();
    // One query for every agent's assignments (not N+1) - group by
    // agent_id, defaulting to [] for an agent with no rows at all.
    const links = this.db.select().from(agentSkills).all();
    const byAgent = new Map<string, string[]>();
    for (const link of links) {
      const list = byAgent.get(link.agent_id) ?? [];
      list.push(link.skill_id);
      byAgent.set(link.agent_id, list);
    }
    const revs = new Map(
      this.db
        .select(AVATAR_REV_COLUMNS)
        .from(agentAvatars)
        .all()
        .map((r) => [r.agent_id, r.rev] as const),
    );
    return rows.map((row) =>
      toView(row, byAgent.get(row.id) ?? [], revs.get(row.id) ?? null),
    );
  }

  get(id: string): AgentView {
    return toView(this.getRow(id), this.getSkillIDs(id), this.getAvatarRev(id));
  }

  private getAvatarRev(agentId: string): string | null {
    return (
      this.db
        .select(AVATAR_REV_COLUMNS)
        .from(agentAvatars)
        .where(eq(agentAvatars.agent_id, agentId))
        .get()?.rev ?? null
    );
  }

  // putAvatar stores the rendered PNG (M12 contract). Re-sending the same
  // bytes is a no-op that still answers 200 with the stored rev, so desktop
  // backfill can retry freely without churning updated_at or events.
  putAvatar(
    agentId: string,
    body: PutAvatarInput,
  ): { rev: string; updated_at: string } {
    this.getRow(agentId); // 404 if missing
    const avatar = validateAvatarInput(body);
    const existing = this.db
      .select({ rev: agentAvatars.rev, updated_at: agentAvatars.updated_at })
      .from(agentAvatars)
      .where(eq(agentAvatars.agent_id, agentId))
      .get();
    if (existing && existing.rev === avatar.rev) {
      return { rev: existing.rev, updated_at: existing.updated_at };
    }
    const updatedAt = new Date().toISOString();
    const values = {
      image: avatar.image,
      rev: avatar.rev,
      source_system: avatar.sourceSystem,
      source_json: avatar.sourceJson,
      updated_at: updatedAt,
    };
    this.db
      .insert(agentAvatars)
      .values({ agent_id: agentId, ...values })
      .onConflictDoUpdate({ target: agentAvatars.agent_id, set: values })
      .run();
    this.events.record('agents', agentId, 'updated');
    return { rev: avatar.rev, updated_at: updatedAt };
  }

  // deleteAvatar is idempotent: no stored avatar is still success. The event
  // is recorded only when a row was actually removed.
  deleteAvatar(agentId: string): void {
    this.getRow(agentId); // 404 if missing
    const removed = this.db
      .delete(agentAvatars)
      .where(eq(agentAvatars.agent_id, agentId))
      .run();
    if (removed.changes > 0) this.events.record('agents', agentId, 'updated');
  }

  getAvatar(agentId: string): AvatarImage {
    this.getRow(agentId); // 404 if missing
    const row = this.db
      .select({ image: agentAvatars.image, rev: agentAvatars.rev })
      .from(agentAvatars)
      .where(eq(agentAvatars.agent_id, agentId))
      .get();
    if (!row) throw new NotFoundException(`Avatar bulunamadı: ${agentId}`);
    return row;
  }

  private getRow(id: string): AgentRow {
    const row = this.db.select().from(agents).where(eq(agents.id, id)).get();
    if (!row) throw new NotFoundException(`Agent bulunamadı: ${id}`);
    return row;
  }

  private getSkillIDs(agentId: string): string[] {
    return this.db
      .select({ skill_id: agentSkills.skill_id })
      .from(agentSkills)
      .where(eq(agentSkills.agent_id, agentId))
      .all()
      .map((r) => r.skill_id);
  }

  // pushSkillsSync/syncAndPersist'in gateway'e gönderdiği liste - devre dışı
  // bırakılan bir skill (skills.active=false, 2026-08-27) burada elenir, bu
  // yüzden gateway'in resolveBrandAndArgs/provisionCodexSkills'i onu hiç
  // görmez - agent_skills'teki atama kaydı bozulmadan, sadece gateway'e
  // pushlanan görünüm filtreleniyor.
  private getActiveSkillIDs(agentId: string): string[] {
    return this.db
      .select({ skill_id: agentSkills.skill_id })
      .from(agentSkills)
      .innerJoin(skills, eq(agentSkills.skill_id, skills.id))
      .where(and(eq(agentSkills.agent_id, agentId), eq(skills.active, true)))
      .all()
      .map((r) => r.skill_id);
  }

  // pushSkillsSync re-pushes an agent's FULL current view (not just
  // skill_ids - the gateway's PUT /v1/agents/{id} replaces the whole
  // agent, it doesn't patch) to the gateway. Called by SkillsService.assign/
  // unassign (Amadeus#13) right after agent_skills changes, since that's the
  // only other writer of what skill_ids resolves to - without this, the
  // gateway's in-memory agents.Table would only see a skill assignment on
  // the NEXT unrelated agent PUT, not immediately. Throws NotFoundException
  // if agentId doesn't exist (also serves as assign/unassign's agent-exists
  // check, which they didn't otherwise have).
  async pushSkillsSync(agentId: string): Promise<void> {
    const row = this.getRow(agentId);
    const skillIds = this.getActiveSkillIDs(agentId);
    const synced = await this.pushToGateway(
      'PUT',
      `/v1/agents/${encodeURIComponent(agentId)}`,
      {
        name: row.name,
        persona: row.persona,
        task: row.task,
        brand: row.brand,
        account_id: row.account_id ?? '',
        extra_args: row.extra_args ? (JSON.parse(row.extra_args) as string[]) : [],
        allow_local_fallback: row.allow_local_fallback,
        engine: row.engine ?? '',
        ...policyGatewayFields(row),
        skill_ids: skillIds,
      },
      [],
    );
    this.db
      .update(agents)
      .set({ gateway_synced: synced })
      .where(eq(agents.id, agentId))
      .run();
  }

  async create(input: CreateAgentInput): Promise<AgentView> {
    if (input.engine != null && input.engine !== '' && !VALID_ENGINES.has(input.engine)) {
      throw new BadRequestException(
        `engine "${input.engine}" geçersiz - cli, native veya bridge olmalı`,
      );
    }
    validatePolicyEnums(input);
    validateMemoryIsolated(input);
    for (const field of REQUIRED_FIELDS)
      assertNonEmptyString(input[field], field);
    assertAgentIDNotReserved(input.id);

    const normalizedArgs = normalizeLegacyClaudePermissionArgs(
      input.brand,
      input.extra_args ?? [],
      input.filesystem_access,
    );

    const existing = this.db
      .select()
      .from(agents)
      .where(eq(agents.id, input.id))
      .get();
    if (existing) throw new ConflictException(`Agent zaten var: ${input.id}`);

    const now = new Date();
    const row = this.db
      .insert(agents)
      .values({
        id: input.id,
        name: input.name,
        persona: input.persona,
        task: input.task,
        brand: input.brand,
        account_id: input.account_id ?? null,
        extra_args: normalizedArgs.extraArgs.length > 0
          ? JSON.stringify(normalizedArgs.extraArgs)
          : null,
        allow_local_fallback: input.allow_local_fallback ?? false,
        engine: input.engine ?? null,
        approval_mode: input.approval_mode || DEFAULT_APPROVAL_MODE,
        agent_type: input.agent_type ?? null,
        filesystem_access: normalizedArgs.filesystemAccess ?? null,
        workspace_mode: input.workspace_mode ?? null,
        delegation_enabled: input.delegation_enabled ?? false,
        delegation_allowed_agents: input.delegation_allowed_agents !== undefined || input.delegation_enabled !== undefined
          ? JSON.stringify(input.delegation_allowed_agents ?? [])
          : null,
        memory_read_scopes: input.memory_read_scopes ? JSON.stringify(input.memory_read_scopes) : null,
        memory_write_policy: input.memory_write_policy ?? null,
        memory_isolated: input.memory_isolated ?? false,
        secret_ids: input.secret_ids ? JSON.stringify(input.secret_ids) : null,
        disabled: input.disabled ?? false,
        model: input.model ?? null,
        delegation_max_depth: input.delegation_max_depth ?? null,
        timeout_seconds: input.timeout_seconds ?? null,
        max_turns: input.max_turns ?? null,
        gateway_synced: false,
        created_at: now,
        updated_at: now,
      })
      .returning()
      .get();

    // 409 from the gateway here means it already independently knows this
    // id (e.g. loaded from agents.yaml at boot before this DB row existed) -
    // that's the desired end state (gateway has it), not a sync failure.
    // skill_ids is always [] here - a brand-new agent has no assignments
    // yet (assignment happens separately, via SkillsService.assign).
    const view = await this.syncAndPersist(
      row,
      [],
      'POST',
      '/v1/agents',
      {
        id: row.id,
        name: row.name,
        persona: row.persona,
        task: row.task,
        brand: row.brand,
        account_id: row.account_id ?? '',
        extra_args: normalizedArgs.extraArgs,
        allow_local_fallback: row.allow_local_fallback,
        engine: row.engine ?? '',
        ...policyGatewayFields(row),
        skill_ids: [],
      },
      [409],
    );
    // Amadeus#27 6a-4: recorded after the row is final (gateway_synced
    // included), so an environment that refetches the moment it sees the
    // event reads the same view this call returns.
    this.events.record('agents', view.id, 'created');
    return view;
  }

  async update(id: string, input: UpdateAgentInput): Promise<AgentView> {
    assertAgentIDNotReserved(id);
    const existing = this.getRow(id); // 404 if missing
    validatePolicyEnums(input);
    validateMemoryIsolated(input);
    const existingExtraArgs = existing.extra_args
      ? (JSON.parse(existing.extra_args) as string[])
      : [];
    const normalizedArgs = normalizeLegacyClaudePermissionArgs(
      input.brand ?? existing.brand,
      input.extra_args ?? existingExtraArgs,
      input.filesystem_access !== undefined ? input.filesystem_access : existing.filesystem_access,
    );
    const patch: Partial<typeof agents.$inferInsert> = {
      updated_at: new Date(),
    };
    if (input.name !== undefined) {
      assertNonEmptyString(input.name, 'name');
      patch.name = input.name;
    }
    if (input.persona !== undefined) {
      assertNonEmptyString(input.persona, 'persona');
      patch.persona = input.persona;
    }
    if (input.task !== undefined) {
      assertNonEmptyString(input.task, 'task');
      patch.task = input.task;
    }
    if (input.brand !== undefined) {
      assertNonEmptyString(input.brand, 'brand');
      patch.brand = input.brand;
    }
    if (input.account_id !== undefined) {
      patch.account_id = input.account_id;
    }
    if (input.extra_args !== undefined || normalizedArgs.removedPermissionMode) {
      patch.extra_args = normalizedArgs.extraArgs.length > 0
        ? JSON.stringify(normalizedArgs.extraArgs)
        : null;
    }
    if (input.allow_local_fallback !== undefined) {
      patch.allow_local_fallback = input.allow_local_fallback;
    }
    if (input.engine !== undefined) {
      const engine = input.engine ?? '';
      if (engine !== '' && !VALID_ENGINES.has(engine)) {
        throw new BadRequestException(
          `engine "${engine}" geçersiz - cli, native veya bridge olmalı`,
        );
      }
      patch.engine = engine === '' ? null : engine;
    }
    if (input.agent_type !== undefined) {
      patch.agent_type = input.agent_type === '' ? null : input.agent_type;
    }
    if (input.approval_mode !== undefined) {
      patch.approval_mode = input.approval_mode || DEFAULT_APPROVAL_MODE;
    }
    if (input.filesystem_access !== undefined) {
      patch.filesystem_access = normalizedArgs.filesystemAccess === ''
        ? null
        : normalizedArgs.filesystemAccess;
    } else if (normalizedArgs.removedPermissionMode) {
      patch.filesystem_access = normalizedArgs.filesystemAccess ?? null;
    }
    if (input.workspace_mode !== undefined) {
      patch.workspace_mode = input.workspace_mode === '' ? null : input.workspace_mode;
    }
    if (input.delegation_enabled !== undefined) {
      patch.delegation_enabled = input.delegation_enabled;
      if (existing.delegation_allowed_agents === null && input.delegation_allowed_agents === undefined) {
        patch.delegation_allowed_agents = JSON.stringify([]);
      }
    }
    if (input.delegation_allowed_agents !== undefined) {
      patch.delegation_allowed_agents = JSON.stringify(input.delegation_allowed_agents);
    }
    if (input.memory_read_scopes !== undefined) {
      patch.memory_read_scopes = JSON.stringify(input.memory_read_scopes);
    }
    if (input.memory_write_policy !== undefined) {
      patch.memory_write_policy = input.memory_write_policy === '' ? null : input.memory_write_policy;
    }
    if (input.memory_isolated !== undefined) {
      patch.memory_isolated = input.memory_isolated;
    }
    if (input.secret_ids !== undefined) {
      patch.secret_ids = JSON.stringify(input.secret_ids);
    }
    if (input.disabled !== undefined) {
      patch.disabled = input.disabled;
    }
    if (input.model !== undefined) {
      patch.model = input.model === '' ? null : input.model;
    }
    if (input.delegation_max_depth !== undefined) {
      patch.delegation_max_depth = input.delegation_max_depth;
    }
    if (input.timeout_seconds !== undefined) {
      patch.timeout_seconds = input.timeout_seconds;
    }
    if (input.max_turns !== undefined) {
      patch.max_turns = input.max_turns;
    }

    const row = this.db
      .update(agents)
      .set(patch)
      .where(eq(agents.id, id))
      .returning()
      .get();

    // skill_ids reflects EXISTING assignments (unrelated to this field
    // patch) - re-sent so an unrelated PUT never regresses the gateway's
    // picture of this agent's assigned skills back to empty. Only active
    // ones (getActiveSkillIDs's doc).
    const skillIds = this.getActiveSkillIDs(id);
    const view = await this.syncAndPersist(
      row,
      skillIds,
      'PUT',
      `/v1/agents/${encodeURIComponent(id)}`,
      {
        name: row.name,
        persona: row.persona,
        task: row.task,
        brand: row.brand,
        account_id: row.account_id ?? '',
        extra_args: row.extra_args
          ? (JSON.parse(row.extra_args) as string[])
          : [],
        allow_local_fallback: row.allow_local_fallback,
        engine: row.engine ?? '',
        ...policyGatewayFields(row),
        skill_ids: skillIds,
      },
      [],
    );
    this.events.record('agents', id, 'updated');
    return view;
  }

  async remove(id: string): Promise<void> {
    this.getRow(id); // 404 if missing
    this.db.delete(agents).where(eq(agents.id, id)).run();
    this.db.delete(agentAvatars).where(eq(agentAvatars.agent_id, id)).run();
    this.events.record('agents', id, 'deleted');
    // 404 from the gateway here means it already doesn't have this id -
    // that's the desired end state (gateway doesn't have it either). Nothing
    // left to persist gateway_synced onto - the row is gone.
    await this.pushToGateway(
      'DELETE',
      `/v1/agents/${encodeURIComponent(id)}`,
      undefined,
      [404],
    );
  }

  // syncAndPersist pushes row to the gateway, writes the resulting
  // gateway_synced back onto the row (a second small update - the row was
  // already committed with gateway_synced: false as a placeholder, since the
  // sync result isn't known until after the first write), and returns the
  // final view.
  private async syncAndPersist(
    row: AgentRow,
    skillIds: string[],
    method: string,
    path: string,
    body: unknown,
    extraOkStatuses: number[],
  ): Promise<AgentView> {
    const synced = await this.pushToGateway(method, path, body, extraOkStatuses);
    const finalRow = this.db
      .update(agents)
      .set({ gateway_synced: synced })
      .where(eq(agents.id, row.id))
      .returning()
      .get();
    return toView(finalRow, skillIds, this.getAvatarRev(row.id));
  }

  // pushToGateway is best-effort: the DB write has already committed by the
  // time this runs, so a failed sync never blocks the caller-visible write -
  // it only shows up as gateway_synced: false on the returned/persisted view.
  private async pushToGateway(
    method: string,
    path: string,
    body: unknown,
    extraOkStatuses: number[],
  ): Promise<boolean> {
    try {
      const res = await fetch(`${gatewayUrl()}${path}`, {
        method,
        headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
        body: body === undefined ? undefined : JSON.stringify(body),
      });
      return res.ok || extraOkStatuses.includes(res.status);
    } catch {
      return false;
    }
  }
}
