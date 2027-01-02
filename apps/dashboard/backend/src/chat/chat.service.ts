import { randomUUID } from 'node:crypto';
import { BadRequestException, ConflictException, Inject, Injectable, NotFoundException } from '@nestjs/common';
import { and, asc, desc, eq, getTableColumns, gte, inArray, isNotNull, isNull, like, lt, lte, ne, notInArray, or, sql, type SQLWrapper } from 'drizzle-orm';
import { chunkForBinding } from '../db/bound-variables';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import {
  agents,
  CHAT_PROJECT_COLORS,
  CHAT_PROJECT_ICONS,
  chatAttachmentReleaseQueue,
  chatMessages,
  chatProjects,
  chatSessions,
  projects,
  type ChatProjectColor,
  type ChatProjectIcon,
  type ChatProjectRow,
  type ChatSessionRow,
} from '../db/schema';
import { EventsService } from '../events/events.service';
import { ProjectSourcesService } from '../project-sources/project-sources.service';
import { isApiProvider } from '../providers/catalog';
import { isEffortShaped, supportsModelEffort } from './target-options';

const MAX_CHAT_MESSAGE_ATTACHMENTS = 10;
const MAX_CHAT_MESSAGE_ATTACHMENT_BYTES = 20 * 1024 * 1024;
const CHAT_PROJECT_PREVIEW_LENGTH = 160;
// A session reserved for a turn that has not produced a cli_session_id yet holds
// this prefix in that column; every list and search leaves such rows out.
const RESERVED_CLI_PREFIX = 'reserved:';
const ROUTINE_RESULT_PREFIX = 'routine-result:';
export const RESERVATION_TTL_MS = 24 * 60 * 60 * 1000;
const notReserved = () => sql`${chatSessions.cli_session_id} NOT LIKE ${`${RESERVED_CLI_PREFIX}%`}`;
// Keep deleted references queued for the gateway's 24-hour attachment-retention window so a long-running fork can persist shared refs first.
export const ATTACHMENT_RELEASE_DELAY_MS = 24 * 60 * 60 * 1000;
export const ATTACHMENT_RELEASE_BATCH_SIZE = 100;

export interface ChatMessageAttachment {
  id: string;
  name: string;
  kind: 'image' | 'pdf' | 'text' | 'audio' | 'video';
  mime: string;
  size: number;
}

export interface CreateChatSessionInput {
  agent_id?: string | null;
  brand: string;
  model?: string | null;
  account_id?: string | null;
  effort?: string | null;
  fast?: boolean | null;
  approval_mode?: string | null;
  project_id?: number | null;
  adhoc_workdir?: string | null;
  cli_session_id: string;
  title: string;
  parent_session_id?: number | null;
  chat_project_id?: number | null;
}

export type ReserveChatSessionInput = Omit<CreateChatSessionInput, 'cli_session_id'>;

export interface CreateChatProjectInput {
  name: string;
  icon: ChatProjectIcon;
  color: ChatProjectColor;
  instructions?: string;
  repo_id?: number | null;
}

export type UpdateChatProjectInput = Partial<CreateChatProjectInput>;

export interface ChatProjectRepo {
  id: number;
  name: string;
  repo_path: string;
  github_url: string | null;
  default_branch: string | null;
}

export type ChatProjectWithRepo = ChatProjectRow & { repo: ChatProjectRepo | null };

// Wire shape for one chat_messages row - deliberately snake_case (this
// schema's established convention, see CreateChatSessionInput above), NOT
// the frontend's own camelCase TranscriptItem. ChatTranscript.tsx maps
// between the two. The optional client id survives tail replacements; the
// database row id remains a separate revision token for optimistic writes.
export interface ChatMessageItem {
  id?: string;
  kind: string; // "user" | "text" | "tool" | "thinking" | "error" | "done"
  text?: string | null;
  tool?: string | null;
  input?: unknown;
  output?: string | null;
  is_error?: boolean | null;
  cost_usd?: number | null;
  input_tokens?: number | null;
  output_tokens?: number | null;
  attachments?: ChatMessageAttachment[] | null;
}

export interface PatchChatMessagesInput {
  from_seq: number;
  // The head the client last saw: how many rows, and the database id of the
  // last one (null when there are none). Any write to a row deletes and
  // re-inserts it and everything after it, so the last row's id changes with
  // every write of every kind - a revision that needs no schema change.
  expected_count: number;
  expected_last_id: number | null;
  items: ChatMessageItem[];
}

export interface ChatMessagesHead {
  count: number;
  last_id: number | null;
}

export interface ChatSearchMatch {
  kind: 'title' | 'message';
  seq: number | null;
  role: 'user' | 'assistant' | null;
  snippet: string;
  match_start: number;
  match_length: number;
}

export interface ChatSearchResult {
  id: number;
  title: string;
  brand: string;
  agent_id: string | null;
  project_id: number | null;
  created_at: Date;
  last_activity_at: Date;
  last_message_at: Date;
  match: ChatSearchMatch;
}

function chatSearchRole(kind: string | undefined): ChatSearchMatch['role'] {
  if (kind === 'user') return 'user';
  if (kind === 'text') return 'assistant';
  return null;
}

const DEFAULT_CHAT_SEARCH_LIMIT = 30;
const MAX_CHAT_SEARCH_LIMIT = 50;
const MAX_CHAT_SEARCH_QUERY_LENGTH = 200;
const CHAT_SEARCH_SNIPPET_LENGTH = 120;

function normalizeChatSearchQuery(value: unknown): string {
  if (typeof value !== 'string') throw new BadRequestException('q 1-200 karakter olmalı');
  const query = value.trim();
  if (query.length === 0 || Array.from(query).length > MAX_CHAT_SEARCH_QUERY_LENGTH) {
    throw new BadRequestException('q 1-200 karakter olmalı');
  }
  return query;
}

function parseChatSearchLimit(value: unknown): number {
  if (value === undefined || value === null) return DEFAULT_CHAT_SEARCH_LIMIT;
  const raw = typeof value === 'number' ? String(value) : value;
  if (typeof raw !== 'string' || !/^\d+$/.test(raw)) {
    throw new BadRequestException('limit pozitif bir tam sayı olmalı');
  }
  const limit = Number(raw);
  if (!Number.isSafeInteger(limit) || limit < 1) {
    throw new BadRequestException('limit pozitif bir tam sayı olmalı');
  }
  return Math.min(limit, MAX_CHAT_SEARCH_LIMIT);
}

// Scope of an agent_id search filter. undefined means no filter at all, which
// is what the desktop and mobile search send. A brand chat ("brand:claude",
// "brand:codex") or an empty value is a chat opened without an agent: the
// gateway names it by brand, but the row stores agent_id as NULL.
//
// 'all' is the gateway's recall scope all (H4.1d): the chats with no agent plus
// those of every agent that has a record in the agents table and is not
// memory_isolated, read at search time. A chat whose agent has no record (a
// deleted agent) is left out: whether it was isolated cannot be known.
type ChatSearchAgentScope =
  | { kind: 'any' }
  | { kind: 'none' }
  | { kind: 'agent'; agentId: string }
  | { kind: 'all'; excludeAgentIds: string[] };

