import {
  BadRequestException,
  ConflictException,
  Inject,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { randomBytes } from 'node:crypto';
import { isDeepStrictEqual } from 'node:util';
import { and, eq } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import {
  agentSkills,
  skills,
  type AgentSkillRow,
  type SkillRow,
} from '../db/schema';
import { AgentsService } from '../agents/agents.service';
import { EventsService } from '../events/events.service';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';
import { SkillSecretsService } from './skill-secrets.service';
import { parseMcpPolicy, type McpPolicy } from './mcp-policy';

export type SkillType = 'prompt' | 'mcp';
export type SkillSource = 'github' | 'authored';

export interface CreateSkillInput {
  name: string;
  description: string;
  type: SkillType;
  source: SkillSource;
  repo_url?: string;
  ref?: string;
  // source_path: which file within repo_url this skill came from (e.g.
  // "skills/accessibility/SKILL.md") - a repo can bundle many skills, so
  // repo_url alone doesn't identify one (Amadeus#13, found dogfooding
  // 2026-08-23). Null/omitted for source=authored and for a whole-repo
  // import (real .claude-plugin/ structure, or a repo-level mcp signal).
  source_path?: string;
  tags?: string[];
  content?: string; // type=prompt
  connection?: unknown; // type=mcp - JSON connection shape, see spec (Amadeus#13)
  mcp_policy?: unknown; // type=mcp only - JSON server/tool access rules, see mcp-policy.ts (OA-02 faz 3)
  // Varsayılan true; değişiklik gateway skill kaydına ve atanmış ajanların
  // güncel skill listelerine aktarılır.
  active?: boolean;
  // type=mcp only: usable in chats with no bot chosen.
  botless?: boolean;
}

export const REAPPROVAL_REQUIRED =
  'Bu bağlantının tanımı güncellemeyle değişti; eklentiler listesinden yeniden onaylamadan açılamaz.';
const PLUGIN_LOCKED = 'Eklentiden gelen bağlantının komutu değiştirilemez; kaldırıp yeniden ekle.';

// A connection that came from a plugin keeps what it runs and where it goes:
// the plugin list finds it by source_path, and the user approved this command
// line only. Secret values, name, description, active and the policy stay open.
function assertPluginSkillUnchanged(existing: SkillRow, input: UpdateSkillInput): void {
  if (!existing.plugin_id) return;
  const locked = (): never => {
    throw new BadRequestException(PLUGIN_LOCKED);
  };
  const sentPluginId = (input as { plugin_id?: unknown }).plugin_id;
  if (sentPluginId !== undefined && sentPluginId !== existing.plugin_id) locked();
  if (input.source_path !== undefined && input.source_path !== existing.source_path) locked();
  if (input.type !== undefined && input.type !== existing.type) locked();
  if (existing.type !== 'mcp' || input.connection === undefined) return;

  let current: Record<string, unknown> = {};
  try {
    current = JSON.parse(existing.connection ?? '{}') as Record<string, unknown>;
  } catch {
    locked();
  }
  const next = input.connection;
  if (!next || typeof next !== 'object' || Array.isArray(next)) return locked();
  const sent = next as Record<string, unknown>;
  const keys = (value: unknown) =>
    value && typeof value === 'object' ? Object.keys(value as object).sort() : [];
  // Only the values of env entries and the bearer token may differ.
  const fixed = (c: Record<string, unknown>) =>
    Object.fromEntries(Object.entries(c).filter(([k]) => k !== 'env' && k !== 'bearer_token_env' && k !== 'oauth'));
  if (!isDeepStrictEqual(fixed(current), fixed(sent))) locked();
  if (!isDeepStrictEqual(keys(current.env), keys(sent.env))) locked();
  if ((typeof current.bearer_token_env === 'string') !== (typeof sent.bearer_token_env === 'string')) locked();
}

type Connection = Record<string, unknown>;

const parseConnection = (row: SkillRow): Connection => (row.connection ? (JSON.parse(row.connection) as Connection) : {});

// connection.oauth says the token came from a browser sign-in: "signed_in", or
// "expired" once the service refused to renew it. Only the sign-in itself sets
// it, never a request body.
function withoutSignIn(connection: unknown): unknown {
  if (!connection || typeof connection !== 'object' || !('oauth' in connection)) return connection;
  const { oauth: _, ...rest } = connection as Connection;
  return rest;
}

export type UpdateSkillInput = Partial<Omit<CreateSkillInput, 'source'>>;

// SkillView mirrors AgentView's shape/rationale (Amadeus#9's AgentsService):
// tags/connection parsed back out of their JSON-encoded columns,
// gateway_synced and cleanup_failed read from the persisted row so a failed
// sync or failed cleanup keeps showing on GET /skills too, not just on the
// write response that triggered it.
export interface SkillView {
  id: string;
  name: string;
  description: string;
  type: SkillType;
  source: SkillSource;
  repo_url: string | null;
  ref: string | null;
  source_path: string | null;
  tags: string[];
  content: string | null;
  connection: unknown;
  mcp_policy: McpPolicy | null;
  gateway_synced: boolean;
  cleanup_failed: boolean;
  active: boolean;
  botless: boolean;
  plugin_id: string | null;
  // H8.2-3: a plugin connection off until its new definition is approved.
  needs_reapproval: boolean;
  created_at: Date;
  updated_at: Date;
  // assigned_agent_count (M3 spec 3a's "ajana atanmış" state) - how many
  // agents currently have this skill in their agent_skills row. list()-only:
  // get()/create()/update() return 0 rather than an extra query per call,
  // since ConnectorsPage/SkillsPage's cards (the only consumers) always
  // read counts from the list, never a single skill's response.
  assigned_agent_count: number;
}

const VALID_TYPES: SkillType[] = ['prompt', 'mcp'];
const VALID_SOURCES: SkillSource[] = ['github', 'authored'];

function assertNonEmptyString(value: unknown, field: string): void {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException(`${field} boş olamaz`);
  }
}