// The optional search parameters beyond q, limit and agent_id. Only the
// gateway's recall sends them; the desktop and mobile search send none.
export interface ChatSearchOptions {
  scope?: unknown;
  exclude_agent_ids?: unknown;
  exclude_cli_session_id?: unknown;
}

const MAX_CHAT_SEARCH_EXCLUDED_AGENTS = 500;

function parseChatSearchAgentScope(value: unknown, options: ChatSearchOptions = {}): ChatSearchAgentScope {
  const { scope, exclude_agent_ids: excludeAgentIds } = options;
  if (scope !== undefined) {
    if (scope !== 'all') throw new BadRequestException('scope yalnız all olabilir');
    if (value !== undefined) throw new BadRequestException('scope=all ile agent_id birlikte kullanılamaz');
    return { kind: 'all', excludeAgentIds: parseExcludedAgentIds(excludeAgentIds) };
  }
  if (excludeAgentIds !== undefined) throw new BadRequestException('exclude_agent_ids yalnız scope=all ile kullanılır');
  if (value === undefined) return { kind: 'any' };
  if (typeof value !== 'string') throw new BadRequestException('agent_id tek bir metin olmalı');
  const agentId = value.trim();
  if (agentId === '' || agentId.startsWith('brand:')) return { kind: 'none' };
  return { kind: 'agent', agentId };
}

function parseExcludedAgentIds(value: unknown): string[] {
  if (value === undefined) return [];
  if (typeof value !== 'string') throw new BadRequestException('exclude_agent_ids virgülle ayrılmış tek bir metin olmalı');
  const ids = [...new Set(value.split(',').map((id) => id.trim()).filter((id) => id !== ''))];
  if (ids.length > MAX_CHAT_SEARCH_EXCLUDED_AGENTS) {
    throw new BadRequestException(`exclude_agent_ids en çok ${MAX_CHAT_SEARCH_EXCLUDED_AGENTS} kimlik alır`);
  }
  return ids;
}

function parseExcludedCliSessionId(value: unknown): string | undefined {
  if (value === undefined) return undefined;
  if (typeof value !== 'string') throw new BadRequestException('exclude_cli_session_id tek bir metin olmalı');
  const id = value.trim();
  return id === '' ? undefined : id;
}

function chatSearchAgentFilter(db: DrizzleDb, scope: ChatSearchAgentScope) {
  // create() stores a missing agent as NULL; '' is the same "no agent".
  const noAgent = () => or(isNull(chatSessions.agent_id), eq(chatSessions.agent_id, ''));
  switch (scope.kind) {
    case 'any':
      return undefined;
    case 'none':
      return noAgent();
    case 'agent':
      return eq(chatSessions.agent_id, scope.agentId);
    case 'all': {
      // An allow list from the agents table, not a deny list: an agent with
      // no record never qualifies. The caller's exclusions narrow it further.
      const visibleAgents = db.select({ id: agents.id })
        .from(agents)
        .where(and(
          eq(agents.memory_isolated, false),
          scope.excludeAgentIds.length > 0 ? notInArray(agents.id, scope.excludeAgentIds) : undefined,
        ));
      return or(noAgent(), inArray(chatSessions.agent_id, visibleAgents));
    }
  }
}

function escapeChatSearchLike(value: string): string {
  return value.replace(/\\/g, '\\\\').replace(/[%_]/g, '\\$&');
}

function trLowerSql(column: SQLWrapper) {
  // tr_lower is registered on the connection in createDb (db/client.ts).
  return sql`tr_lower(${column})`;
}

function lowercaseWithSourceOffsets(value: string): { lowered: string; starts: number[]; ends: number[] } {
  let lowered = '';
  let sourceOffset = 0;
  const starts: number[] = [];
  const ends: number[] = [];

  for (const character of value) {
    const lowerCharacter = character.toLocaleLowerCase('tr-TR');
    lowered += lowerCharacter;
    for (let index = 0; index < lowerCharacter.length; index += 1) {
      starts.push(sourceOffset);
      ends.push(sourceOffset + character.length);
    }
    sourceOffset += character.length;
  }

  return { lowered, starts, ends };
}

function createChatSearchSnippet(text: string, query: string): Pick<ChatSearchMatch, 'snippet' | 'match_start' | 'match_length'> {
  // NFC first, like tr_lower in SQL, so decomposed letters (I + U+0307) match
  // the same way in both places; the snippet is cut from the NFC text.
  const cleanText = text.normalize('NFC').replace(/\r\n?|\n/g, ' ');
  const cleanQuery = query.normalize('NFC').replace(/\r\n?|\n/g, ' ');
  const normalizedText = lowercaseWithSourceOffsets(cleanText);
  const normalizedQuery = cleanQuery.toLocaleLowerCase('tr-TR');
  const foundAt = normalizedText.lowered.indexOf(normalizedQuery);
  const hasMatch = foundAt >= 0 && normalizedQuery.length > 0;
  const matchAt = hasMatch ? normalizedText.starts[foundAt] : 0;
  const matchEnd = hasMatch
    ? normalizedText.ends[foundAt + normalizedQuery.length - 1]
    : matchAt + cleanQuery.length;
  const matchLength = matchEnd - matchAt;
  const targetLength = Math.max(CHAT_SEARCH_SNIPPET_LENGTH, matchLength + 24);
  const contextLength = targetLength - matchLength;
  let start = Math.max(0, matchAt - Math.floor(contextLength / 2));
  let end = Math.min(cleanText.length, start + targetLength);
  start = Math.max(0, end - targetLength);
  const leadingEllipsis = start > 0 ? '…' : '';
  const trailingEllipsis = end < cleanText.length ? '…' : '';

  return {
    snippet: `${leadingEllipsis}${cleanText.slice(start, end)}${trailingEllipsis}`,
    match_start: matchAt - start + (leadingEllipsis ? 1 : 0),
    match_length: matchLength,
  };
}

function assertNonEmptyString(value: unknown, field: string): void {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException(`${field} boş olamaz`);
  }
}

function assertOptionalNonEmptyString(value: unknown, field: string): void {
  if (value === undefined || value === null) return;
  assertNonEmptyString(value, field);
}

function assertChatProjectName(value: unknown): asserts value is string {
  if (typeof value !== 'string' || value.trim().length === 0 || Array.from(value).length > 80) {
    throw new BadRequestException('name 1-80 karakter olmalı');
  }
}

function assertChatProjectIcon(value: unknown): asserts value is ChatProjectIcon {
  if (typeof value !== 'string' || !(CHAT_PROJECT_ICONS as readonly string[]).includes(value)) {
    throw new BadRequestException('icon geçersiz');
  }
}

function assertChatProjectColor(value: unknown): asserts value is ChatProjectColor {
  if (typeof value !== 'string' || !(CHAT_PROJECT_COLORS as readonly string[]).includes(value)) {
    throw new BadRequestException('color geçersiz');
  }
}