function assertBotless(value: unknown, type: SkillType): void {
  if (value === undefined || value === false) return;
  if (value !== true || type !== 'mcp') throw new BadRequestException('botless yalnız bağlantılar için true ya da false olabilir');
}

export function slugify(name: string): string {
  const base = name
    .toLowerCase()
    .normalize('NFKD')
    .replace(/[̀-ͯ]/g, '') // strip accents (ör. "ö" -> "o")
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '');
  return base || 'skill';
}

export function authoredSkillContent(
  name: string,
  description: string,
  content: string,
): string {
  const trimmed = content.trim();
  const frontmatter = trimmed.match(/^---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)/);
  const body = frontmatter ? trimmed.slice(frontmatter[0].length).trim() : trimmed;
  const preservedMetadata = frontmatter
    ? frontmatter[1]
        .split(/\r?\n/)
        .filter((line) => !/^\s*(name|description)\s*:/.test(line))
        .join('\n')
        .trim()
    : '';
  const metadata = preservedMetadata ? `\n${preservedMetadata}` : '';
  const heading = body.startsWith('# ') ? '' : `# ${name}\n\n`;

  return [
    '---',
    `name: ${slugify(name)}`,
    `description: ${JSON.stringify(description.trim())}${metadata}`,
    '---',
    '',
    `${heading}${body}`,
    '',
  ].join('\n');
}

function toView(row: SkillRow, assignedAgentCount = 0): SkillView {
  return {
    id: row.id,
    name: row.name,
    description: row.description,
    type: row.type as SkillType,
    source: row.source as SkillSource,
    repo_url: row.repo_url,
    ref: row.ref,
    source_path: row.source_path,
    tags: row.tags ? (JSON.parse(row.tags) as string[]) : [],
    content: row.content,
    connection: row.connection ? JSON.parse(row.connection) : null,
    mcp_policy: row.mcp_policy
      ? (JSON.parse(row.mcp_policy) as McpPolicy)
      : null,
    gateway_synced: row.gateway_synced,
    cleanup_failed: row.cleanup_failed,
    active: row.active,
    botless: row.botless,
    plugin_id: row.plugin_id,
    needs_reapproval: row.needs_reapproval,
    created_at: row.created_at,
    updated_at: row.updated_at,
    assigned_agent_count: assignedAgentCount,
  };
}

// agent_skills has a composite key, and the change log's entity_id is one
// string; "agent:skill" is the pair's id everywhere it appears on the wire.
// Neither an agent id nor a skill id can contain a colon (both are slugs).
function pairId(agentId: string, skillId: string): string {
  return `${agentId}:${skillId}`;
}