function assertChatProjectInstructions(value: unknown): asserts value is string {
  if (typeof value !== 'string' || Array.from(value).length > 8000) {
    throw new BadRequestException('instructions en fazla 8000 karakter olabilir');
  }
}

function assertChatProjectId(value: unknown): asserts value is number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 1) {
    throw new BadRequestException('chat_project_id pozitif bir tam sayı olmalı');
  }
}

function assertRepoId(value: unknown): asserts value is number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 1) {
    throw new BadRequestException('repo_id pozitif bir tam sayı veya null olmalı');
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function validateMessageAttachments(value: unknown): ChatMessageAttachment[] | null | undefined {
  if (value === undefined) return undefined;
  if (value === null) return null;
  if (!Array.isArray(value) || value.length > MAX_CHAT_MESSAGE_ATTACHMENTS) {
    throw new BadRequestException(`attachments en fazla ${MAX_CHAT_MESSAGE_ATTACHMENTS} dosya içerebilir`);
  }
  const seen = new Set<string>();
  return value.map((attachment: unknown) => {
    if (!attachment || typeof attachment !== 'object' || Array.isArray(attachment)) {
      throw new BadRequestException('attachment metadata geçersiz');
    }
    const item = attachment as Record<string, unknown>;
    const { id, name, kind, mime, size } = item;
    if (typeof id !== 'string' || !/^[A-Za-z0-9_-]{32}$/.test(id) || seen.has(id)) {
      throw new BadRequestException('attachment id geçersiz');
    }
    if (typeof name !== 'string' || !name.trim() || name.length > 240
      || typeof mime !== 'string' || !mime.trim() || mime.length > 200) {
      throw new BadRequestException('attachment name veya mime geçersiz');
    }
    if (kind !== 'image' && kind !== 'pdf' && kind !== 'text' && kind !== 'audio' && kind !== 'video') {
      throw new BadRequestException('attachment kind geçersiz');
    }
    if (!Number.isSafeInteger(size) || (size as number) < 0 || (size as number) > MAX_CHAT_MESSAGE_ATTACHMENT_BYTES) {
      throw new BadRequestException('attachment size geçersiz');
    }
    seen.add(id);
    return { id, name, kind, mime, size: size as number };
  });
}

function messageAttachmentIds(rows: Array<{ attachments: string | null }>): Set<string> {
  const ids = new Set<string>();
  for (const row of rows) {
    if (row.attachments === null) continue;
    for (const attachment of JSON.parse(row.attachments) as ChatMessageAttachment[]) ids.add(attachment.id);
  }
  return ids;
}

// Call inside a transaction: a long id list takes more than one statement.
function queueReleases(tx: Pick<DrizzleDb, 'insert'>, ids: Iterable<string>): void {
  const queuedAt = new Date();
  const rows = [...ids].map((id) => ({ id, queued_at: queuedAt }));
  // Two columns per row, plus the queued_at of the conflict clause.
  for (const chunk of chunkForBinding(rows, 2, 1)) {
    tx.insert(chatAttachmentReleaseQueue)
      .values(chunk)
      .onConflictDoUpdate({ target: chatAttachmentReleaseQueue.id, set: { queued_at: queuedAt } })
      .run();
  }
}

function createChatProjectMessagePreview(text: string | null): string | null {
  if (text === null) return null;
  const characters = Array.from(text.replace(/\r\n?|\n/g, ' '));
  if (characters.length <= CHAT_PROJECT_PREVIEW_LENGTH) return characters.join('');
  return `${characters.slice(0, CHAT_PROJECT_PREVIEW_LENGTH - 1).join('')}…`;
}

// Amadeus#18 (sessions) + Amadeus#19 Dilim 1 (messages): list/create/remove
// manage chatSessions metadata rows; getMessages/replaceMessages manage the
// conversation content in chatMessages. See schema.ts's chatSessions doc
// for why a session row is only ever created AFTER a real cli_session_id
// exists, never before.
function parseJson(text: string): Record<string, unknown> | null {
  try {
    const value: unknown = JSON.parse(text);
    return value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

// Same automation source, whatever the key order of the JSON it came back in.
function sameSource(a: unknown, b: unknown): boolean {
  const pick = (v: unknown) => (v !== null && typeof v === 'object'
    ? JSON.stringify([(v as Record<string, unknown>).kind, (v as Record<string, unknown>).id, (v as Record<string, unknown>).name])
    : null);
  return pick(a) !== null && pick(a) === pick(b);
}

@Injectable()
export class ChatService {
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly events: EventsService,
  ) {}

  listChatProjects(): ChatProjectWithRepo[] {
    return this.db.select({
      ...getTableColumns(chatProjects),
      repo: {
        id: projects.id,
        name: projects.name,
        repo_path: projects.repo_path,
        github_url: projects.github_url,
        default_branch: projects.default_branch,
      },
    }).from(chatProjects)
      .leftJoin(projects, eq(projects.id, chatProjects.repo_id))
      // Existing sessions predate activity tracking; their creation time is
      // the only reliable historical lower bound, and only if they have a user message.
      .orderBy(desc(sql<number>`max(${chatProjects.updated_at}, coalesce((
        select max(${chatSessions.created_at}) from ${chatSessions}
        where ${chatSessions.chat_project_id} = ${chatProjects.id}
          and exists (select 1 from ${chatMessages}
            where ${chatMessages.chat_session_id} = ${chatSessions.id} and ${chatMessages.kind} = 'user')
      ), ${chatProjects.created_at}))`), desc(chatProjects.id))
      .all();
  }

  getChatProject(id: number): ChatProjectWithRepo {
    const row = this.db.select({
      ...getTableColumns(chatProjects),
      repo: {
        id: projects.id,
        name: projects.name,
        repo_path: projects.repo_path,
        github_url: projects.github_url,
        default_branch: projects.default_branch,
      },
    }).from(chatProjects)
      .leftJoin(projects, eq(projects.id, chatProjects.repo_id))
      .where(eq(chatProjects.id, id))
      .get();
    if (!row) throw new NotFoundException(`Sohbet projesi bulunamadı: ${id}`);
    return row;
  }

  createChatProject(input: CreateChatProjectInput): ChatProjectRow {
    if (!isRecord(input)) throw new BadRequestException('proje gövdesi geçersiz');
    assertChatProjectName(input.name);
    assertChatProjectIcon(input.icon);
    assertChatProjectColor(input.color);
    const instructions = input.instructions === undefined ? '' : input.instructions;
    assertChatProjectInstructions(instructions);
    const repoId = input.repo_id ?? null;
    if (repoId !== null) {
      assertRepoId(repoId);
      this.assertRepoAvailable(repoId);
    }
    const now = new Date();
    const row = this.db.insert(chatProjects).values({
      name: input.name,
      icon: input.icon,
      color: input.color,
      instructions,
      repo_id: repoId,
      created_at: now,
      updated_at: now,
    }).returning().get();
    this.events.record('chat_projects', String(row.id), 'created');
    return this.getChatProject(row.id);
  }

  updateChatProject(id: number, input: UpdateChatProjectInput): ChatProjectRow {
    this.getChatProject(id);
    if (!isRecord(input)) throw new BadRequestException('proje gövdesi geçersiz');
    const patch: Partial<Pick<ChatProjectRow, 'name' | 'icon' | 'color' | 'instructions' | 'repo_id'>> = {};
    if (Object.prototype.hasOwnProperty.call(input, 'name')) {
      assertChatProjectName(input.name);
      patch.name = input.name;
    }
    if (Object.prototype.hasOwnProperty.call(input, 'icon')) {
      assertChatProjectIcon(input.icon);
      patch.icon = input.icon;
    }
    if (Object.prototype.hasOwnProperty.call(input, 'color')) {
      assertChatProjectColor(input.color);
      patch.color = input.color;
    }
    if (Object.prototype.hasOwnProperty.call(input, 'instructions')) {
      assertChatProjectInstructions(input.instructions);
      patch.instructions = input.instructions;
    }
    if (Object.prototype.hasOwnProperty.call(input, 'repo_id')) {
      if (input.repo_id === null) {
        patch.repo_id = null;
      } else {
        assertRepoId(input.repo_id);
        this.assertRepoAvailable(input.repo_id, id);
        patch.repo_id = input.repo_id;
      }
    }
    if (Object.keys(patch).length === 0) {
      throw new BadRequestException('Güncellenecek en az bir alan gerekli');
    }
    const row = this.db.update(chatProjects)
      .set({ ...patch, updated_at: new Date() })
      .where(eq(chatProjects.id, id))
      .returning()
      .get();
    this.events.record('chat_projects', String(id), 'updated');
    return this.getChatProject(row.id);
  }

  touchChatProject(id: number): void {
    const row = this.db.update(chatProjects).set({ updated_at: new Date() })
      .where(eq(chatProjects.id, id)).returning({ id: chatProjects.id }).get();
    if (!row) throw new NotFoundException(`Sohbet projesi bulunamadı: ${id}`);
    this.events.record('chat_projects', String(id), 'updated');
  }

  removeChatProject(id: number): void {
    this.getChatProject(id);
    const detachedSessionIds = this.db.transaction((tx) => {
      const sessions = tx.select({ id: chatSessions.id })
        .from(chatSessions)
        .where(eq(chatSessions.chat_project_id, id))
        .all();
      tx.update(chatSessions)
        .set({ chat_project_id: null })
        .where(eq(chatSessions.chat_project_id, id))
        .run();
      new ProjectSourcesService(this.db).removeAllForProject(id, tx);
      tx.delete(chatProjects).where(eq(chatProjects.id, id)).run();
      return sessions.map((session) => session.id);
    });
    this.events.record('chat_projects', String(id), 'deleted');
    for (const sessionId of detachedSessionIds) {
      this.events.record('chat_sessions', String(sessionId), 'updated');
    }
  }

  listChatProjectSessions(id: number): Array<ChatSessionRow & { last_message_preview: string | null }> {
    this.getChatProject(id);
    return this.buildChatProjectSessionsQuery(id).all().map(({ messageText, ...session }) => ({
      ...session,
      last_message_preview: createChatProjectMessagePreview(messageText),
    }));
  }

  private buildChatProjectSessionsQuery(id: number) {
    const rankedMessages = this.db.select({
      sessionId: chatMessages.chat_session_id,
      text: chatMessages.text,
      messageRank: sql<number>`row_number() over (
        partition by ${chatMessages.chat_session_id}
        order by ${chatMessages.seq} desc
      )`.as('message_rank'),
    })
      .from(chatMessages)
      .where(and(
        inArray(chatMessages.kind, ['user', 'text']),
        inArray(chatMessages.chat_session_id, this.db.select({ id: chatSessions.id })
          .from(chatSessions)
          .where(eq(chatSessions.chat_project_id, id))),
      ))
      .as('ranked_project_messages');
    const latestMessages = this.db.select({
      sessionId: rankedMessages.sessionId,
      text: rankedMessages.text,
    })
      .from(rankedMessages)
      .where(eq(rankedMessages.messageRank, 1))
      .as('latest_project_messages');

    return this.db.select({
      ...getTableColumns(chatSessions),
      messageText: latestMessages.text,
    })
      .from(chatSessions)
      .leftJoin(latestMessages, eq(latestMessages.sessionId, chatSessions.id))
      .where(and(eq(chatSessions.chat_project_id, id), notReserved()))
      .orderBy(...byLastActivity());
  }

  updateSession(sessionId: number, input: { title?: unknown; chat_project_id?: unknown; approval_mode?: unknown; account_id?: unknown; archived?: unknown }): ChatSessionRow {
    const session = this.getRow(sessionId);
    if (session.cli_session_id.startsWith(ROUTINE_RESULT_PREFIX) && (input.approval_mode !== undefined || input.account_id !== undefined)) throw new ConflictException('Rutin sonucu salt okunurdur');
    const changes: Partial<typeof chatSessions.$inferInsert> = {};
    if (input.title !== undefined) {
      assertNonEmptyString(input.title, 'title');
      changes.title = (input.title as string).trim().slice(0, 60);
    }
    if (input.account_id !== undefined) {
      // The account a chat's next turn is sent with follows a move to another
      // account (H8.5b). Checked as insertSession does; an agent's chat takes
      // its account from the agent, never from the row.
      assertOptionalNonEmptyString(input.account_id, 'account_id');
      if (session.agent_id) throw new BadRequestException('agent_id ile model veya account_id kullanılamaz');
      changes.account_id = (input.account_id as string | null) ?? null;
    }
    if (input.chat_project_id !== undefined) {
      if (input.chat_project_id !== null) this.assertChatProjectExists(input.chat_project_id);
      changes.chat_project_id = input.chat_project_id as number | null;
    }
    if (input.approval_mode !== undefined) changes.approval_mode = normalizeApprovalMode(input.approval_mode);
    if (input.archived !== undefined) {
      if (typeof input.archived !== 'boolean') throw new BadRequestException('archived true ya da false olmalı');
      // Archiving again keeps the first time.
      changes.archived_at = input.archived ? session.archived_at ?? new Date() : null;
    }
    if (!Object.keys(changes).length) throw new BadRequestException('Güncellenecek sohbet ayarı yok');
    if (Object.entries(changes).every(([key, value]) => session[key as keyof ChatSessionRow] === value)) return session;
    const row = this.db.update(chatSessions).set(changes).where(eq(chatSessions.id, sessionId)).returning().get();
    this.events.record('chat_sessions', String(sessionId), 'updated');
    return row;
  }

  updateSessionChatProject(sessionId: number, chatProjectId: unknown): ChatSessionRow {
    return this.updateSession(sessionId, { chat_project_id: chatProjectId });
  }

  list(): ChatSessionRow[] {
    return this.db
      .select()
      .from(chatSessions)
      .where(notReserved())
      .orderBy(...byLastActivity())
      .all();
  }

  search(query: unknown, requestedLimit?: unknown, agentId?: unknown, options: ChatSearchOptions = {}): ChatSearchResult[] {
    const normalizedQuery = normalizeChatSearchQuery(query);
    const limit = parseChatSearchLimit(requestedLimit);
    const scope = parseChatSearchAgentScope(agentId, options);
    const excludeCliSessionId = parseExcludedCliSessionId(options.exclude_cli_session_id);
    const candidates = this.findSearchCandidates(normalizedQuery, limit, scope, excludeCliSessionId);
    if (candidates.length === 0) return [];

    const messageIds = candidates
      .filter((candidate) => !candidate.titleMatches)
      .map((candidate) => {
        if (candidate.messageId === null) throw new Error(`Arama mesajı bulunamadı: ${candidate.id}`);
        return candidate.messageId;
      });
    const messages = this.findSearchMessageTexts(messageIds);

    return candidates.map((candidate) => {
      const titleMatch = Boolean(candidate.titleMatches);
      const message = candidate.messageId === null ? undefined : messages.get(candidate.messageId);
      const matchedText = titleMatch ? candidate.title : message?.text;
      if (matchedText === undefined || matchedText === null) {
        throw new Error(`Arama eşleşme metni bulunamadı: ${candidate.id}`);
      }
      return {
        id: candidate.id,
        title: candidate.title,
        brand: candidate.brand,
        agent_id: candidate.agent_id,
        project_id: candidate.project_id,
        created_at: candidate.created_at,
        last_activity_at: candidate.last_activity_at ?? candidate.created_at,
        // chat_messages has no timestamp column; the activity time is the closest honest value.
        last_message_at: candidate.last_activity_at ?? candidate.created_at,
        match: {
          kind: titleMatch ? 'title' : 'message',
          seq: titleMatch ? null : candidate.messageSeq,
          role: titleMatch ? null : chatSearchRole(message?.kind),
          ...createChatSearchSnippet(matchedText, normalizedQuery),
        },
      };
    });
  }

  private findSearchCandidates(query: string, limit: number, scope: ChatSearchAgentScope, excludeCliSessionId?: string) {
    return this.buildSearchCandidatesQuery(query, limit, scope, excludeCliSessionId).all();
  }

  private buildSearchCandidatesQuery(
    query: string,
    limit: number,
    scope: ChatSearchAgentScope = { kind: 'any' },
    excludeCliSessionId?: string,
  ) {
    const pattern = `%${escapeChatSearchLike(query.normalize('NFC').toLocaleLowerCase('tr-TR'))}%`;
    const titleMatches = sql<boolean>`${trLowerSql(chatSessions.title)} LIKE ${pattern} ESCAPE '\\'`;

    const rankedMatches = this.db.select({
      sessionId: chatMessages.chat_session_id,
      messageId: chatMessages.id,
      seq: chatMessages.seq,
      matchRank: sql<number>`row_number() over (
        partition by ${chatMessages.chat_session_id}
        order by ${chatMessages.seq} desc
      )`.as('match_rank'),
    })
      .from(chatMessages)
      .where(and(
        inArray(chatMessages.kind, ['user', 'text']),
        isNotNull(chatMessages.text),
        sql`${trLowerSql(chatMessages.text)} LIKE ${pattern} ESCAPE '\\'`,
      ))
      .as('ranked_search_messages');
    const latestMatches = this.db.select({
      sessionId: rankedMatches.sessionId,
      messageId: rankedMatches.messageId,
      seq: rankedMatches.seq,
    })
      .from(rankedMatches)
      .where(eq(rankedMatches.matchRank, 1))
      .as('latest_search_messages');

    return this.db.select({
      id: chatSessions.id,
      title: chatSessions.title,
      brand: chatSessions.brand,
      agent_id: chatSessions.agent_id,
      project_id: chatSessions.project_id,
      created_at: chatSessions.created_at,
      last_activity_at: chatSessions.last_activity_at,
      titleMatches,
      messageId: latestMatches.messageId,
      messageSeq: latestMatches.seq,
    })
      .from(chatSessions)
      .leftJoin(latestMatches, eq(latestMatches.sessionId, chatSessions.id))
      // The agent filter sits before the limit, so another agent's busy
      // history cannot push the caller's own matches off the page.
      .where(and(
        notReserved(),
        chatSearchAgentFilter(this.db, scope),
        // The recalling chat itself (H4.1d): its own turns are not "the past".
        excludeCliSessionId === undefined ? undefined : ne(chatSessions.cli_session_id, excludeCliSessionId),
        or(titleMatches, isNotNull(latestMatches.messageId)),
      ))
      .orderBy(...byLastActivity())
      .limit(limit);
  }

  private findSearchMessageTexts(messageIds: number[]) {
    if (messageIds.length === 0) return new Map<number, { kind: string; text: string | null }>();
    const rows = this.db.select({
      id: chatMessages.id,
      kind: chatMessages.kind,
      text: chatMessages.text,
    })
      .from(chatMessages)
      .where(inArray(chatMessages.id, messageIds))
      .all();

    return new Map(rows.map((row) => [row.id, { kind: row.kind, text: row.text }]));
  }

  create(input: CreateChatSessionInput): ChatSessionRow {
    if (typeof input.cli_session_id === 'string' && input.cli_session_id.startsWith(ROUTINE_RESULT_PREFIX)) throw new BadRequestException('Ayrılmış sohbet kimliği');
    const row = this.insertSession(input);
    this.events.record('chat_sessions', String(row.id), 'created');
    return row;
  }

  // Gives a chat's first turn an id before its cli_session_id exists, so the
  // request can name its conversation. The row stays out of every list until
  // finalize; one nobody finalizes is dropped by the next reserve after a day.
  reserve(input: ReserveChatSessionInput): ChatSessionRow {
    this.dropStaleReservations();
    return this.insertSession({ ...input, cli_session_id: `${RESERVED_CLI_PREFIX}${randomUUID()}` });
  }

  finalize(id: number, input: { cli_session_id?: unknown }): ChatSessionRow {
    assertNonEmptyString(input?.cli_session_id, 'cli_session_id');
    const cliSessionId = input.cli_session_id as string;
    if (cliSessionId.startsWith(ROUTINE_RESULT_PREFIX)) throw new BadRequestException('Ayrılmış sohbet kimliği');
    if (cliSessionId.startsWith(RESERVED_CLI_PREFIX)) throw new BadRequestException('cli_session_id geçersiz');
    const session = this.getRow(id);
    if (!session.cli_session_id.startsWith(RESERVED_CLI_PREFIX)) {
      if (session.cli_session_id === cliSessionId) return session;
      throw new ConflictException('Sohbet kaydı zaten tamamlanmış');
    }
    // The chat appears when its turn ends, as it did before reservations.
    const row = this.db.update(chatSessions)
      .set({ cli_session_id: cliSessionId, created_at: new Date(), last_activity_at: new Date() })
      .where(eq(chatSessions.id, id)).returning().get();
    this.events.record('chat_sessions', String(id), 'created');
    return row;
  }

  private dropStaleReservations(now = new Date()): void {
    const stale = this.db.select({ id: chatSessions.id }).from(chatSessions)
      .where(and(sql`${chatSessions.cli_session_id} LIKE ${`${RESERVED_CLI_PREFIX}%`}`,
        lt(chatSessions.created_at, new Date(now.getTime() - RESERVATION_TTL_MS))))
      .all();
    for (const { id } of stale) {
      this.db.delete(chatMessages).where(eq(chatMessages.chat_session_id, id)).run();
      this.db.delete(chatSessions).where(eq(chatSessions.id, id)).run();
    }
  }

  // H3.6d: an agent's chat keeps an effort only when the agent is of an 'api'
  // brand (the gateway's native main chat); a claude/codex agent is refused
  // as before. Which levels the agent's model takes is the gateway's to
  // decide from the provider's own model list (it refuses the turn
  // otherwise), so only the value's shape is checked here.
  private agentTakesEffort(agentId: string, effort: string): boolean {
    const agent = this.db.select({ brand: agents.brand }).from(agents).where(eq(agents.id, agentId)).get();
    return agent !== undefined && isApiProvider(agent.brand) && isEffortShaped(effort);
  }

  private insertSession(input: CreateChatSessionInput): ChatSessionRow {
    const approvalMode = normalizeApprovalMode(input.approval_mode);
    assertNonEmptyString(input.brand, 'brand');
    assertNonEmptyString(input.cli_session_id, 'cli_session_id');
    assertNonEmptyString(input.title, 'title');
    assertOptionalNonEmptyString(input.model, 'model');
    assertOptionalNonEmptyString(input.account_id, 'account_id');
    const hasAgentTarget = Boolean(input.agent_id);
    if (hasAgentTarget && (input.model != null || input.account_id != null)) {
      throw new BadRequestException('agent_id ile model veya account_id kullanılamaz');
    }
    if (input.effort !== undefined && input.effort !== null
      && (typeof input.effort !== 'string'
        || (hasAgentTarget
          ? !this.agentTakesEffort(input.agent_id as string, input.effort)
          : !supportsModelEffort(input.brand, input.effort)))) {
      throw new BadRequestException('bu marka için efor seçimi geçersiz');
    }
    if (input.fast !== undefined && input.fast !== null && typeof input.fast !== 'boolean') {
      throw new BadRequestException('fast boolean olmalı');
    }
    if (input.fast === true && hasAgentTarget) {
      throw new BadRequestException('agent_id ile fast kullanılamaz');
    }
    if (input.fast === true && input.brand !== 'claude' && input.brand !== 'codex') {
      throw new BadRequestException('bu marka fast modunu desteklemiyor');
    }
    let projectId = input.project_id ?? null;
    if (input.chat_project_id !== undefined && input.chat_project_id !== null) {
      const chatProject = this.assertChatProjectExists(input.chat_project_id);
      if (chatProject.repo_id !== null) {
        // The current client always sends project_id (null when no repo was
        // picked); an explicit ad-hoc folder keeps the turn's own workdir.
        if (input.project_id === undefined || input.project_id === null) {
          if (!input.adhoc_workdir) projectId = chatProject.repo_id;
        } else if (input.project_id !== chatProject.repo_id) {
          throw new BadRequestException('project_id, sohbet projesinin bağlı repo_id değeriyle çelişiyor');
        }
      }
    }

    const row = this.db
      .insert(chatSessions)
      .values({
        agent_id: input.agent_id ?? null,
        brand: input.brand,
        model: input.model ?? null,
        account_id: input.account_id ?? null,
        effort: input.effort ?? null,
        fast: input.fast ?? null,
        approval_mode: approvalMode,
        project_id: projectId,
        chat_project_id: input.chat_project_id ?? null,
        adhoc_workdir: input.adhoc_workdir ?? null,
        cli_session_id: input.cli_session_id,
        // 60-char cap (spec's chosen title-derivation rule) - a raw prompt
        // could be arbitrarily long, and this is a list-row label, not the
        // message itself.
        title: input.title.slice(0, 60),
        created_at: new Date(),
        parent_session_id: input.parent_session_id ?? null,
      })
      .returning()
      .get();
    return row;
  }

  remove(id: number): void {
    const removed = this.getRow(id);
    this.db.transaction((tx) => {
      const removedMessages = tx.select({ attachments: chatMessages.attachments })
        .from(chatMessages).where(eq(chatMessages.chat_session_id, id)).all();
      queueReleases(tx, messageAttachmentIds(removedMessages));
      tx.delete(chatMessages).where(eq(chatMessages.chat_session_id, id)).run();
      tx.delete(chatSessions).where(eq(chatSessions.id, id)).run();
    });
    // A reservation was never announced, so its removal is not either.
    if (!removed.cli_session_id.startsWith(RESERVED_CLI_PREFIX)) this.events.record('chat_sessions', String(id), 'deleted');
  }

  queueAttachmentRelease(ids: string[]): void {
    if (ids.length === 0) return;
    this.db.transaction((tx) => queueReleases(tx, new Set(ids)));
  }

  releaseDueAttachments(now = new Date()): string[] {
    const cutoff = new Date(now.getTime() - ATTACHMENT_RELEASE_DELAY_MS);
    return this.db.transaction((tx) => {
      // References saved after this snapshot but before gateway release can race; closing it needs a gateway/backend lock.
      const messages = tx.select({ attachments: chatMessages.attachments })
        .from(chatMessages).where(isNotNull(chatMessages.attachments)).all();
      const referenced = messageAttachmentIds(messages);

      while (true) {
        const due = tx.select({ id: chatAttachmentReleaseQueue.id })
          .from(chatAttachmentReleaseQueue)
          .where(lte(chatAttachmentReleaseQueue.queued_at, cutoff))
          .orderBy(asc(chatAttachmentReleaseQueue.queued_at), asc(chatAttachmentReleaseQueue.id))
          .limit(ATTACHMENT_RELEASE_BATCH_SIZE)
          .all();
        if (due.length === 0) return [];

        const referencedDueIds = due.map(({ id }) => id).filter((id) => referenced.has(id));
        if (referencedDueIds.length > 0) {
          tx.delete(chatAttachmentReleaseQueue)
            .where(inArray(chatAttachmentReleaseQueue.id, referencedDueIds)).run();
        }
        const releasable = due.map(({ id }) => id).filter((id) => !referenced.has(id));
        if (releasable.length > 0) return releasable;
      }
    });
  }

  acknowledgeReleasedAttachments(ids: string[]): void {
    if (ids.length === 0) return;
    this.db.transaction((tx) => {
      for (const chunk of chunkForBinding(ids, 1)) {
        tx.delete(chatAttachmentReleaseQueue)
          .where(inArray(chatAttachmentReleaseQueue.id, chunk)).run();
      }
    });
  }

  // Amadeus#19 Dilim 1: ordered messages for one conversation, empty array
  // (not 404) when the session exists but has none yet (e.g. its first
  // turn is still streaming and hasn't reached "done").
  getMessages(chatSessionId: number): ChatMessageItem[] {
    this.getRow(chatSessionId);
    return this.db
      .select()
      .from(chatMessages)
      .where(eq(chatMessages.chat_session_id, chatSessionId))
      .orderBy(asc(chatMessages.seq))
      .all()
      .map((row) => ({
        id: row.stable_id ?? `stored:${chatSessionId}:${row.id}`,
        kind: row.kind,
        text: row.text,
        tool: row.tool,
        input: row.input !== null ? (JSON.parse(row.input) as unknown) : undefined,
        output: row.output,
        is_error: row.is_error,
        cost_usd: row.cost_usd,
        input_tokens: row.input_tokens,
        output_tokens: row.output_tokens,
        ...(row.attachments !== null ? { attachments: JSON.parse(row.attachments) as ChatMessageAttachment[] } : {}),
      }));
  }

  getMessagesSnapshot(chatSessionId: number): ChatMessagesHead & { items: ChatMessageItem[] } {
    // A separate head request could describe a newer transcript than the one
    // being merged. Both reads must share the same SQLite snapshot.
    return this.db.transaction(() => ({
      items: this.getMessages(chatSessionId),
      ...this.readHead(this.db, chatSessionId),
    }));
  }

  // Full replace - the client now saves through patchMessages, whose from_seq is
  // the first index that differs from what it last saved, so an item updated in
  // place (the TodoWrite case below) is still caught. A completed turn's TodoWrite
  // item may have been updated in place (2026-08-28 dogfood fix, see
  // transcript.ts's todoItemId doc) rather than appended, so "append what's
  // new since last flush" would silently miss that update on a later turn.
  // Sending the whole current list each time sidesteps diffing entirely.
  replaceMessages(chatSessionId: number, items: ChatMessageItem[]): ChatMessagesHead {
    return this.writeMessages(chatSessionId, 0, items);
  }

  // Incremental save: rows before from_seq are never read or touched, rows from
  // from_seq on are replaced by items. A plain append sends from_seq equal to
  // expected_count; an edit that rewrites history sends a smaller one.
  // expected_count and expected_last_id describe what the client believes is
  // stored: if another writer got in between (an append, or a rewrite that kept
  // the same length), they differ and nothing is written (409), so the client
  // re-reads and merges the current transcript before trying a guarded append.
  patchMessages(chatSessionId: number, input: PatchChatMessagesInput): ChatMessagesHead {
    if (!input || typeof input !== 'object' || !Array.isArray(input.items)) {
      throw new BadRequestException('items bir dizi olmalı');
    }
    const { from_seq: fromSeq, expected_count: expectedCount } = input;
    if (!Number.isSafeInteger(fromSeq) || fromSeq < 0) {
      throw new BadRequestException('from_seq negatif olmayan bir tam sayı olmalı');
    }
    if (!Number.isSafeInteger(expectedCount) || expectedCount < 0) {
      throw new BadRequestException('expected_count negatif olmayan bir tam sayı olmalı');
    }
    if (fromSeq > expectedCount) {
      throw new BadRequestException('from_seq expected_count değerini aşamaz');
    }
    const expectedLastId = input.expected_last_id;
    if (expectedLastId !== null && (!Number.isSafeInteger(expectedLastId) || expectedLastId < 1)) {
      throw new BadRequestException('expected_last_id pozitif bir tam sayı ya da null olmalı');
    }
    if ((expectedCount === 0) !== (expectedLastId === null)) {
      throw new BadRequestException('expected_last_id yalnızca boş sohbette null olabilir');
    }
    return this.writeMessages(chatSessionId, fromSeq, input.items, { count: expectedCount, last_id: expectedLastId });
  }

  // `input.source` marks a text row as an automation's result, and the model
  // is told to read such rows as data. Only the backend writes that row (stable
  // id routine-result:<run>), so a client's own text row keeps the mark only
  // when it is that very row, unchanged. Anything else loses the key.
  private dropUntrustedSources(
    tx: Pick<DrizzleDb, 'select'>,
    chatSessionId: number,
    rows: { kind: string; stable_id: string | null; input: string | null }[],
  ): void {
    const marked = rows.filter((row) => row.kind === 'text' && row.input !== null && row.input.includes('"source"'));
    if (marked.length === 0) return;
    const written = new Map<string, unknown>();
    const stored = tx.select({ stable_id: chatMessages.stable_id, input: chatMessages.input }).from(chatMessages)
      .where(and(eq(chatMessages.chat_session_id, chatSessionId), like(chatMessages.stable_id, 'routine-result:%'))).all();
    for (const row of stored) {
      const source = row.stable_id && row.input ? parseJson(row.input)?.source : undefined;
      if (source !== undefined) written.set(row.stable_id!, source);
    }
    for (const row of marked) {
      const parsed = parseJson(row.input!);
      if (!parsed || !('source' in parsed)) continue;
      const trusted = row.stable_id !== null && written.has(row.stable_id)
        && sameSource(written.get(row.stable_id), parsed.source);
      if (trusted) continue;
      const { source: _dropped, ...rest } = parsed;
      void _dropped;
      row.input = Object.keys(rest).length > 0 ? JSON.stringify(rest) : null;
    }
  }

  private writeMessages(
    chatSessionId: number,
    fromSeq: number,
    items: ChatMessageItem[],
    expected?: ChatMessagesHead,
  ): ChatMessagesHead {
    const session = this.getRow(chatSessionId);
    if (session.cli_session_id.startsWith(ROUTINE_RESULT_PREFIX)) throw new ConflictException('Rutin sonucu salt okunurdur');
    const inputs = items.map((item, index) => {
      if (item.id !== undefined && (typeof item.id !== 'string' || !item.id || item.id.length > 200)) {
        throw new BadRequestException('Mesaj id boş olmayan, en fazla 200 karakterli bir metin olmalı');
      }
      const attachments = validateMessageAttachments(item.attachments);
      return {
        chat_session_id: chatSessionId,
        stable_id: item.id ?? null,
        seq: fromSeq + index,
        kind: item.kind,
        text: item.text ?? null,
        tool: item.tool ?? null,
        input: item.input !== undefined ? JSON.stringify(item.input) : null,
        output: item.output ?? null,
        is_error: item.is_error ?? null,
        cost_usd: item.cost_usd ?? null,
        input_tokens: item.input_tokens ?? null,
        output_tokens: item.output_tokens ?? null,
        attachments,
      };
    });

    // better-sqlite3 transactions are synchronous - the callback itself
    // (not a Promise) is what drizzle wraps in BEGIN/COMMIT.
    const head = this.db.transaction((tx) => {
      if (expected !== undefined) {
        const stored = this.readHead(tx, chatSessionId);
        if (stored.count !== expected.count || stored.last_id !== expected.last_id) {
          throw new ConflictException(
            `Sohbet başka bir yerde değişmiş: kayıtlı ${stored.count} mesaj (son id ${stored.last_id}), ` +
            `beklenen ${expected.count} (son id ${expected.last_id})`,
          );
        }
      }
      const before = this.readHead(tx, chatSessionId);
      const lastBefore = this.readLast(tx, chatSessionId);
      // Only the rows from fromSeq on are replaced, so only they can lose an attachment.
      const existingRows = tx.select({
        seq: chatMessages.seq,
        stable_id: chatMessages.stable_id,
        kind: chatMessages.kind,
        text: chatMessages.text,
        attachments: chatMessages.attachments,
      })
        .from(chatMessages)
        .where(and(eq(chatMessages.chat_session_id, chatSessionId), gte(chatMessages.seq, fromSeq))).all();
      const existingBySeq = new Map(existingRows.map((row) => [row.seq, row]));
      // DB auto-ids change on every replacement. seq locates the same transcript
      // slot; kind/text verify that omitted attachments and stable ids did not shift rows.
      const rows = inputs.map(({ seq, attachments, ...item }) => {
        const previous = existingBySeq.get(seq);
        const sameSlot = previous?.kind === item.kind && previous.text === item.text;
        const inheritedAttachments = sameSlot ? previous.attachments : null;
        return {
          ...item,
          seq,
          stable_id: item.stable_id ?? (sameSlot ? previous.stable_id : null),
          attachments: attachments === undefined
            ? inheritedAttachments
            : attachments === null ? null : JSON.stringify(attachments),
        };
      });
      this.dropUntrustedSources(tx, chatSessionId, rows);
      const oldIds = messageAttachmentIds(existingRows);
      const newIds = messageAttachmentIds(rows);
      let releasedIds = [...oldIds].filter((id) => !newIds.has(id));
      // The untouched head is read only when the tail really dropped an
      // attachment: a plain append must not cost a scan of the whole history.
      if (releasedIds.length > 0 && fromSeq > 0) {
        const keptIds = messageAttachmentIds(tx.select({ attachments: chatMessages.attachments })
          .from(chatMessages)
          .where(and(eq(chatMessages.chat_session_id, chatSessionId), lt(chatMessages.seq, fromSeq))).all());
        releasedIds = releasedIds.filter((id) => !keptIds.has(id));
      }
      queueReleases(tx, releasedIds);
      tx.delete(chatMessages)
        .where(and(eq(chatMessages.chat_session_id, chatSessionId), gte(chatMessages.seq, fromSeq))).run();
      // Every row has the same keys, and each key binds one variable (null too).
      // Statements run in seq order, so the auto-ids still follow the transcript.
      if (rows.length > 0) {
        for (const chunk of chunkForBinding(rows, Object.keys(rows[0]).length)) tx.insert(chatMessages).values(chunk).run();
      }
      const after = this.readHead(tx, chatSessionId);
      // Activity is a longer transcript or a changed last row; saving the same
      // transcript again (a flush mid-turn that adds nothing) must not move the chat.
      const lastAfter = this.readLast(tx, chatSessionId);
      if (after.count > before.count || JSON.stringify(lastAfter ?? null) !== JSON.stringify(lastBefore ?? null)) {
        tx.update(chatSessions).set({ last_activity_at: new Date(), archived_at: null }).where(eq(chatSessions.id, chatSessionId)).run();
      }
      // The caller must remember this write's revision, even if a different
      // process changes the transcript immediately after the commit.
      return after;
    });
    // Recorded after the commit, never inside it: EventsService.record writes
    // through this same connection, so a rolled-back event would still have
    // been pushed to every client, and SQLite would hand its id to the next
    // real event - which the client, holding that id as its cursor, would
    // then skip. The transcript is addressed by its session everywhere on
    // the wire, so a message flush is an update of that session.
    this.events.record('chat_sessions', String(chatSessionId), 'updated');
    return head;
  }

  // Every stored content column of the last row, so a change of any of them counts as activity (not id, seq or stable_id).
  private readLast(db: Pick<DrizzleDb, 'select'>, chatSessionId: number) {
    return db.select({
      kind: chatMessages.kind, text: chatMessages.text, tool: chatMessages.tool, input: chatMessages.input,
      output: chatMessages.output, is_error: chatMessages.is_error, cost_usd: chatMessages.cost_usd,
      input_tokens: chatMessages.input_tokens, output_tokens: chatMessages.output_tokens, attachments: chatMessages.attachments,
    }).from(chatMessages)
      .where(eq(chatMessages.chat_session_id, chatSessionId)).orderBy(desc(chatMessages.seq)).limit(1).get();
  }

  private readHead(db: Pick<DrizzleDb, 'select'>, chatSessionId: number): ChatMessagesHead {
    const count = db.select({ count: sql<number>`count(*)` })
      .from(chatMessages).where(eq(chatMessages.chat_session_id, chatSessionId)).get()?.count ?? 0;
    const last = db.select({ id: chatMessages.id }).from(chatMessages)
      .where(eq(chatMessages.chat_session_id, chatSessionId))
      .orderBy(desc(chatMessages.seq)).limit(1).get();
    return { count, last_id: last?.id ?? null };
  }

  // The gateway proxy binds a device's conversation_id (chat-<id>) to a chat
  // row with this; a removed chat has no row.
  chatSessionExists(id: number): boolean {
    return (
      this.db
        .select({ id: chatSessions.id })
        .from(chatSessions)
        .where(eq(chatSessions.id, id))
        .get() !== undefined
    );
  }

  private getRow(id: number): ChatSessionRow {
    const row = this.db
      .select()
      .from(chatSessions)
      .where(eq(chatSessions.id, id))
      .get();
    if (!row) throw new NotFoundException(`Sohbet kaydı bulunamadı: ${id}`);
    return row;
  }

  private assertChatProjectExists(id: unknown): ChatProjectRow {
    assertChatProjectId(id);
    const row = this.db.select().from(chatProjects)
      .where(eq(chatProjects.id, id))
      .get();
    if (!row) throw new BadRequestException('chat_project_id bulunamadı');
    return row;
  }

  private assertRepoAvailable(repoId: number, exceptChatProjectId?: number): void {
    const repo = this.db.select({ id: projects.id })
      .from(projects)
      .where(eq(projects.id, repoId))
      .get();
    if (!repo) throw new ConflictException('Repo bulunamadı veya başka bir sohbet projesine bağlı');

    const linkedProject = this.db.select({ id: chatProjects.id })
      .from(chatProjects)
      .where(eq(chatProjects.repo_id, repoId))
      .get();
    if (linkedProject && linkedProject.id !== exceptChatProjectId) {
      throw new ConflictException('Repo bulunamadı veya başka bir sohbet projesine bağlı');
    }
  }
}

// The chat list's order: the last activity, newest first; a chat without one
// (an older row) counts from its creation. The id settles ties, so the order is stable.
export function byLastActivity() {
  return [desc(sql`coalesce(${chatSessions.last_activity_at}, ${chatSessions.created_at})`), desc(chatSessions.id)] as const;
}

function normalizeApprovalMode(value: unknown): string | null {
  if (value === undefined || value === null || value === '') return null;
  if (value === 'ask' || value === 'auto_risky' || value === 'full_auto') return value;
  throw new BadRequestException('Geçersiz onay modu');
}