@Injectable()
export class SkillsService {
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly secrets: SkillSecretsService,
    private readonly agentsService: AgentsService,
    private readonly events: EventsService,
  ) {}

  list(): SkillView[] {
    // One full read of agent_skills, aggregated in JS - this table is
    // bounded by agents × assigned skills (small in practice), not worth a
    // GROUP BY this codebase has no existing precedent for.
    const counts = new Map<string, number>();
    for (const link of this.db.select({ skill_id: agentSkills.skill_id }).from(agentSkills).all()) {
      counts.set(link.skill_id, (counts.get(link.skill_id) ?? 0) + 1);
    }
    return this.db
      .select()
      .from(skills)
      .all()
      .map((row) => toView(row, counts.get(row.id) ?? 0));
  }

  get(id: string): SkillView {
    return toView(this.getRow(id));
  }

  private getRow(id: string): SkillRow {
    const row = this.db.select().from(skills).where(eq(skills.id, id)).get();
    if (!row) throw new NotFoundException(`Beceri bulunamadı: ${id}`);
    return row;
  }

  // find returns null instead of throwing, for callers that create on demand.
  find(id: string): SkillView | null {
    const row = this.db.select().from(skills).where(eq(skills.id, id)).get();
    return row ? toView(row) : null;
  }

  // options.id pins the row id (managed connectors such as "gmail-tools");
  // everything else gets a generated slug-plus-suffix id. options.pluginId
  // (H8.2-2) marks a connection added from an installed plugin; it is never
  // read from the request body.
  async create(input: CreateSkillInput, options: { id?: string; pluginId?: string; signIn?: string } = {}): Promise<SkillView> {
    assertNonEmptyString(input.name, 'name');
    assertNonEmptyString(input.description, 'description');
    if (!VALID_TYPES.includes(input.type)) {
      throw new BadRequestException(`type "prompt" veya "mcp" olmalı`);
    }
    if (!VALID_SOURCES.includes(input.source)) {
      throw new BadRequestException(`source "github" veya "authored" olmalı`);
    }
    // content is only required for source=authored - a source=github skill's
    // content is cloned at materialize-time (internal/skills.Materialize),
    // never stored as literal text here. A github-sourced codex plugin repo
    // in particular may have no SKILL.md/content at all (codex plugins are
    // consumed via `codex plugin add`, not by reading content).
    if (input.type === 'prompt' && input.source === 'authored' && !input.content) {
      throw new BadRequestException('type=prompt + source=authored için content zorunlu');
    }
    if (input.type === 'mcp' && !input.connection) {
      throw new BadRequestException('type=mcp için connection zorunlu');
    }
    if (
      input.mcp_policy !== undefined &&
      input.mcp_policy !== null &&
      input.type !== 'mcp'
    ) {
      throw new BadRequestException('mcp_policy yalnız type=mcp için geçerli');
    }
    assertBotless(input.botless, input.type);
    const mcpPolicy =
      input.mcp_policy != null ? parseMcpPolicy(input.mcp_policy) : null;
    if (input.source === 'github') {
      assertNonEmptyString(input.repo_url, 'repo_url');
    }

    if (options.id !== undefined && this.find(options.id)) {
      throw new ConflictException(`Skill zaten var: ${options.id}`);
    }
    const id = options.id ?? this.generateId(input.name);
    const now = new Date();
    const content =
      input.type === 'prompt' && input.source === 'authored'
        ? authoredSkillContent(input.name, input.description, input.content!)
        : (input.content ?? null);
    // Redact BEFORE the row is ever written - the raw connection (with real
    // secret material, if any) must never touch the skills table, even for
    // the single insert() call below.
    const connection = withoutSignIn(input.connection);
    const redactedConnection = connection
      ? this.secrets.redactConnection(id, options.signIn ? { ...connection, oauth: 'signed_in' } : connection)
      : null;
    if (options.signIn) this.secrets.writeSignIn(id, options.signIn);
    const row = this.db
      .insert(skills)
      .values({
        id,
        name: input.name,
        description: input.description,
        type: input.type,
        source: input.source,
        repo_url: input.repo_url ?? null,
        ref: input.ref ?? null,
        source_path: input.source_path ?? null,
        tags: JSON.stringify(input.tags ?? []),
        content,
        connection: redactedConnection ? JSON.stringify(redactedConnection) : null,
        mcp_policy: mcpPolicy ? JSON.stringify(mcpPolicy) : null,
        gateway_synced: false,
        cleanup_failed: false,
        active: input.active ?? true,
        botless: input.botless ?? false,
        plugin_id: options.pluginId ?? null,
        created_at: now,
        updated_at: now,
      })
      .returning()
      .get();

    const view = await this.syncAndPersist(
      row,
      'POST',
      '/v1/skills',
      this.skillPushBody(row),
      [409],
    );
    this.events.record('skills', view.id, 'created');
    return view;
  }

  // H8.2-1: announce a row PluginsService wrote inside its own transaction,
  // the same way create() does.
  async publish(id: string): Promise<SkillView> {
    const row = this.getRow(id);
    const view = await this.syncAndPersist(row, 'POST', '/v1/skills', this.skillPushBody(row), [409]);
    this.events.record('skills', id, 'created');
    return view;
  }

  // H8.2-3: send a row PluginsService changed itself (PUT, not POST). Agents
  // holding it are told again when its on / off state may have moved.
  async republish(id: string, options: { syncAgents?: boolean } = {}): Promise<SkillView> {
    const row = this.getRow(id);
    const view = await this.syncAndPersist(
      row,
      'PUT',
      `/v1/skills/${encodeURIComponent(id)}`,
      this.skillPushBody(row),
      [],
    );
    if (options.syncAgents) {
      const holders = this.db
        .select({ agent_id: agentSkills.agent_id })
        .from(agentSkills)
        .where(eq(agentSkills.skill_id, id))
        .all();
      for (const { agent_id } of holders) await this.agentsService.pushSkillsSync(agent_id);
    }
    this.events.record('skills', id, 'updated');
    return view;
  }

  // H8.2-3: swap a plugin connection for the definition the user just
  // approved. Secrets whose name is still used stay; the others are dropped.
  async replaceApprovedConnection(id: string, connection: Record<string, unknown>): Promise<SkillView> {
    const row = this.getRow(id);
    const keys = (value: unknown): string[] => {
      const c = (value ?? {}) as { transport?: unknown; env?: unknown; bearer_token_env?: unknown };
      if (c.transport === 'http') return typeof c.bearer_token_env === 'string' ? ['bearer_token'] : [];
      return c.env && typeof c.env === 'object' ? Object.keys(c.env) : [];
    };
    // A browser sign-in stays with the address it was made for, and no other.
    const before = row.connection ? parseConnection(row) : {};
    const sameAddress = connection.transport === 'http' && connection.url === before.url;
    const keepsSignIn = Boolean(before.oauth) && sameAddress && connection.bearer_token_env === undefined;
    if (before.oauth && !keepsSignIn) this.secrets.deleteSignIn(id);
    const redacted = this.secrets.redactConnection(
      id,
      keepsSignIn ? { ...connection, bearer_token_env: before.bearer_token_env, oauth: before.oauth } : connection,
    );
    const kept = new Set(keys(redacted));
    for (const key of keys(row.connection ? JSON.parse(row.connection) : null)) {
      if (!kept.has(key)) this.secrets.deleteKey(id, key);
    }
    this.db
      .update(skills)
      .set({ connection: JSON.stringify(redacted), active: true, needs_reapproval: false, updated_at: new Date() })
      .where(eq(skills.id, id))
      .run();
    return this.republish(id, { syncAgents: true });
  }

  // removeWithCleanup removes a skill only once the gateway has dropped it.
  // Otherwise the row stays, inactive, unassigned and marked cleanup_failed.
  async removeWithCleanup(id: string): Promise<boolean> {
    this.getRow(id);
    const dropped = await this.pushToGateway('DELETE', `/v1/skills/${encodeURIComponent(id)}`, undefined, [404]);
    if (dropped) {
      await this.remove(id);
      return true;
    }
    const unassigned = this.db.delete(agentSkills).where(eq(agentSkills.skill_id, id)).returning().all();
    this.db
      .update(skills)
      .set({ active: false, cleanup_failed: true, updated_at: new Date() })
      .where(eq(skills.id, id))
      .run();
    for (const link of unassigned) {
      this.events.record('agent_skills', pairId(link.agent_id, id), 'deleted');
      await this.agentsService.pushSkillsSync(link.agent_id);
    }
    this.events.record('skills', id, 'updated');
    return false;
  }

  // generateId slugifies the name for a readable, filesystem-safe id (it
  // becomes a directory name under ~/.amadeus/skills/<id>/ once
  // materialization lands - later step) plus a short random suffix so two
  // skills named the same don't collide.
  private generateId(name: string): string {
    return `${slugify(name)}-${randomBytes(3).toString('hex')}`;
  }

  async update(id: string, input: UpdateSkillInput): Promise<SkillView> {
    const existing = this.getRow(id); // 404 if missing
    assertPluginSkillUnchanged(existing, input);
    // Only the plugin's re-approval turns such a connection back on.
    if (existing.needs_reapproval && input.active === true) {
      throw new BadRequestException(REAPPROVAL_REQUIRED);
    }
    const patch: Partial<typeof skills.$inferInsert> = {
      updated_at: new Date(),
    };
    if (input.name !== undefined) {
      assertNonEmptyString(input.name, 'name');
      patch.name = input.name;
    }
    if (input.description !== undefined) {
      assertNonEmptyString(input.description, 'description');
      patch.description = input.description;
    }
    if (input.type !== undefined) {
      if (!VALID_TYPES.includes(input.type)) {
        throw new BadRequestException(`type "prompt" veya "mcp" olmalı`);
      }
      patch.type = input.type;
    }
    if (input.repo_url !== undefined) patch.repo_url = input.repo_url;
    if (input.ref !== undefined) patch.ref = input.ref;
    if (input.source_path !== undefined) patch.source_path = input.source_path;
    if (input.tags !== undefined) patch.tags = JSON.stringify(input.tags);
    if (input.content !== undefined) patch.content = input.content;
    const signIn = this.signInAfter(existing, input.connection);
    if (input.connection !== undefined) {
      const redacted = signIn.connection ? this.secrets.redactConnection(id, signIn.connection) : null;
      patch.connection = redacted ? JSON.stringify(redacted) : null;
    }
    if (input.mcp_policy !== undefined) {
      patch.mcp_policy =
        input.mcp_policy != null
          ? JSON.stringify(parseMcpPolicy(input.mcp_policy))
          : null;
    }
    if (input.active !== undefined) patch.active = input.active;
    if (input.botless !== undefined) patch.botless = input.botless;

    const effectiveType = (patch.type ?? existing.type) as SkillType;
    assertBotless(input.botless ?? existing.botless, effectiveType);
    const effectiveSource = existing.source as SkillSource; // source is immutable (Omit<..., 'source'>)
    const effectiveName = (patch.name ?? existing.name) as string;
    const effectiveDescription = (patch.description ?? existing.description) as string;
    const effectiveContent =
      input.content !== undefined ? input.content : existing.content;
    const effectiveConnection =
      input.connection !== undefined ? input.connection : existing.connection;
    const effectiveMcpPolicy =
      input.mcp_policy !== undefined ? input.mcp_policy : existing.mcp_policy;
    if (effectiveType === 'prompt' && effectiveSource === 'authored' && !effectiveContent) {
      throw new BadRequestException('type=prompt + source=authored için content zorunlu');
    }
    if (effectiveType === 'mcp' && !effectiveConnection) {
      throw new BadRequestException('type=mcp için connection zorunlu');
    }
    if (effectiveType !== 'mcp' && effectiveMcpPolicy) {
      throw new BadRequestException('mcp_policy yalnız type=mcp için geçerli');
    }
    if (effectiveType === 'prompt' && effectiveSource === 'authored') {
      patch.content = authoredSkillContent(
        effectiveName,
        effectiveDescription,
        effectiveContent!,
      );
    }

    const row = this.db
      .update(skills)
      .set(patch)
      .where(eq(skills.id, id))
      .returning()
      .get();
    if (signIn.dropped) {
      this.secrets.deleteSignIn(id);
      if (!parseConnection(row).bearer_token_env) this.secrets.deleteKey(id, 'bearer_token');
    }

    const view = await this.syncAndPersist(
      row,
      'PUT',
      `/v1/skills/${encodeURIComponent(id)}`,
      this.skillPushBody(row),
      [],
    );

    // active değişti - bu skill'i kullanan her agent'ın gateway'e pushlanan
    // skill_ids listesi hemen güncellensin diye (assign/unassign'ın aynı
    // pushSkillsSync deseni) - AgentsService.getSkillIDs zaten sadece
    // active=true olanları pushluyor, bu sadece o filtrenin gateway'e
    // ANINDA yansımasını sağlıyor.
    if (input.active !== undefined) {
      const affectedAgentIds = this.db
        .select({ agent_id: agentSkills.agent_id })
        .from(agentSkills)
        .where(eq(agentSkills.skill_id, id))
        .all()
        .map((r) => r.agent_id);
      for (const agentId of affectedAgentIds) {
        await this.agentsService.pushSkillsSync(agentId);
      }
    }

    this.events.record('skills', id, 'updated');
    return view;
  }

  // --- browser sign-in (McpOAuthService) ---

  // An edit that keeps the address and the token keeps the sign-in. Another
  // address or a pasted key ends it, and its token does not go to that address.
  private signInAfter(existing: SkillRow, sent: unknown): { connection: unknown; dropped: boolean } {
    const next = withoutSignIn(sent) as Connection | null | undefined;
    const current = parseConnection(existing);
    if (!next || !current.oauth) return { connection: next, dropped: false };
    const sameToken = next.bearer_token_env === current.bearer_token_env;
    if (sameToken && next.transport === 'http' && next.url === current.url) {
      return { connection: { ...next, oauth: current.oauth }, dropped: false };
    }
    if (!sameToken) return { connection: next, dropped: true };
    const { bearer_token_env: _, ...rest } = next;
    return { connection: rest, dropped: true };
  }

  signedInIds(): string[] {
    return this.db
      .select()
      .from(skills)
      .where(eq(skills.type, 'mcp'))
      .all()
      .filter((row) => parseConnection(row).oauth === 'signed_in')
      .map((row) => row.id);
  }

  // Throws unless id is a connection to url.
  signInTarget(id: string, url: string): SkillRow {
    const row = this.getRow(id);
    const connection = parseConnection(row);
    if (row.type !== 'mcp' || connection.transport !== 'http' || connection.url !== url) {
      throw new BadRequestException('Bu bağlantı değişmiş. Kaldırıp yeniden ekle.');
    }
    return row;
  }

  async signedIn(id: string, url: string, token: string, signIn: string): Promise<SkillView> {
    this.setSignIn(this.signInTarget(id, url), 'signed_in', token, signIn);
    return this.republish(id);
  }

  // was: the renewal data the caller started from. Edited, removed or signed in
  // again meanwhile, and the answer belongs to nothing.
  async signInRenewed(id: string, was: string, token: string, signIn: string): Promise<void> {
    const row = this.renewable(id, was);
    if (!row) return;
    this.setSignIn(row, 'signed_in', token, signIn);
    await this.republish(id);
  }

  async signInEnded(id: string, was: string | null): Promise<void> {
    const row = this.renewable(id, was);
    if (!row) return;
    this.setSignIn(row, 'expired');
    this.events.record('skills', id, 'updated');
  }

  private renewable(id: string, was: string | null): SkillRow | null {
    const row = this.db.select().from(skills).where(eq(skills.id, id)).get();
    return row && parseConnection(row).oauth === 'signed_in' && this.secrets.readSignIn(id) === was ? row : null;
  }

  private setSignIn(row: SkillRow, oauth: 'signed_in' | 'expired', token?: string, signIn?: string): void {
    if (signIn !== undefined) this.secrets.writeSignIn(row.id, signIn);
    const connection = { ...parseConnection(row), oauth, ...(token === undefined ? {} : { bearer_token_env: token }) };
    this.db
      .update(skills)
      .set({ connection: JSON.stringify(this.secrets.redactConnection(row.id, connection)), updated_at: new Date() })
      .where(eq(skills.id, row.id))
      .run();
  }

  async remove(id: string): Promise<void> {
    this.getRow(id); // 404 if missing
    // Assignments (agent_skills) are cleared first - a dangling skill_id in
    // that table with no skills row would break the later
    // materialize/uninstall step's "which agents need this" query.
    const unassigned = this.db
      .delete(agentSkills)
      .where(eq(agentSkills.skill_id, id))
      .returning()
      .all();
    this.db.delete(skills).where(eq(skills.id, id)).run();
    this.secrets.deleteAll(id);
    // The assignments this cascade removed are their own events: a follower
    // that only mirrors agent_skills (the gateway does) would otherwise keep
    // handing the skill to those agents until some unrelated edit.
    for (const link of unassigned) {
      this.events.record('agent_skills', pairId(link.agent_id, id), 'deleted');
    }
    this.events.record('skills', id, 'deleted');
    await this.pushToGateway(
      'DELETE',
      `/v1/skills/${encodeURIComponent(id)}`,
      undefined,
      [404],
    );
  }

  // --- agent_skills assignment (AC3 in the Amadeus#13 spec) ---

  listForAgent(agentId: string): SkillView[] {
    const rows = this.db
      .select({ skill: skills })
      .from(agentSkills)
      .innerJoin(skills, eq(agentSkills.skill_id, skills.id))
      .where(eq(agentSkills.agent_id, agentId))
      .all();
    return rows.map((r) => toView(r.skill));
  }

  // assign/unassign push the agent's full updated skill_ids to the gateway
  // (AgentsService.pushSkillsSync) right after the agent_skills write -
  // without this, a skill assignment would only reach the gateway's
  // resolveBrandAndArgs/provisionCodexSkills on the NEXT unrelated agent
  // PUT (Amadeus#13 step 9). pushSkillsSync also 404s if agentId doesn't
  // exist, which assign/unassign didn't otherwise check.
  async assign(agentId: string, skillId: string): Promise<AgentSkillRow> {
    this.getRow(skillId); // 404 if the skill doesn't exist
    const existing = this.db
      .select()
      .from(agentSkills)
      .where(
        and(eq(agentSkills.agent_id, agentId), eq(agentSkills.skill_id, skillId)),
      )
      .get();
    if (existing) {
      await this.agentsService.pushSkillsSync(agentId); // still validates agentId
      return existing; // idempotent - already assigned
    }
    const row = this.db
      .insert(agentSkills)
      .values({ agent_id: agentId, skill_id: skillId })
      .returning()
      .get();
    await this.agentsService.pushSkillsSync(agentId);
    this.events.record('agent_skills', pairId(agentId, skillId), 'created');
    return row;
  }

  async unassign(agentId: string, skillId: string): Promise<void> {
    const removed = this.db
      .delete(agentSkills)
      .where(
        and(eq(agentSkills.agent_id, agentId), eq(agentSkills.skill_id, skillId)),
      )
      .run().changes;
    await this.agentsService.pushSkillsSync(agentId);
    // Unassigning what was never assigned changes nothing; an event for it
    // would wake every environment for a no-op.
    if (removed > 0) {
      this.events.record('agent_skills', pairId(agentId, skillId), 'deleted');
    }
  }

  // --- gateway sync (same best-effort pattern as AgentsService) ---

  private async syncAndPersist(
    row: SkillRow,
    method: string,
    path: string,
    body: unknown,
    extraOkStatuses: number[],
  ): Promise<SkillView> {
    const synced = await this.pushToGateway(method, path, body, extraOkStatuses);
    const finalRow = this.db
      .update(skills)
      .set({ gateway_synced: synced })
      .where(eq(skills.id, row.id))
      .returning()
      .get();
    return toView(finalRow);
  }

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

  // skillPushBody is what the gateway's future POST/PUT /v1/skills
  // receives - same shape as toView() minus the fields the gateway doesn't
  // need (gateway_synced/cleanup_failed are dashboard-backend-local
  // bookkeeping), with connection secrets RESOLVED back to real values
  // (resolveConnection) - the gateway needs working material to
  // materialize a --mcp-config/profile TOML immediately, it never reads
  // this DB or this secrets store directly. The gateway endpoint itself
  // lands in a later Amadeus#13 step (internal/skills wiring); until then
  // this call 404s/connection-refuses and gateway_synced simply stays
  // false, same as any other unreachable-gateway case this pattern already
  // handles.
  private skillPushBody(row: SkillRow) {
    const connection = row.connection
      ? this.secrets.resolveConnection(row.id, JSON.parse(row.connection))
      : null;
    return {
      id: row.id,
      name: row.name,
      description: row.description,
      type: row.type,
      source: row.source,
      active: row.active,
      botless: row.botless,
      repo_url: row.repo_url,
      ref: row.ref,
      tags: row.tags ? JSON.parse(row.tags) : [],
      content: row.content,
      connection,
      mcp_policy: row.mcp_policy ? JSON.parse(row.mcp_policy) : null,
    };
  }
}
