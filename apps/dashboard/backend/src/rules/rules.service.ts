import {
  BadRequestException,
  ConflictException,
  HttpStatus,
  Inject,
  Injectable,
  NotFoundException,
  OnModuleDestroy,
  OnModuleInit,
  Optional,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { and, desc, eq, gt, gte, isNotNull, lt, lte, or, sql } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import {
  AGENT_RULE_LIFETIME_MS,
  AGENT_RULE_MAX_RUNS_PER_HOUR,
  AGENT_RULE_WINDOW_MS,
  assertAgentInput,
  assertAgentRule,
  refuseAgentDelivery,
} from './agent-rule-limits';
import type { RequestIdentity } from '../devices/auth-identity';
import {
  EventsService,
  type ChangeCollection,
  type ChangeKind,
} from '../events/events.service';
import {
  supportsModelEffort,
  supportsModelTargetBrand,
} from '../chat/target-options';
import {
  agentSkills,
  agents,
  chatMessages,
  chatSessions,
  deviceEnrollments,
  projects,
  agentRuleFireLog,
  routineNoticeLog,
  ruleAuditLog,
  ruleRuns,
  rules,
  skills,
  tasks,
  type RoutineDeliveryTarget,
  type RoutineSource,
  type RuleRow,
  type RuleRunRow,
  type TaskRow,
} from '../db/schema';
import {
  computeNextRunAfterDue,
  computeNextRunAt,
  EMAIL_UNREAD_STATUS,
  isSourcedEventTrigger,
  isStatusTrigger,
  type ScheduleTriggerConfig,
  type TriggerConfig,
} from './rule-schedule';
import { eventTriggerMatches, parseIncomingEvent } from './rule-event';
import { CONNECTOR_DELIVERY_SKILL_IDS, plannedDelivery, type DeliveryAttempt } from './rule-delivery';
import {
  NOTICE_LOG_KEEP_MS,
  NOTICE_OWNER_HOUR_MAX,
  NOTICE_RULE_HOUR_MAX,
  NOTICE_RUN_MAX,
  NOTICE_WINDOW_MS,
  noticeLedger,
  noticeRefusal,
  noticeSourceName,
  type NoticeLedgerEntry,
  type RoutineNotice,
  type RoutineNoticeReceipt,
  type TaskClaimContext,
} from './routine-notice';
import { failedRuleRunSql, pendingRuleRunSql, successfulRuleRunSql } from './rule-run-summary';
import {
  isOpenWorkStatus,
  openWorkTitle,
  presentOpenWork,
  type OpenWorkItem,
  type OpenWorkSnapshot,
} from './open-work';
import { appendUntrustedSourceData, messageItemKey } from './untrusted-source-data';
import {
  matchingUnreadMessages,
  nextStatusState,
  publicUnreadPayload,
  shouldRemind,
  statusTriggerMatches,
  type UnreadSnapshot,
  type RuleStatusState,
} from './rule-status';
import {
  assertNonEmpty,
  assertTimezone,
  assertTriggerKind,
  parseTriggerConfig,
  type TriggerKind,
} from './rule-validation';
import { parsePreApproved, preApprovalWarnings } from '../tasks/pre-approved';
import { REVIEW_PENDING, TASK_CANCELLED, VERIFICATION_ACCEPTED } from '../tasks/task-review-markers';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';
import { GmailAuthService } from '../gmail/gmail-auth.service';
import { GMAIL_SOURCE_SKILL_ID } from '../gmail/gmail-mailbox';
import { DISCORD_ACCOUNT_ID, DiscordBotService, isDiscordChannelId } from '../discord/discord-bot';
import { SkillSecretsService } from '../skills/skill-secrets.service';
import {
  observeToolName,
  unreadPayloadFromObserve,
} from './connector-observe';

type RuleTransaction = Parameters<Parameters<DrizzleDb['transaction']>[0]>[0];
type RuleWriter = Pick<RuleTransaction, 'insert' | 'update' | 'select' | 'delete'>;
type RoutinePermissionSelection = Pick<
  RuleRow,
  | 'mode'
  | 'requested_agent_id'
  | 'target_agent_id'
  | 'sources'
  | 'delivery_targets'
>;

const SCHEDULER_INTERVAL_MS = 60_000;
// A finished routine's connector message is normally sent right after the review
// accepts it. If the process died in between, the attempt stays pending_result;
// the scheduler picks such runs up again, but only once they are old enough that
// the original send cannot still be in flight, and not beyond this window.
const REDELIVERY_GRACE_MS = 2 * 60_000;
const REDELIVERY_WINDOW_MS = 7 * 24 * 60 * 60_000;
const MISFIRE_TOLERANCE_MS = 60 * 60_000;
export const MAX_CHAIN_DEPTH = 5;
const MAX_RUN_TASK_ERROR_LENGTH = 500;
const MAX_RUN_TASK_OUTPUT_LENGTH = 4_000;
const DEFAULT_PAGE_SIZE = 20;
const MAX_PAGE_SIZE = 100;
const DAY_MS = 24 * 60 * 60_000;
const RULE_RUNNER_TYPES = ['desktop', 'server', 'any'] as const;
const LOCAL_IDENTITY: RequestIdentity = {
  kind: 'local',
  id: 'local',
  name: 'local',
};

export interface CreateRuleInput {
  name: string;
  enabled?: boolean;
  trigger_kind: string;
  trigger_config: unknown;
  prompt: string;
  requested_agent_id?: string | null;
  mode?: string;
  project_id?: number | null;
  target_agent_id?: string | null;
  target_brand?: string | null;
  target_model?: string | null;
  target_account_id?: string | null;
  target_effort?: string | null;
  target_fast?: boolean | null;
  runner?: string;
  pre_approved?: unknown;
  sources?: unknown;
  delivery_targets?: unknown;
  timezone: string;
  // Who set the rule up (H7.2a). Create only; the gateway's claim, which the
  // backend cannot verify.
  created_via?: string;
  created_session_id?: string | null;
  created_agent_id?: string | null;
  // H7.2d, an agent's rule only: where its accepted result is written, and the
  // saved chat ("chat-<n>") that made it. The gateway's claim: the chat is
  // looked up, and a rule whose chat is not there goes to the result chat.
  deliver_to?: unknown;
  created_conversation_id?: unknown;
}

const SOURCE_ID_MAX = 200;

// What a rule's response carries: the row, with a NULL source (a rule from
// before the column) read as the user's own.
export type PublicRule = Omit<RuleRow, 'created_via'> & {
  created_via: 'user' | 'agent';
  // H7.2b: the rule's end of life has passed (an agent's repeating rule closes
  // itself); the scheduler turns it off at its next tick.
  expired: boolean;
  // H7.2d: where the accepted result is written.
  delivers_to: 'origin_chat' | 'result_chat' | null;
};

function deliversTo(targets: RoutineDeliveryTarget[]): PublicRule['delivers_to'] {
  if (targets.some((target) => target.type === 'origin_chat')) return 'origin_chat';
  return targets.some((target) => target.type === 'agent_chat') ? 'result_chat' : null;
}

function publicRule(row: RuleRow, now = new Date()): PublicRule {
  return {
    ...row,
    delivers_to: deliversTo(row.delivery_targets),
    created_via: row.created_via === 'agent' ? 'agent' : 'user',
    expired: row.expires_at != null && row.expires_at.getTime() <= now.getTime(),
  };
}

interface RuleSource {
  created_via: 'user' | 'agent' | null;
  created_session_id: string | null;
  created_agent_id: string | null;
}

function sourceId(value: unknown, field: string): string | null {
  if (value === undefined || value === null) return null;
  if (typeof value !== 'string') {
    throw new BadRequestException(`${field} metin olmalı`);
  }
  const trimmed = value.trim();
  if (trimmed.length > SOURCE_ID_MAX) {
    throw new BadRequestException(
      `${field} en fazla ${SOURCE_ID_MAX} karakter olabilir`,
    );
  }
  return trimmed === '' ? null : trimmed;
}

// The agent-only delivery fields of a create. The conversation id is the
// gateway's claim: a malformed one is the same as none (the result chat).
function parseAgentDelivery(
  input: CreateRuleInput,
  byAgent: boolean,
): { deliverTo: 'origin_chat' | 'result_chat'; conversationId: number | null } {
  const { deliver_to: to, created_conversation_id: conversation } = input;
  if (!byAgent) {
    if ((to !== undefined && to !== null) || (conversation !== undefined && conversation !== null)) {
      throw new BadRequestException('deliver_to ve created_conversation_id yalnız botun kurduğu işte kullanılır');
    }
    return { deliverTo: 'result_chat', conversationId: null };
  }
  if (to !== undefined && to !== null && to !== 'origin_chat' && to !== 'result_chat') {
    throw new BadRequestException('deliver_to origin_chat veya result_chat olmalı');
  }
  if (conversation !== undefined && conversation !== null && typeof conversation !== 'string') {
    throw new BadRequestException('created_conversation_id metin olmalı');
  }
  const match = typeof conversation === 'string' ? /^chat-([1-9]\d{0,15})$/.exec(conversation) : null;
  return { deliverTo: to === 'result_chat' ? 'result_chat' : 'origin_chat', conversationId: match ? Number(match[1]) : null };
}

function parseRuleSource(input: CreateRuleInput): RuleSource {
  const via: unknown = input.created_via;
  if (via !== undefined && via !== null && via !== 'user' && via !== 'agent') {
    throw new BadRequestException('created_via user veya agent olmalı');
  }
  const sessionId = sourceId(input.created_session_id, 'created_session_id');
  const agentId = sourceId(input.created_agent_id, 'created_agent_id');
  if (via === 'agent' && sessionId === null) {
    throw new BadRequestException(
      'created_via agent ise created_session_id gerekli',
    );
  }
  return {
    created_via: via ?? null,
    created_session_id: sessionId,
    created_agent_id: agentId,
  };
}

// The source is fixed at create; an edit never carries it.
export type PatchRuleInput = Partial<
  Omit<CreateRuleInput, 'created_via' | 'created_session_id' | 'created_agent_id'>
> & {
  // The revision the editor loaded. When it no longer matches, someone else
  // changed the rule in between and the PATCH is refused with 409.
  expected_revision?: number;
};

const RULE_TARGET_FIELDS = [
  'mode',
  'target_agent_id',
  'target_brand',
  'target_model',
  'target_account_id',
  'target_effort',
  'target_fast',
] as const satisfies readonly (keyof CreateRuleInput)[];

interface DeliveryAgent {
  agent_id: string;
  brand: string;
  project_id: number | null;
}

type RunDetail = RuleRunRow['detail'] | undefined;

const awaitingPost = (attempt: DeliveryAttempt) => attempt.status === 'pending_result' || attempt.status === 'ready_unposted';

// Waits for its result chat: the run's notices go there (and only there, so a
// run whose result goes to the origin chat has no place for them).
function awaitsAgentChat(detail: RunDetail): boolean {
  return Array.isArray(detail?.delivery) && (detail.delivery as DeliveryAttempt[]).some((attempt) =>
    attempt.type === 'agent_chat' && awaitingPost(attempt));
}

// Waits for its result to be written to a chat, the result chat or the origin chat (H7.2d).
function awaitsChatDelivery(detail: RunDetail): boolean {
  return Array.isArray(detail?.delivery) && (detail.delivery as DeliveryAttempt[]).some((attempt) =>
    (attempt.type === 'agent_chat' || attempt.type === 'origin_chat') && awaitingPost(attempt));
}

// An agent's run with nothing new to report answers with this and nothing else.
export const SILENT_RESULT = '[SILENT]';
const SILENT_PROMPT_LINE =
  `If there is nothing new to report, reply with exactly ${SILENT_RESULT} and nothing else.`;
// The task runner appends its own `[no-progress]` line to an output when the
// working tree did not change. It is bookkeeping for the reviewer, not part of
// the answer: it is dropped before silence is judged and before delivery.
const NO_PROGRESS_LINE = /(?:\r?\n)*^\[no-progress\][^\n]*$/gm;
const deliverable = (output: string | null): string | null =>
  output === null ? null : output.replace(NO_PROGRESS_LINE, '').trim();
const isSilent = (output: string | null) => deliverable(output) === SILENT_RESULT;

// The agent the run was fired for (a snapshot, so a later edit of the rule does
// not move its result); null for a run from before the snapshot was kept.
function deliveryAgentOf(detail: RunDetail): DeliveryAgent | null {
  const target = detail?.delivery_agent as { agent_id?: unknown; brand?: unknown; project_id?: unknown; mode?: unknown } | undefined;
  if (!target || typeof target.agent_id !== 'string' || !target.agent_id || typeof target.brand !== 'string' || !target.brand
    || (target.project_id !== null && typeof target.project_id !== 'number') || (target.mode !== 'single' && target.mode !== 'loop')) return null;
  return { agent_id: target.agent_id, brand: target.brand, project_id: target.project_id };
}

function noticeTargetIssue(detail: RunDetail): 'delivery_target_not_chat' | 'delivery_target_unavailable' | null {
  if (!awaitsAgentChat(detail)) return 'delivery_target_not_chat';
  return deliveryAgentOf(detail) ? null : 'delivery_target_unavailable';
}

function ruleTargetChanged(
  current: RuleRow,
  next: CreateRuleInput,
): boolean {
  return RULE_TARGET_FIELDS.some(
    (field) => !Object.is(current[field], next[field]),
  );
}

export interface EventInput {
  name: string;
  payload?: unknown;
  source_skill_id?: string;
}

interface FireInput {
  source: 'schedule' | 'event' | 'manual' | 'status';
  origin: string;
  firedAt: Date;
  eventName?: string;
  idempotencyKey?: string;
  detail: Record<string, unknown>;
  chainDepth: number;
  skipReason?: string;
}

export interface RuleRunResult {
  run: Omit<RuleRunRow, 'idempotency_key'>;
  task: TaskRow | null;
}

interface ValidatedRule {
  name: string;
  enabled: boolean;
  trigger_kind: TriggerKind;
  trigger_config: TriggerConfig;
  prompt: string;
  requested_agent_id: string | null;
  mode: 'single' | 'loop';
  project_id: number | null;
  target_agent_id: string | null;
  target_brand: string | null;
  target_model: string | null;
  target_account_id: string | null;
  target_effort: string | null;
  target_fast: boolean | null;
  runner: (typeof RULE_RUNNER_TYPES)[number];
  pre_approved: string[];
  sources: RoutineSource[];
  delivery_targets: RoutineDeliveryTarget[];
  timezone: string;
}

function assertObject(value: unknown, field: string): Record<string, unknown> {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    throw new BadRequestException(`${field} nesne olmalı`);
  }
  return value as Record<string, unknown>;
}

function trimmedString(value: unknown, field: string): string {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException(`${field} boş olamaz`);
  }
  return value.trim();
}

function parseRoutineSources(value: unknown): RoutineSource[] {
  if (value === undefined) return [];
  if (!Array.isArray(value)) {
    throw new BadRequestException('sources dizi olmalı');
  }
  const seen = new Set<string>();
  return value.map((item, index) => {
    const source = assertObject(item, `sources[${index}]`);
    let parsed: RoutineSource;
    if (source.type === 'skill') {
      parsed = {
        type: 'skill',
        skill_id: trimmedString(source.skill_id, `sources[${index}].skill_id`),
      };
    } else if (source.type === 'memory') {
      parsed = {
        type: 'memory',
        scope: trimmedString(source.scope, `sources[${index}].scope`),
      };
    } else if (source.type === 'open_work') {
      parsed = { type: 'open_work' };
    } else {
      throw new BadRequestException(
        `sources[${index}].type skill, memory veya open_work olmalı`,
      );
    }
    const key =
      parsed.type === 'skill'
        ? `skill:${parsed.skill_id}`
        : parsed.type === 'memory'
          ? `memory:${parsed.scope}`
          : 'open_work';
    if (seen.has(key)) {
      throw new BadRequestException(`sources tekrarlı seçim içeremez: ${key}`);
    }
    seen.add(key);
    return parsed;
  });
}

function parseDeliveryTargets(value: unknown): RoutineDeliveryTarget[] {
  if (value === undefined) return [];
  if (!Array.isArray(value)) {
    throw new BadRequestException('delivery_targets dizi olmalı');
  }
  const seen = new Set<string>();
  return value.map((item, index) => {
    const target = assertObject(item, `delivery_targets[${index}]`);
    let parsed: RoutineDeliveryTarget;
    if (target.type === 'agent_chat') {
      parsed = { type: 'agent_chat' };
    } else if (target.type === 'origin_chat') {
      if (!Number.isSafeInteger(target.chat_session_id) || (target.chat_session_id as number) < 1) {
        throw new BadRequestException(`delivery_targets[${index}].chat_session_id pozitif tam sayı olmalı`);
      }
      parsed = { type: 'origin_chat', chat_session_id: target.chat_session_id as number };
    } else if (target.type === 'connector') {
      parsed = {
        type: 'connector',
        skill_id: trimmedString(
          target.skill_id,
          `delivery_targets[${index}].skill_id`,
        ),
        destination: trimmedString(
          target.destination,
          `delivery_targets[${index}].destination`,
        ),
      };
    } else {
      throw new BadRequestException(
        `delivery_targets[${index}].type agent_chat, origin_chat veya connector olmalı`,
      );
    }
    const key =
      parsed.type === 'agent_chat' || parsed.type === 'origin_chat'
        ? parsed.type
        : `${parsed.type}:${parsed.skill_id}:${parsed.destination}`;
    if (seen.has(key)) {
      throw new BadRequestException(
        `delivery_targets tekrarlı seçim içeremez: ${key}`,
      );
    }
    seen.add(key);
    return parsed;
  });
}

function publicRun(run: RuleRunRow): Omit<RuleRunRow, 'idempotency_key'> {
  return {
    id: run.id,
    rule_id: run.rule_id,
    fired_at: run.fired_at,
    origin: run.origin,
    event_name: run.event_name,
    task_id: run.task_id,
    outcome: run.outcome,
    detail: run.detail,
  };
}

interface PendingChange {
  collection: ChangeCollection;
  id: string;
  kind: ChangeKind;
  at: Date;
}

function errorDetail(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function sourceIsPermitted(
  source: RoutineSource,
  allowedMemory: Set<string>,
  allowedSkills: Set<string>,
): boolean {
  if (source.type === 'open_work') return true;
  if (source.type === 'memory') return allowedMemory.has(source.scope);
  return allowedSkills.has(source.skill_id);
}

function isObservedSourcePayload(payload: unknown): boolean {
  if (!payload || typeof payload !== 'object' || Array.isArray(payload)) {
    return false;
  }
  const record = payload as Record<string, unknown>;
  if (typeof record.sender === 'string' && typeof record.subject === 'string') {
    return true;
  }
  return (
    typeof record.matching_count === 'number' && Array.isArray(record.messages)
  );
}

@Injectable()
export class RulesService implements OnModuleInit, OnModuleDestroy {
  private timer: NodeJS.Timeout | undefined;

  // Amadeus#27 6a-4. Change events recorded inside a transaction are held
  // here and published after it commits. EventsService.record writes through
  // this same better-sqlite3 connection, so a rollback does remove the row -
  // but its listeners have already told every client about a change that
  // never happened, and SQLite rolls the AUTOINCREMENT counter back with it,
  // so the next real event reuses the id and the client's cursor skips it.
  private pendingChanges: PendingChange[] | null = null;

  // Tasks whose connector messages are being sent right now, so the redelivery
  // sweep and the review-time send never post the same message twice.
  private readonly deliveringTasks = new Set<number>();

  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly events: EventsService,
    @Optional() private readonly secrets?: SkillSecretsService,
    @Optional() private readonly gmail?: GmailAuthService,
    @Optional() private readonly discord?: DiscordBotService,
  ) {}

  // Runs body in a transaction and publishes whatever it recorded only once
  // the transaction has committed. A rollback drops the queue with it.
  private transact<T>(body: (tx: RuleTransaction) => T, immediate = false): T {
    const outermost = this.pendingChanges === null;
    if (outermost) this.pendingChanges = [];
    try {
      const result = this.db.transaction(body, immediate ? { behavior: 'immediate' } : undefined);
      if (outermost) {
        const queued = this.pendingChanges ?? [];
        this.pendingChanges = null;
        for (const change of queued) {
          this.events.record(
            change.collection,
            change.id,
            change.kind,
            change.at,
          );
        }
      }
      return result;
    } catch (error) {
      if (outermost) this.pendingChanges = null;
      throw error;
    }
  }

  private recordChange(
    collection: ChangeCollection,
    id: string,
    kind: ChangeKind,
    at: Date,
  ): void {
    if (this.pendingChanges) {
      this.pendingChanges.push({ collection, id, kind, at });
      return;
    }
    this.events.record(collection, id, kind, at);
  }

  onModuleInit(): void {
    if (this.timer) return;
    this.deliverPendingAgentChats();
    this.timer = setInterval(() => {
      this.tick();
      void this.observeConnectorStatuses();
      void this.redeliverPendingConnectorMessages().catch(() => undefined);
      this.deliverPendingAgentChats();
    }, SCHEDULER_INTERVAL_MS);
    this.timer.unref();
  }

  onModuleDestroy(): void {
    if (!this.timer) return;
    clearInterval(this.timer);
    this.timer = undefined;
  }

  list(now = new Date()): PublicRule[] {
    return this.db
      .select()
      .from(rules)
      .orderBy(desc(rules.created_at), desc(rules.id))
      .all()
      .map((row) => publicRule(row, now));
  }

  getPublic(id: number, now = new Date()): PublicRule {
    return publicRule(this.get(id), now);
  }

  get(id: number): RuleRow {
    const row = this.db.select().from(rules).where(eq(rules.id, id)).get();
    if (!row) throw new NotFoundException(`Kural bulunamadı: ${id}`);
    return row;
  }

  create(
    input: CreateRuleInput,
    now = new Date(),
    actor: RequestIdentity = LOCAL_IDENTITY,
  ) {
    const source = parseRuleSource(input);
    if (source.created_via === 'agent') assertAgentInput(input);
    const delivery = parseAgentDelivery(input, source.created_via === 'agent');
    const value = this.validateRule(input);
    // An agent's rule is held to its own limits, checked on what was validated
    // (so what is stored is what was checked).
    const byAgent = source.created_via === 'agent';
    if (byAgent) assertAgentRule(value);
    // The agent never sends a delivery target; the result chat of its rule is
    // added here, the same one the form's "agent chat" choice writes, so the
    // run's result has somewhere to land.
    if (byAgent && this.fixedAgentId(value)) {
      // The origin chat when asked for and still there; else the result chat.
      const origin = delivery.deliverTo === 'origin_chat' && delivery.conversationId !== null
        && this.canTakeResult(delivery.conversationId, [source.created_agent_id, value.requested_agent_id ?? null])
        ? delivery.conversationId
        : null;
      const targets: RoutineDeliveryTarget[] = [
        origin !== null ? { type: 'origin_chat', chat_session_id: origin } : { type: 'agent_chat' },
      ];
      if (this.routinePermissionIssue(this.db, { ...value, delivery_targets: targets })) {
        refuseAgentDelivery();
      }
      value.delivery_targets = targets;
    }
    const config = value.trigger_config as ScheduleTriggerConfig;
    const expiresAt =
      byAgent && config.type !== 'once'
        ? new Date(now.getTime() + AGENT_RULE_LIFETIME_MS)
        : null;
    const nextRun = this.initialNextRun(value, now);
    const row = this.transact((tx) => {
      const row = tx
        .insert(rules)
        .values({
          ...value,
          ...source,
          expires_at: expiresAt,
          created_at: now,
          updated_at: now,
          next_run_at: nextRun,
        })
        .returning()
        .get();
      this.recordAudit(tx, 'create', row.id, actor, now, source);
      this.recordChange('rules', String(row.id), 'created', now);
      return publicRule(row, now);
    });
    const warnings = preApprovalWarnings(value.pre_approved);
    return warnings.length > 0 ? { ...row, warnings } : row;
  }

  // The origin chat is written by the backend when an agent creates the rule.
  // A client may send back the one the rule already has, never add or move it.
  private assertOriginChatUntouched(current: RuleRow, sent: unknown): void {
    if (!Array.isArray(sent)) return;
    const held = current.delivery_targets.flatMap((t) => (t.type === 'origin_chat' ? [t.chat_session_id] : []));
    const adds = sent.some((t) => t !== null && typeof t === 'object' && (t as { type?: unknown }).type === 'origin_chat'
      && !held.includes((t as { chat_session_id?: number }).chat_session_id as number));
    if (adds) {
      throw new BadRequestException({
        message: 'Sonucun yazılacağı sohbet düzenlenemez; yalnız botun kuralı kurulurken belirlenir',
        code: 'origin_chat_not_editable',
      });
    }
  }

  // A saved chat a result can be written to: there, not a result chat of
  // another run (those are read-only), and a chat of the agent the rule is for.
  // The chat id is only the gateway's claim; the agent match keeps one agent's
  // rule from writing into another agent's chat.
  private canTakeResult(chatSessionId: number, agentIds: (string | null)[]): boolean {
    const row = this.db.select({ cli: chatSessions.cli_session_id, agent: chatSessions.agent_id }).from(chatSessions)
      .where(eq(chatSessions.id, chatSessionId)).get();
    return !!row && !row.cli.startsWith('routine-result:') && row.agent !== null && agentIds.includes(row.agent);
  }

  patch(
    id: number,
    input: PatchRuleInput,
    now = new Date(),
    actor: RequestIdentity = LOCAL_IDENTITY,
  ) {
    const current = this.get(id);
    if (input === null || typeof input !== 'object' || Array.isArray(input)) {
      throw new BadRequestException('JSON nesnesi gerekli');
    }
    // The source is not editable: dropped here so it neither changes nor
    // counts as an edit.
    const {
      expected_revision: expectedRevision,
      created_via: _via,
      created_session_id: _session,
      created_agent_id: _agent,
      ...fields
    } = input as PatchRuleInput & Partial<RuleSource>;
    void _via;
    void _session;
    void _agent;
    if (expectedRevision !== undefined) {
      if (!Number.isInteger(expectedRevision) || expectedRevision < 0) {
        throw new BadRequestException(
          'expected_revision negatif olmayan bir tam sayı olmalı',
        );
      }
      if (expectedRevision !== current.revision) {
        throw new ConflictException(
          'Otomasyon başka bir yerde değişti; yeniden yükleyip tekrar dene',
        );
      }
    }
    if (Object.keys(fields).length === 0) {
      throw new BadRequestException('En az bir alan gerekli');
    }
    this.assertOriginChatUntouched(current, fields.delivery_targets);
    const mergedInput: CreateRuleInput = {
      name: fields.name === undefined ? current.name : fields.name,
      enabled: fields.enabled === undefined ? current.enabled : fields.enabled,
      trigger_kind:
        fields.trigger_kind === undefined
          ? current.trigger_kind
          : fields.trigger_kind,
      trigger_config:
        fields.trigger_config === undefined
          ? current.trigger_config
          : fields.trigger_config,
      prompt: fields.prompt === undefined ? current.prompt : fields.prompt,
      requested_agent_id:
        fields.requested_agent_id === undefined
          ? current.requested_agent_id
          : fields.requested_agent_id,
      mode: fields.mode === undefined ? current.mode : fields.mode,
      project_id:
        fields.project_id === undefined ? current.project_id : fields.project_id,
      target_agent_id:
        fields.target_agent_id === undefined
          ? current.target_agent_id
          : fields.target_agent_id,
      target_brand:
        fields.target_brand === undefined
          ? current.target_brand
          : fields.target_brand,
      target_model:
        fields.target_model === undefined
          ? current.target_model
          : fields.target_model,
      target_account_id:
        fields.target_account_id === undefined
          ? current.target_account_id
          : fields.target_account_id,
      target_effort:
        fields.target_effort === undefined
          ? current.target_effort
          : fields.target_effort,
      target_fast:
        fields.target_fast === undefined
          ? current.target_fast
          : fields.target_fast,
      runner: fields.runner === undefined ? current.runner : fields.runner,
      pre_approved:
        fields.pre_approved === undefined
          ? current.pre_approved
          : fields.pre_approved,
      sources: fields.sources === undefined ? current.sources : fields.sources,
      delivery_targets:
        fields.delivery_targets === undefined
          ? current.delivery_targets
          : fields.delivery_targets,
      timezone:
        fields.timezone === undefined ? current.timezone : fields.timezone,
    };
    const targetChanged = ruleTargetChanged(current, mergedInput);
    const currentTargetIssue = current.target_agent_id
      ? this.targetAgentIssue(this.db, current.target_agent_id)
      : null;
    if (
      !targetChanged &&
      !current.enabled &&
      fields.enabled === true &&
      currentTargetIssue
    ) {
      throw new BadRequestException(
        'Hedef bot bulunamadı; etkinleştirmeden önce bir bot seç',
      );
    }
    const allowUnavailableTargetAgent =
      !targetChanged && currentTargetIssue !== null;
    const allowUnavailableTargetPermissions =
      allowUnavailableTargetAgent &&
      JSON.stringify(current.sources) === JSON.stringify(mergedInput.sources) &&
      JSON.stringify(current.delivery_targets) ===
        JSON.stringify(mergedInput.delivery_targets);
    const merged = this.validateRule(
      mergedInput,
      allowUnavailableTargetAgent,
      allowUnavailableTargetPermissions,
    );
    const schedulingChanged = [
      'enabled',
      'trigger_kind',
      'trigger_config',
      'timezone',
    ].some((field) => Object.prototype.hasOwnProperty.call(fields, field));
    const nextRun = schedulingChanged
      ? this.initialNextRun(merged, now)
      : current.next_run_at;
    const triggerChanged =
      Object.prototype.hasOwnProperty.call(fields, 'trigger_kind') ||
      Object.prototype.hasOwnProperty.call(fields, 'trigger_config');
    // The user turning an agent's repeating rule back on (an expired one
    // included) gives it another 30 days.
    const mergedRepeats =
      (merged.trigger_config as ScheduleTriggerConfig).type !== 'once';
    const reopened =
      !current.enabled &&
      merged.enabled &&
      current.created_via === 'agent' &&
      mergedRepeats;
    // An agent's rule that turns repeating gets its 30 days; one that turns
    // into a once rule loses the expiry. The user's own rules never get one.
    let expiryPatch: { expires_at: Date | null } | undefined;
    if (current.created_via === 'agent') {
      if (!mergedRepeats) {
        if (current.expires_at) expiryPatch = { expires_at: null };
      } else if (reopened || !current.expires_at) {
        expiryPatch = {
          expires_at: new Date(now.getTime() + AGENT_RULE_LIFETIME_MS),
        };
      }
    }
    const row = this.transact((tx) => {
      const row = tx
        .update(rules)
        .set({
          ...merged,
          next_run_at: nextRun,
          updated_at: now,
          revision: current.revision + 1,
          ...(triggerChanged ? { status_state: null } : {}),
          ...(expiryPatch ?? {}),
        })
        .where(and(eq(rules.id, id), eq(rules.revision, current.revision)))
        .returning()
        .get();
      if (!row) {
        throw new ConflictException(
          'Otomasyon başka bir yerde değişti; yeniden yükleyip tekrar dene',
        );
      }
      this.recordAudit(tx, 'update', id, actor, now);
      this.recordChange('rules', String(id), 'updated', now);
      return publicRule(row, now);
    });
    const warnings = preApprovalWarnings(merged.pre_approved);
    return warnings.length > 0 ? { ...row, warnings } : row;
  }

  remove(
    id: number,
    actor: RequestIdentity = LOCAL_IDENTITY,
    now = new Date(),
  ): { deleted: true } {
    this.get(id);
    this.transact((tx) => {
      tx.delete(ruleRuns).where(eq(ruleRuns.rule_id, id)).run();
      tx.delete(rules).where(eq(rules.id, id)).run();
      this.recordAudit(tx, 'delete', id, actor, now);
      this.recordChange('rules', String(id), 'deleted', now);
    });
    return { deleted: true };
  }

  runNow(
    id: number,
    key: string | undefined,
    identity: RequestIdentity | string,
  ): RuleRunResult {
    const idempotencyKey = key?.trim();
    if (!idempotencyKey) {
      throw new BadRequestException('Idempotency-Key başlığı gerekli');
    }
    if (idempotencyKey.length > 200) {
      throw new BadRequestException(
        'Idempotency-Key en fazla 200 karakter olabilir',
      );
    }
    const existing = this.findIdempotentRun(id, idempotencyKey);
    if (existing) return this.resultForRun(existing);
    const actor =
      typeof identity === 'string'
        ? { kind: 'legacy' as const, id: identity, name: identity }
        : identity;
    const origin =
      typeof identity === 'string' || actor.kind === 'local'
        ? 'manual'
        : actor.name;

    try {
      return this.transact((tx) => {
        const rule = tx.select().from(rules).where(eq(rules.id, id)).get();
        if (!rule) throw new NotFoundException(`Kural bulunamadı: ${id}`);
        return this.fire(tx, rule, {
          source: 'manual',
          origin,
          firedAt: new Date(),
          idempotencyKey,
          detail: {
            client: actor.name.slice(0, 500),
            actor_id: actor.id,
            actor_kind: actor.kind,
            chain_depth: 0,
          },
          chainDepth: 0,
        });
      });
    } catch (error) {
      const raced = this.findIdempotentRun(id, idempotencyKey);
      if (raced) return this.resultForRun(raced);
      throw error;
    }
  }

  listRuns(id: number, cursor?: string, rawLimit?: string) {
    this.get(id);
    const limit = this.parseLimit(rawLimit);
    const boundary = cursor ? this.decodeCursor(cursor) : undefined;
    const condition = boundary
      ? and(
          eq(ruleRuns.rule_id, id),
          or(
            lt(ruleRuns.fired_at, boundary.firedAt),
            and(
              eq(ruleRuns.fired_at, boundary.firedAt),
              lt(ruleRuns.id, boundary.id),
            ),
          ),
        )
      : eq(ruleRuns.rule_id, id);
    const rows = this.db
      .select({
        id: ruleRuns.id,
        rule_id: ruleRuns.rule_id,
        fired_at: ruleRuns.fired_at,
        origin: ruleRuns.origin,
        event_name: ruleRuns.event_name,
        task_id: ruleRuns.task_id,
        outcome: ruleRuns.outcome,
        detail: ruleRuns.detail,
        task_status: tasks.status,
        task_updated_at: tasks.updated_at,
        task_error: sql<string | null>`substr(
          ${tasks.error_message}, 1, ${MAX_RUN_TASK_ERROR_LENGTH}
        )`,
        task_error_truncated: sql<number>`CASE
          WHEN length(${tasks.error_message}) > ${MAX_RUN_TASK_ERROR_LENGTH} THEN 1
          ELSE 0
        END`,
      })
      .from(ruleRuns)
      .leftJoin(tasks, eq(ruleRuns.task_id, tasks.id))
      .where(condition)
      .orderBy(desc(ruleRuns.fired_at), desc(ruleRuns.id))
      .limit(limit + 1)
      .all();
    const hasMore = rows.length > limit;
    const page = rows.slice(0, limit).map(
      ({ task_error_truncated: taskErrorTruncated, ...row }) => ({
        ...row,
        ...(taskErrorTruncated ? { task_error_truncated: true } : {}),
      }),
    );
    const last = page.at(-1);
    return {
      items: page,
      next_cursor:
        hasMore && last
          ? Buffer.from(
              JSON.stringify([last.fired_at.getTime(), last.id]),
            ).toString('base64url')
          : null,
    };
  }

  getRunOutput(ruleId: number, runId: number) {
    const row = this.db
      .select({
        task_id: ruleRuns.task_id,
        status: tasks.status,
        output_preview: sql<string | null>`substr(${tasks.output}, 1, ${MAX_RUN_TASK_OUTPUT_LENGTH})`,
        output_truncated: sql<number>`CASE WHEN length(${tasks.output}) > ${MAX_RUN_TASK_OUTPUT_LENGTH} THEN 1 ELSE 0 END`,
        error_preview: sql<string | null>`substr(${tasks.error_message}, 1, ${MAX_RUN_TASK_ERROR_LENGTH})`,
        error_truncated: sql<number>`CASE WHEN length(${tasks.error_message}) > ${MAX_RUN_TASK_ERROR_LENGTH} THEN 1 ELSE 0 END`,
      })
      .from(ruleRuns)
      .leftJoin(tasks, eq(ruleRuns.task_id, tasks.id))
      .where(and(eq(ruleRuns.id, runId), eq(ruleRuns.rule_id, ruleId)))
      .get();
    if (!row) throw new NotFoundException('Çalışma bulunamadı');
    return {
      task_id: row.task_id,
      status: row.status,
      output_preview: row.output_preview ?? '',
      output_truncated: Boolean(row.output_truncated),
      error_preview: row.error_preview ?? '',
      error_truncated: Boolean(row.error_truncated),
    };
  }

  listRunSummary(
    rawDayStarts?: string,
    now = new Date(),
  ) {
    const dayStarts = this.parseRunSummaryDayStarts(rawDayStarts);
    const dayKeys = dayStarts.slice(0, -1).map((start) =>
      new Date(start).toISOString().slice(0, 10),
    );
    const dayIndex = sql<number>`CASE ${sql.join(
      dayStarts.slice(0, -1).map((start, index) => sql`
        WHEN ${ruleRuns.fired_at} >= ${Math.floor(start / 1_000)}
          AND ${ruleRuns.fired_at} < ${Math.floor(dayStarts[index + 1]! / 1_000)}
        THEN ${index}`),
      sql` `,
    )} ELSE -1 END`;
    const failed = failedRuleRunSql();
    const pending = pendingRuleRunSql();
    const successful = successfulRuleRunSql();
    const dateCondition = and(
      gte(ruleRuns.fired_at, new Date(dayStarts[0]!)),
      lt(ruleRuns.fired_at, new Date(dayStarts.at(-1)!)),
      lte(ruleRuns.fired_at, now),
    );
    const dailyRows = this.db
      .select({
        rule_id: ruleRuns.rule_id,
        day_index: dayIndex,
        success: sql<number>`SUM(CASE WHEN ${successful} THEN 1 ELSE 0 END)`,
        failed: sql<number>`SUM(CASE WHEN ${failed} THEN 1 ELSE 0 END)`,
        total: sql<number>`COUNT(*)`,
      })
      .from(ruleRuns)
      .leftJoin(tasks, eq(ruleRuns.task_id, tasks.id))
      .where(dateCondition)
      .groupBy(ruleRuns.rule_id, dayIndex)
      .all();

    const emptyDay = (date: string) => ({ date, success: 0, failed: 0, total: 0 });
    const days = dayKeys.map((date) => emptyDay(date));
    const latestRunId = sql<number | null>`(
      SELECT id FROM rule_runs
      WHERE rule_id = ${rules.id}
      ORDER BY fired_at DESC, id DESC
      LIMIT 1
    )`;
    const lastRuns = this.db
      .select({
        rule_id: rules.id,
        id: ruleRuns.id,
        fired_at: ruleRuns.fired_at,
        origin: ruleRuns.origin,
        outcome: ruleRuns.outcome,
        task_id: ruleRuns.task_id,
        task_status: tasks.status,
        task_review_pending: sql<number>`CASE
          WHEN ${tasks.error_message} = ${REVIEW_PENDING} THEN 1
          ELSE 0
        END`,
        task_cancelled: sql<number>`CASE
          WHEN substr(COALESCE(${tasks.error_message}, ''), 1, ${TASK_CANCELLED.length}) = ${TASK_CANCELLED} THEN 1
          ELSE 0
        END`,
        detail_reason: sql<string | null>`json_extract(${ruleRuns.detail}, '$.reason')`,
        scheduled_for: sql<string | null>`json_extract(${ruleRuns.detail}, '$.scheduled_for')`,
        classification: sql<'success' | 'failure' | 'pending' | 'neutral'>`CASE
          WHEN ${failed} THEN 'failure'
          WHEN ${pending} THEN 'pending'
          WHEN ${successful} THEN 'success'
          ELSE 'neutral'
        END`,
      })
      .from(rules)
      .leftJoin(ruleRuns, eq(ruleRuns.id, latestRunId))
      .leftJoin(tasks, eq(ruleRuns.task_id, tasks.id))
      .all();
    const rulesSummary = Object.fromEntries(lastRuns.map(({ rule_id }) => [
      rule_id,
      {
        success: 0,
        failed: 0,
        total: 0,
        daily: dayKeys.map((date) => emptyDay(date)),
        last_run: null as {
          id: number;
          fired_at: Date;
          origin: string;
          outcome: string;
          task_id: number | null;
          task_status: string | null;
          task_review_pending: boolean;
          task_cancelled?: boolean;
          detail?: { reason?: string; scheduled_for?: string };
          classification: 'success' | 'failure' | 'pending' | 'neutral';
        } | null,
      },
    ]));
    const ruleDayMaps = new Map(
      Object.entries(rulesSummary).map(([id, summary]) => [
        Number(id),
        new Map(summary.daily.map((day) => [day.date, day])),
      ]),
    );

    for (const row of dailyRows) {
      const day = days[row.day_index];
      const ruleSummary = rulesSummary[row.rule_id];
      const ruleDay = ruleDayMaps.get(row.rule_id)?.get(day?.date ?? '');
      if (!day || !ruleSummary || !ruleDay) continue;
      day.success += row.success;
      day.failed += row.failed;
      day.total += row.total;
      ruleDay.success = row.success;
      ruleDay.failed = row.failed;
      ruleDay.total = row.total;
      ruleSummary.success += row.success;
      ruleSummary.failed += row.failed;
      ruleSummary.total += row.total;
    }

    for (const run of lastRuns) {
      const summary = rulesSummary[run.rule_id];
      if (
        summary && run.id !== null && run.fired_at !== null
        && run.origin !== null && run.outcome !== null
      ) {
        summary.last_run = {
          id: run.id,
          fired_at: run.fired_at,
          origin: run.origin,
          outcome: run.outcome,
          task_id: run.task_id,
          task_status: run.task_status,
          task_review_pending: Boolean(run.task_review_pending),
          ...(run.task_cancelled ? { task_cancelled: true } : {}),
          ...(run.detail_reason || run.scheduled_for
            ? {
                detail: {
                  ...(run.detail_reason ? { reason: run.detail_reason } : {}),
                  ...(run.scheduled_for ? { scheduled_for: run.scheduled_for } : {}),
                },
              }
            : {}),
          classification: run.classification,
        };
      }
    }

    return { days, rules: rulesSummary };
  }

  private parseRunSummaryDayStarts(rawDayStarts?: string): number[] {
    const dayStarts = rawDayStarts?.split(',').map((value) =>
      value.trim() ? Number(value) : Number.NaN,
    );
    if (
      !dayStarts ||
      dayStarts.length < 2 ||
      dayStarts.length > 31 ||
      dayStarts.some((start) => !Number.isSafeInteger(start) || new Date(start).getTime() !== start) ||
      dayStarts.some((start, index) => index > 0 && start <= dayStarts[index - 1]!) ||
      dayStarts.at(-1)! - dayStarts[0]! > 31 * DAY_MS
    ) {
      throw new BadRequestException('day_starts 2..31 artan epoch ms değeri içermeli ve aralık 31 günü aşmamalı');
    }
    return dayStarts;
  }

  receiveEvent(input: EventInput, now = new Date()) {
    const incoming = parseIncomingEvent(input);
    if (incoming.sourceSkillId && incoming.name === EMAIL_UNREAD_STATUS) {
      return this.receiveStatus(incoming, now);
    }
    return this.emitEvent(
      incoming.name,
      incoming.payload,
      0,
      incoming.sourceSkillId,
    );
  }

  private receiveStatus(
    incoming: {
      name: string;
      sourceSkillId?: string;
      payload: unknown;
    },
    now: Date,
  ) {
    const sourceSkillId = incoming.sourceSkillId as string;
    const snapshot = incoming.payload as UnreadSnapshot;
    const candidates = this.db
      .select()
      .from(rules)
      .where(eq(rules.trigger_kind, 'status'))
      .all()
      .filter(
        (rule) =>
          rule.enabled &&
          statusTriggerMatches(
            rule.trigger_config,
            sourceSkillId,
            incoming.name,
          ),
      );
    let created = 0;
    for (const rule of candidates) {
      try {
        if (this.applyStatusSnapshot(rule, snapshot, now) === 'created') {
          created += 1;
        }
      } catch (error) {
        this.recordError(rule, 'status', incoming.name, error, {
          payload: publicUnreadPayload([]),
          chain_depth: 0,
        });
      }
    }
    return {
      matched: candidates.length,
      created,
    };
  }

  private applyStatusSnapshot(
    rule: RuleRow,
    snapshot: UnreadSnapshot,
    now: Date,
  ): 'created' | 'skipped' {
    return this.transact((tx) => {
      const current = tx.select().from(rules).where(eq(rules.id, rule.id)).get();
      if (!current) return 'skipped';
      const config = current.trigger_config;
      if (!isStatusTrigger(config)) return 'skipped';
      const matching = matchingUnreadMessages(config, snapshot);
      const conditionTrue = matching.length > 0;
      const previous: RuleStatusState | null = current.status_state
        ? {
            ...current.status_state,
            last_item_keys: current.status_state.last_item_keys ?? [],
          }
        : null;
      const itemKeys = matching.map((message) =>
        messageItemKey(message.sender, message.subject),
      );
      const remind = shouldRemind({
        conditionTrue,
        previous,
        now,
        everyMinutes: config.every_minutes,
        remindWhileTrue: config.remind_while_true,
      });
      const result = remind
        ? this.fire(tx, current, {
            source: 'status',
            origin: 'status',
            firedAt: now,
            eventName: EMAIL_UNREAD_STATUS,
            detail: {
              payload: publicUnreadPayload(matching),
              previously_reported: previous?.last_item_keys ?? [],
              chain_depth: 0,
            },
            chainDepth: 0,
          })
        : null;
      const created = result?.run.outcome === 'created';
      tx.update(rules)
        .set({
          status_state: nextStatusState(
            previous,
            conditionTrue,
            created,
            now,
            remind,
            itemKeys,
          ),
          updated_at: now,
        })
        .where(eq(rules.id, current.id))
        .run();
      this.recordChange('rules', String(current.id), 'updated', now);
      return created ? 'created' : 'skipped';
    });
  }

  emitTaskEvent(
    eventName: 'task.finished' | 'task.failed',
    task: TaskRow,
  ): void {
    const source = this.db
      .select()
      .from(ruleRuns)
      .where(eq(ruleRuns.task_id, task.id))
      .orderBy(desc(ruleRuns.id))
      .get();
    const sourceDepth = Number(source?.detail?.chain_depth ?? -1);
    this.emitEvent(
      eventName,
      { task_id: task.id, status: task.status },
      Number.isFinite(sourceDepth) ? sourceDepth + 1 : 0,
    );
  }

  emitEvent(
    name: string,
    payload: unknown,
    chainDepth: number,
    sourceSkillId?: string,
  ) {
    const incoming = { name, payload, sourceSkillId };
    const candidates = this.db
      .select()
      .from(rules)
      .where(eq(rules.trigger_kind, 'event'))
      .all()
      .filter((rule) => eventTriggerMatches(rule.trigger_config, incoming));
    let created = 0;
    for (const rule of candidates) {
      try {
        const result = this.transact((tx) =>
          this.fire(tx, rule, {
            source: 'event',
            origin: 'event',
            firedAt: new Date(),
            eventName: name,
            detail: { payload, chain_depth: chainDepth },
            chainDepth,
          }),
        );
        if (result.run.outcome === 'created') created += 1;
      } catch (error) {
        this.recordError(rule, 'event', name, error, {
          payload,
          chain_depth: chainDepth,
        });
      }
    }
    return {
      matched: candidates.filter((rule) => rule.enabled).length,
      created,
    };
  }

  tick(now = new Date()): void {
    // Reuse the rule scheduler's existing minute loop; enrollment cleanup
    // does not need another timer competing for process lifecycle.
    this.db
      .delete(deviceEnrollments)
      .where(
        or(
          lte(deviceEnrollments.expires_at, now),
          isNotNull(deviceEnrollments.used_at),
        ),
      )
      .run();
    // Before anything is fired: a rule past its end of life must not run once
    // more because its next run happens to be due in the same tick.
    this.expireRules(now);
    const due = this.db
      .select()
      .from(rules)
      .where(
        and(
          eq(rules.enabled, true),
          eq(rules.trigger_kind, 'schedule'),
          lte(rules.next_run_at, now),
        ),
      )
      .orderBy(rules.next_run_at, rules.id)
      .all();
    for (const rule of due) {
      try {
        this.processDue(rule.id, now);
      } catch (error) {
        this.recordSchedulerError(rule, now, error);
      }
    }
  }

  // H7.2b: turns off the enabled agent rules whose end of life has come. The
  // user is told in the places they already look: a skipped/expired run in the
  // rule's history, an audit row, and `expired` on the rule in the list. (The
  // routine notice path needs a running task's result chat, and an expiry has
  // none.)
  private expireRules(now: Date): void {
    const closing = this.db
      .select({ id: rules.id })
      .from(rules)
      .where(
        and(
          eq(rules.enabled, true),
          eq(rules.created_via, 'agent'),
          isNotNull(rules.expires_at),
          lte(rules.expires_at, now),
        ),
      )
      .all();
    for (const { id } of closing) {
      try {
        this.transact((tx) => {
          const rule = tx.select().from(rules).where(eq(rules.id, id)).get();
          if (!rule?.enabled || !rule.expires_at || rule.expires_at > now) return;
          this.closeExpiredRule(tx, rule, now, 'schedule');
        }, true);
      } catch (error) {
        const rule = this.db.select().from(rules).where(eq(rules.id, id)).get();
        if (rule) this.recordSchedulerError(rule, now, error);
      }
    }
  }

  // The one way an expired agent rule is closed (tick and "run now" alike):
  // off, a skipped/expired run in its history, an audit row. Caller holds the
  // transaction and has checked that the rule is enabled and past expires_at.
  private closeExpiredRule(
    tx: RuleWriter,
    rule: RuleRow,
    now: Date,
    origin: string,
    extraDetail: Record<string, unknown> = {},
    idempotencyKey: string | null = null,
  ): RuleRunRow {
    tx.update(rules)
      .set({
        enabled: false,
        next_run_at: null,
        updated_at: now,
        revision: sql`${rules.revision} + 1`,
      })
      .where(eq(rules.id, rule.id))
      .run();
    const run = tx
      .insert(ruleRuns)
      .values({
        rule_id: rule.id,
        fired_at: now,
        origin,
        outcome: 'skipped',
        detail: {
          ...extraDetail,
          reason: 'expired',
          expired_at: rule.expires_at!.toISOString(),
          chain_depth: 0,
        },
        idempotency_key: idempotencyKey,
      })
      .returning()
      .get();
    this.recordAudit(tx, 'expire', rule.id, LOCAL_IDENTITY, now);
    this.recordChange('rules', String(rule.id), 'updated', now);
    return run;
  }

  // Runs of agent rules made in the hour before `now` (manual ones too, and
  // those of rules deleted since).
  private agentRunsInHour(database: RuleWriter, now: Date): number {
    const row = database
      .select({ n: sql<number>`count(*)` })
      .from(agentRuleFireLog)
      .where(gt(agentRuleFireLog.at, new Date(now.getTime() - AGENT_RULE_WINDOW_MS)))
      .get();
    return Number(row?.n ?? 0);
  }

  async observeConnectorStatuses(now = new Date()): Promise<void> {
    const statusRules = this.db
      .select()
      .from(rules)
      .where(
        and(eq(rules.enabled, true), eq(rules.trigger_kind, 'status')),
      )
      .all();
    const skillIds = new Set<string>();
    for (const rule of statusRules) {
      try {
        const config = parseTriggerConfig('status', rule.trigger_config);
        if (isStatusTrigger(config)) skillIds.add(config.source_skill_id);
      } catch {
        continue;
      }
    }
    for (const skillId of skillIds) {
      try {
        if (skillId === GMAIL_SOURCE_SKILL_ID) {
          await this.observeGmailAccount(now);
          continue;
        }
        await this.observeUnreadSkill(skillId, now);
      } catch {
        // Live observe is best-effort; POST /events remains the explicit path.
      }
    }
  }

  private async observeGmailAccount(now: Date): Promise<void> {
    if (!this.gmail?.isConnected()) return;
    const payload = await this.gmail.unreadSnapshot();
    if (!payload) return;
    this.receiveEvent(
      {
        name: EMAIL_UNREAD_STATUS,
        source_skill_id: GMAIL_SOURCE_SKILL_ID,
        payload,
      },
      now,
    );
  }

  private async observeUnreadSkill(skillId: string, now: Date): Promise<void> {
    const row = this.db.select().from(skills).where(eq(skills.id, skillId)).get();
    if (!row?.connection || row.type !== 'mcp' || !row.active) return;
    const stored = JSON.parse(row.connection) as unknown;
    const connection = this.secrets
      ? this.secrets.resolveConnection(skillId, stored)
      : stored;
    const tool = observeToolName(connection);
    if (!tool) return;
    const response = await fetch(`${gatewayUrl()}/v1/skills/observe`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        ...gatewayAuthHeaders(),
      },
      body: JSON.stringify({ skill_id: skillId, tool, connection }),
      signal: AbortSignal.timeout(25_000),
    });
    if (!response.ok) return;
    const payload = unreadPayloadFromObserve(
      (await response.json()) as {
        is_error?: boolean;
        text?: string;
        structured?: unknown;
      },
    );
    if (!payload) return;
    this.receiveEvent(
      {
        name: EMAIL_UNREAD_STATUS,
        source_skill_id: skillId,
        payload,
      },
      now,
    );
  }

  isSchedulerRunning(): boolean {
    return this.timer !== undefined;
  }

  private processDue(id: number, now: Date): void {
    this.transact((tx) => {
      const rule = tx.select().from(rules).where(eq(rules.id, id)).get();
      if (!rule?.enabled || !rule.next_run_at || rule.next_run_at > now) return;
      const config = parseTriggerConfig(
        'schedule',
        rule.trigger_config,
      ) as ScheduleTriggerConfig;
      const next = computeNextRunAfterDue(
        config,
        rule.timezone,
        rule.next_run_at,
        now,
      );
      const isOnce = config.type === 'once';
      tx.update(rules)
        .set({
          next_run_at: next,
          enabled: isOnce ? false : true,
          updated_at: now,
          // Turning a once-rule off changes what the user configured; an
          // ordinary reschedule does not and must not conflict with an open editor.
          ...(isOnce ? { revision: sql`${rules.revision} + 1` } : {}),
        })
        .where(eq(rules.id, id))
        .run();
      // next_run_at (and, for a `once` rule, enabled) just moved. fire()
      // records the same rule again when it actually creates a task; a
      // skipped firing would otherwise leave this write invisible.
      this.recordChange('rules', String(id), 'updated', now);

      const lateByMs = now.getTime() - rule.next_run_at.getTime();
      this.fire(tx, rule, {
        source: 'schedule',
        origin: 'schedule',
        firedAt: now,
        detail: {
          scheduled_for: rule.next_run_at.toISOString(),
          late_by_ms: lateByMs,
          ...(lateByMs > MISFIRE_TOLERANCE_MS
            ? { reason: 'missed_tolerance' }
            : {}),
          chain_depth: 0,
        },
        chainDepth: 0,
        skipReason:
          lateByMs > MISFIRE_TOLERANCE_MS ? 'missed_tolerance' : undefined,
      });
    }, true);
  }

  private fire(
    database: RuleWriter,
    rule: RuleRow,
    input: FireInput,
  ): RuleRunResult {
    // An agent rule past its end of life must not run, however it is started:
    // closed here, in the caller's transaction, even before the tick sees it.
    if (
      input.source !== 'schedule' &&
      rule.enabled &&
      rule.created_via === 'agent' &&
      rule.expires_at &&
      rule.expires_at <= input.firedAt
    ) {
      const run = this.closeExpiredRule(database, rule, input.firedAt, input.origin, {
        ...input.detail,
      }, input.idempotencyKey ?? null);
      return { run: publicRun(run), task: null };
    }
    let skipReason = input.skipReason;
    if (!rule.enabled && input.source !== 'schedule') skipReason = 'disabled';
    if (input.chainDepth >= MAX_CHAIN_DEPTH) {
      skipReason = 'chain_depth_limit';
    }
    // The agents' shared hourly ceiling (H7.2b). Only the scheduler is held to
    // it: a person pressing "run now" is never refused, but that run counts.
    if (
      !skipReason &&
      input.source === 'schedule' &&
      rule.created_via === 'agent' &&
      this.agentRunsInHour(database, input.firedAt) >= AGENT_RULE_MAX_RUNS_PER_HOUR
    ) {
      skipReason = 'agent_rate_limited';
    }
    const targetAgentIssue = !skipReason && rule.target_agent_id
      ? this.targetAgentIssue(database, rule.target_agent_id)
      : null;
    const sourcePlan = this.planRoutineSources(database, rule);
    if (!skipReason && !targetAgentIssue) {
      skipReason = sourcePlan.skipReason;
    }
    if (!skipReason && !targetAgentIssue) {
      skipReason = this.routineDeliveryIssue(database, rule) ?? undefined;
    }
    const openWork = skipReason || targetAgentIssue
      ? undefined
      : this.resolveOpenWork(database, rule, sourcePlan);
    if (!skipReason && openWork?.skipReason) skipReason = openWork.skipReason;
    // target_brand'e pinlenmiş bir loop kuralı, her ateşlemede o markadan
    // GERÇEK, O AN tanımlı bir agent'a taze çözülür (bkz. resolveBrandAgent) -
    // aynı persona'ya pinlenmemesinin asıl amacı bu, bir kez seçip
    // target_agent_id'ye yazmak bu amacı bozardı.
    let resolvedTargetAgentId = rule.target_agent_id;
    if (
      !skipReason &&
      !targetAgentIssue &&
      rule.mode === 'loop' &&
      !rule.target_agent_id &&
      rule.target_brand &&
      !rule.target_model
    ) {
      resolvedTargetAgentId = this.resolveBrandAgent(
        database,
        rule.target_brand,
      );
      if (!resolvedTargetAgentId) skipReason = 'no_agent_for_brand';
    }
    const deliveryAgentId = rule.mode === 'single' ? rule.requested_agent_id : resolvedTargetAgentId;
    const deliveryAgent = deliveryAgentId
      ? database.select({ id: agents.id, brand: agents.brand }).from(agents).where(eq(agents.id, deliveryAgentId)).get()
      : undefined;
    const insertedRun = database
      .insert(ruleRuns)
      .values({
        rule_id: rule.id,
        fired_at: input.firedAt,
        origin: input.origin,
        event_name: input.eventName ?? null,
        outcome: targetAgentIssue ? 'error' : skipReason ? 'skipped' : 'created',
        detail: targetAgentIssue
          ? {
              ...input.detail,
              reason: targetAgentIssue,
              agent_id: rule.target_agent_id,
            }
          : skipReason
          ? { ...input.detail, reason: skipReason }
          : {
              ...input.detail,
              delivery: plannedDelivery(rule.delivery_targets),
              ...(deliveryAgent ? { delivery_agent: { agent_id: deliveryAgent.id, brand: deliveryAgent.brand, project_id: rule.project_id, mode: rule.mode, model: rule.target_model } } : {}),
              ...(sourcePlan.missing.length > 0
                ? {
                    missing_sources: sourcePlan.missing,
                    prepared_with_missing_sources: true,
                  }
                : {}),
              ...(rule.target_brand
                ? { resolved_agent_id: resolvedTargetAgentId }
                : {}),
            },
        idempotency_key: input.idempotencyKey ?? null,
      })
      .returning()
      .get();
    if (skipReason || targetAgentIssue) {
      return { run: publicRun(insertedRun), task: null };
    }
    if (rule.created_via === 'agent') {
      database
        .delete(agentRuleFireLog)
        .where(lte(agentRuleFireLog.at, new Date(input.firedAt.getTime() - AGENT_RULE_WINDOW_MS)))
        .run();
      database.insert(agentRuleFireLog).values({ at: input.firedAt }).run();
    }

    const task = this.insertTask(
      database,
      rule,
      input.firedAt,
      resolvedTargetAgentId,
      this.taskPrompt(
        rule.prompt,
        input.detail,
        sourcePlan.missing,
        openWork?.snapshot,
        rule.created_via === 'agent',
      ),
      sourcePlan.missing.length > 0 ? sourcePlan.allowed : rule.sources,
    );
    // A rule firing is a new task for every client that shows the queue, and
    // last_run_at/next_run_at moved on the rule itself.
    this.recordChange('tasks', String(task.id), 'created', input.firedAt);
    this.recordChange('rules', String(rule.id), 'updated', input.firedAt);
    const run = database
      .update(ruleRuns)
      .set({ task_id: task.id })
      .where(eq(ruleRuns.id, insertedRun.id))
      .returning()
      .get();
    database
      .update(rules)
      .set({
        last_run_at: input.firedAt,
        updated_at: input.firedAt,
        ...(openWork?.snapshot
          ? {
              status_state: {
                condition_true: rule.status_state?.condition_true ?? false,
                last_checked_at: input.firedAt.toISOString(),
                last_fired_at: rule.status_state?.last_fired_at ?? null,
                last_item_keys: openWork.snapshot.next_keys,
              },
            }
          : {}),
      })
      .where(eq(rules.id, rule.id))
      .run();
    return { run: publicRun(run), task };
  }

  private insertTask(
    database: RuleWriter,
    rule: RuleRow,
    now: Date,
    resolvedTargetAgentId: string | null,
    prompt: string,
    sources: RoutineSource[],
  ): TaskRow {
    return database
      .insert(tasks)
      .values({
        prompt,
        requested_agent_id: rule.requested_agent_id,
        status: 'pending',
        mode: rule.mode,
        project_id: rule.project_id,
        target_agent_id: resolvedTargetAgentId,
        target_brand: rule.target_brand,
        model: rule.target_model,
        requested_account_id: rule.target_account_id,
        effort: rule.target_effort,
        fast: rule.target_fast,
        runner: rule.runner,
        pre_approved: rule.pre_approved,
        routine_sources: sources,
        routine_delivery_targets: rule.delivery_targets,
        session_id: randomUUID(),
        created_at: now,
        updated_at: now,
      })
      .returning()
      .get();
  }

  // target_brand'e pinlenmiş bir loop kuralı için o markadan rastgele,
  // GERÇEK, O AN tanımlı bir agent seçiyor - tek bir persona'ya pinlenmemek
  // asıl amaç, o yüzden round-robin/ilk-eşleşen değil rastgele (bir sonraki
  // ateşleme farklı bir persona'yı deneyebilsin, hesap havuzu değişse de).
  private resolveBrandAgent(
    database: RuleWriter,
    brand: string,
  ): string | null {
    const candidates = database
      .select({ id: agents.id })
      .from(agents)
      .where(and(eq(agents.brand, brand), eq(agents.disabled, false)))
      .all();
    if (candidates.length === 0) return null;
    return candidates[Math.floor(Math.random() * candidates.length)].id;
  }

  private validateRule(
    input: CreateRuleInput,
    allowUnavailableTargetAgent = false,
    allowUnavailableTargetPermissions = false,
  ): ValidatedRule {
    if (input === null || typeof input !== 'object' || Array.isArray(input)) {
      throw new BadRequestException('JSON nesnesi gerekli');
    }
    assertNonEmpty(input.name, 'name');
    assertNonEmpty(input.prompt, 'prompt');
    assertTriggerKind(input.trigger_kind);
    assertTimezone(input.timezone);
    if (input.enabled !== undefined && typeof input.enabled !== 'boolean') {
      throw new BadRequestException('enabled boolean olmalı');
    }
    const config = parseTriggerConfig(input.trigger_kind, input.trigger_config);
    const template = this.validateTaskTemplate(
      input,
      allowUnavailableTargetAgent,
    );
    const targetOptions = this.validateModelTargetOptions(input, template);
    const runner = input.runner ?? 'desktop';
    if (!(RULE_RUNNER_TYPES as readonly unknown[]).includes(runner)) {
      throw new BadRequestException('runner desktop, server veya any olmalı');
    }
    const preApproved = parsePreApproved(input.pre_approved);
    const sources = parseRoutineSources(input.sources);
    const deliveryTargets = parseDeliveryTargets(input.delivery_targets);
    if (
      sources.some((source) => source.type === 'open_work') &&
      template.project_id == null
    ) {
      throw new BadRequestException(
        'açık işler kaynağı bir proje seçilmeden kullanılamaz',
      );
    }
    this.assertSourcedConnectorRule(
      config,
      template,
      sources,
      runner,
      allowUnavailableTargetPermissions,
    );
    this.assertRoutinePermissions(
      template,
      sources,
      deliveryTargets,
      allowUnavailableTargetPermissions,
    );
    return {
      name: input.name.trim(),
      enabled: input.enabled ?? true,
      trigger_kind: input.trigger_kind,
      trigger_config: config,
      prompt: input.prompt,
      timezone: input.timezone,
      runner: runner as (typeof RULE_RUNNER_TYPES)[number],
      pre_approved: preApproved,
      sources,
      delivery_targets: deliveryTargets,
      ...template,
      ...targetOptions,
    };
  }

  private validateModelTargetOptions(
    input: CreateRuleInput,
    template: Pick<ValidatedRule, 'mode' | 'target_agent_id' | 'target_brand'>,
  ): Pick<ValidatedRule, 'target_model' | 'target_account_id' | 'target_effort' | 'target_fast'> {
    const model = input.target_model == null
      ? null
      : trimmedString(input.target_model, 'target_model');
    const accountId = input.target_account_id == null
      ? null
      : trimmedString(input.target_account_id, 'target_account_id');
    const effort = input.target_effort == null
      ? null
      : trimmedString(input.target_effort, 'target_effort');
    const fast = input.target_fast ?? null;
    if (fast !== null && typeof fast !== 'boolean') {
      throw new BadRequestException('target_fast boolean olmalı');
    }

    const hasOptions = model !== null || accountId !== null || effort !== null || fast !== null;
    if (template.mode !== 'loop' || template.target_agent_id || !template.target_brand) {
      if (hasOptions) {
        throw new BadRequestException(
          'model seçenekleri yalnız model hedefinde kullanılabilir; bot hedefinde model ayarı gönderilemez',
        );
      }
      return {
        target_model: null,
        target_account_id: null,
        target_effort: null,
        target_fast: null,
      };
    }

    if (model === null) {
      if (accountId !== null || effort !== null || fast !== null) {
        throw new BadRequestException('hesap, efor ve hızlı mod için target_model gerekli');
      }
      return {
        target_model: null,
        target_account_id: null,
        target_effort: null,
        target_fast: null,
      };
    }
    if (model.length > 200 || /\s/.test(model) || model.toLowerCase() === 'default') {
      throw new BadRequestException('target_model tam model kataloğu kimliği olmalı');
    }
    const brand = template.target_brand;
    if (!brand || !supportsModelTargetBrand(brand)) {
      throw new BadRequestException('bu marka model hedefini desteklemiyor');
    }
    if (effort !== null && !supportsModelEffort(brand, effort)) {
      throw new BadRequestException('bu marka için efor seçimi geçersiz');
    }
    if (fast === true && brand !== 'claude' && brand !== 'codex') {
      throw new BadRequestException('bu marka fast modunu desteklemiyor');
    }
    return {
      target_model: model,
      target_account_id: accountId,
      target_effort: effort,
      target_fast: fast,
    };
  }

  private fixedAgentId(rule: {
    mode: string;
    requested_agent_id: string | null;
    target_agent_id: string | null;
  }): string | null {
    return rule.mode === 'single'
      ? rule.requested_agent_id
      : rule.target_agent_id;
  }

  private routinePermissionIssue(
    database: RuleWriter,
    rule: RoutinePermissionSelection,
  ): string | null {
    if (rule.sources.length === 0 && rule.delivery_targets.length === 0) {
      return null;
    }
    const agentId = this.fixedAgentId(rule);
    if (!agentId) return 'routine_agent_required';
    const agent = database
      .select({
        disabled: agents.disabled,
        memory_read_scopes: agents.memory_read_scopes,
      })
      .from(agents)
      .where(eq(agents.id, agentId))
      .get();
    if (!agent || agent.disabled) return 'routine_agent_unavailable';
    const allowedMemory = this.parseMemoryScopes(agent.memory_read_scopes);
    if (!allowedMemory) return 'routine_source_permission_changed';
    const allowedSkills = this.allowedRoutineSkills(database, agentId);
    if (this.hasDisallowedSource(rule.sources, allowedMemory, allowedSkills)) {
      return 'routine_source_permission_changed';
    }
    if (this.hasDisallowedDelivery(rule.delivery_targets, allowedSkills)) {
      return 'routine_delivery_permission_changed';
    }
    return null;
  }

  private hasDisallowedSource(
    sources: RoutineSource[],
    allowedMemory: Set<string>,
    allowedSkills: Set<string>,
  ): boolean {
    return sources.some(
      (source) => !sourceIsPermitted(source, allowedMemory, allowedSkills),
    );
  }

  private hasDisallowedDelivery(
    targets: RoutineDeliveryTarget[],
    allowedSkills: Set<string>,
  ): boolean {
    return targets.some(
      (target) =>
        target.type === 'connector' && !allowedSkills.has(target.skill_id),
    );
  }

  private triggerSourceId(rule: RuleRow): string | null {
    const config = rule.trigger_config;
    if (isSourcedEventTrigger(config as TriggerConfig) || isStatusTrigger(config)) {
      return (config as { source_skill_id: string }).source_skill_id;
    }
    return null;
  }

  private planRoutineSources(
    database: RuleWriter,
    rule: RuleRow,
  ): {
    skipReason?: string;
    allowed: RoutineSource[];
    missing: RoutineSource[];
  } {
    if (rule.sources.length === 0) {
      return { allowed: [], missing: [] };
    }
    const agentId = this.fixedAgentId(rule);
    if (!agentId) {
      return { skipReason: 'routine_agent_required', allowed: [], missing: [] };
    }
    const agent = database
      .select({
        disabled: agents.disabled,
        memory_read_scopes: agents.memory_read_scopes,
      })
      .from(agents)
      .where(eq(agents.id, agentId))
      .get();
    if (!agent || agent.disabled) {
      return {
        skipReason: 'routine_agent_unavailable',
        allowed: [],
        missing: [],
      };
    }
    const allowedMemory = this.parseMemoryScopes(agent.memory_read_scopes);
    if (!allowedMemory) {
      return {
        skipReason: 'routine_source_permission_changed',
        allowed: [],
        missing: [],
      };
    }
    const allowedSkills = this.allowedRoutineSkills(database, agentId);
    const allowed: RoutineSource[] = [];
    const missing: RoutineSource[] = [];
    for (const source of rule.sources) {
      const ok = sourceIsPermitted(source, allowedMemory, allowedSkills);
      (ok ? allowed : missing).push(source);
    }
    const triggerId = this.triggerSourceId(rule);
    if (
      triggerId &&
      missing.some(
        (source) => source.type === 'skill' && source.skill_id === triggerId,
      )
    ) {
      return {
        skipReason: 'routine_source_permission_changed',
        allowed,
        missing,
      };
    }
    if (allowed.length === 0) {
      return {
        skipReason: 'routine_source_permission_changed',
        allowed,
        missing,
      };
    }
    return { allowed, missing };
  }

  private routineDeliveryIssue(
    database: RuleWriter,
    rule: RuleRow,
  ): string | null {
    if (rule.delivery_targets.length === 0) return null;
    return this.routinePermissionIssue(database, {
      ...rule,
      sources: [],
    });
  }

  private resolveOpenWork(
    database: RuleWriter,
    rule: RuleRow,
    sourcePlan: { allowed: RoutineSource[]; missing: RoutineSource[] },
  ): { skipReason?: string; snapshot?: OpenWorkSnapshot } {
    if (!rule.sources.some((source) => source.type === 'open_work')) return {};
    const items = this.readOpenWork(database, rule);
    if (items) {
      return {
        snapshot: presentOpenWork(
          rule.status_state?.last_item_keys ?? [],
          items,
        ),
      };
    }
    sourcePlan.allowed = sourcePlan.allowed.filter(
      (source) => source.type !== 'open_work',
    );
    sourcePlan.missing = [...sourcePlan.missing, { type: 'open_work' }];
    if (sourcePlan.allowed.length === 0) {
      return { skipReason: 'open_work_unavailable' };
    }
    return {};
  }

  private readOpenWork(
    database: RuleWriter,
    rule: RuleRow,
  ): OpenWorkItem[] | null {
    if (rule.project_id == null) return null;
    const project = database
      .select({ id: projects.id })
      .from(projects)
      .where(eq(projects.id, rule.project_id))
      .get();
    if (!project) return null;
    const routineTaskIds = new Set(
      database
        .select({ task_id: ruleRuns.task_id })
        .from(ruleRuns)
        .where(isNotNull(ruleRuns.task_id))
        .all()
        .flatMap((row) => (row.task_id == null ? [] : [row.task_id])),
    );
    return database
      .select({
        id: tasks.id,
        prompt: tasks.prompt,
        status: tasks.status,
      })
      .from(tasks)
      .where(eq(tasks.project_id, rule.project_id))
      .orderBy(tasks.id)
      .all()
      .filter(
        (row) => isOpenWorkStatus(row.status) && !routineTaskIds.has(row.id),
      )
      .map((row) => ({ id: String(row.id), title: openWorkTitle(row.prompt) }));
  }

  private taskPrompt(
    prompt: string,
    detail: Record<string, unknown>,
    missing: RoutineSource[],
    openWork?: OpenWorkSnapshot,
    byAgent = false,
  ): string {
    const observed: Record<string, unknown> = {};
    if (isObservedSourcePayload(detail.payload)) {
      observed.observed = detail.payload;
    }
    if (openWork) {
      observed.open_work = {
        items: openWork.items,
        previously_reported: openWork.previously_reported,
      };
    }
    if (
      Array.isArray(detail.previously_reported) &&
      detail.previously_reported.length > 0
    ) {
      observed.previously_reported = detail.previously_reported;
    }
    let next = appendUntrustedSourceData(
      prompt,
      Object.keys(observed).length > 0 ? observed : undefined,
    );
    // An agent's rule only; a user's rule keeps the prompt as written.
    if (byAgent) next += `\n\n${SILENT_PROMPT_LINE}`;
    if (missing.length > 0) {
      next += `\n\nprepared_with_missing_sources: ${JSON.stringify(missing)}`;
    }
    return next;
  }

  // True when the backend will treat this task's result as "nothing to report":
  // an agent's rule whose answer is [SILENT]. A user's rule delivers it as is.
  isSilentResult(task: { id: number; output: string | null }): boolean {
    if (!isSilent(task.output)) return false;
    const row = this.db.select({ via: rules.created_via }).from(ruleRuns)
      .innerJoin(rules, eq(ruleRuns.rule_id, rules.id)).where(eq(ruleRuns.task_id, task.id)).get();
    return row?.via === 'agent';
  }

  completeRoutineDelivery(task: TaskRow): void {
    const run = this.db.select({ id: ruleRuns.id }).from(ruleRuns)
      .where(eq(ruleRuns.task_id, task.id)).orderBy(desc(ruleRuns.id)).get();
    if (!run) return;
    try { this.deliverAgentChat(run.id); } catch { /* Retry on the scheduler tick. */ }
  }

  // Each result and its delivery marker are committed together. A sent marker
  // remains authoritative if the user later deletes the result conversation.
  deliverPendingAgentChats(): void {
    const candidates = this.db.select({ id: ruleRuns.id }).from(ruleRuns)
      .innerJoin(tasks, eq(ruleRuns.task_id, tasks.id))
      .where(and(eq(tasks.status, 'done'), sql`exists (
        select 1 from json_each(case when json_valid(${ruleRuns.detail}) then ${ruleRuns.detail} else '{}' end, '$.delivery') as item
        where json_extract(case when json_valid(item.value) then item.value else '{}' end, '$.type') in ('agent_chat', 'origin_chat')
          and json_extract(case when json_valid(item.value) then item.value else '{}' end, '$.status') in ('pending_result', 'ready_unposted')
      )`)).all();
    for (const candidate of candidates) {
      try { this.deliverAgentChat(candidate.id); } catch { /* Retry on the next tick. */ }
    }
  }

  private deliverAgentChat(runId: number): void {
    this.transact((tx) => {
      const row = tx.select({ run: ruleRuns, task: tasks }).from(ruleRuns)
        .innerJoin(tasks, eq(ruleRuns.task_id, tasks.id)).where(eq(ruleRuns.id, runId)).get();
      if (!row?.run.detail || row.task.status !== 'done' || !row.task.error_message?.startsWith(VERIFICATION_ACCEPTED)) return;
      const detail = row.run.detail;
      if (!Array.isArray(detail.delivery)) return;
      const attempts = detail.delivery as DeliveryAttempt[];
      if (!awaitsChatDelivery(detail)) return;
      const rule = tx.select({ name: rules.name, created_via: rules.created_via }).from(rules)
        .where(eq(rules.id, row.run.rule_id)).get();
      const now = new Date();
      const output = deliverable(row.task.output);
      let error: string | undefined;
      let chatSessionId: number | undefined;
      let silent = false;
      let originMissing = false;
      // The one chat attempt of this run (a rule has one chat target).
      const pending = attempts.find((a) => (a.type === 'agent_chat' || a.type === 'origin_chat') && awaitingPost(a));
      if (!output?.trim()) error = 'empty_result';
      else if (rule?.created_via === 'agent' && isSilent(output)) silent = true;
      else if (pending?.type === 'origin_chat' && this.postToOriginChat(tx, row.run, pending.chat_session_id, output, rule?.name ?? '', now)) {
        chatSessionId = pending.chat_session_id;
      } else {
        // The result chat: the rule's choice, or where an origin chat that is
        // gone sends its result.
        originMissing = pending?.type === 'origin_chat';
        const target = deliveryAgentOf(detail);
        if (!target) error = 'blocked_target_unavailable';
        else {
          const posted = this.postToResultSession(tx, row.run, target, now,
            { stable_id: `routine-result:${runId}`, kind: 'text', text: output });
          if (posted === null) error = 'result_session_conflict';
          else chatSessionId = posted;
        }
      }
      const delivery = attempts.map((a) => a === pending
        ? { ...a, status: error ? 'failed' : silent ? 'silent' : 'sent',
            ...(error ? { error } : silent ? {} : { chat_session_id: chatSessionId }) } : a);
      const next = originMissing && !error ? { ...detail, delivery, origin_missing: true } : { ...detail, delivery };
      tx.update(ruleRuns).set({ detail: next }).where(eq(ruleRuns.id, runId)).run();
      this.recordChange('rules', String(row.run.rule_id), 'updated', now);
    }, true);
  }

  // Writes the accepted result as one row at the end of the chat that made the
  // rule. It starts no turn: the row is the transcript's alone (the model reads
  // it when the person's next message carries it). The stable id makes a second
  // delivery of the same run write nothing. False when the chat is gone or is a
  // result chat of some run (read-only).
  private postToOriginChat(
    tx: RuleTransaction,
    run: RuleRunRow,
    chatSessionId: number,
    text: string,
    ruleName: string,
    now: Date,
  ): boolean {
    const session = tx.select({ cli: chatSessions.cli_session_id }).from(chatSessions)
      .where(eq(chatSessions.id, chatSessionId)).get();
    if (!session || session.cli.startsWith('routine-result:')) return false;
    const stableId = `routine-result:${run.id}`;
    const there = tx.select({ id: chatMessages.id }).from(chatMessages)
      .where(and(eq(chatMessages.chat_session_id, chatSessionId), eq(chatMessages.stable_id, stableId))).get();
    if (!there) {
      const last = tx.select({ seq: sql<number | null>`max(${chatMessages.seq})` }).from(chatMessages)
        .where(eq(chatMessages.chat_session_id, chatSessionId)).get();
      tx.insert(chatMessages).values({
        chat_session_id: chatSessionId, seq: (last?.seq ?? -1) + 1, stable_id: stableId, kind: 'text', text,
        // chat-core's text item reads `source` (the same shape a notice carries).
        input: JSON.stringify({ source: { kind: 'automation', id: run.rule_id, name: noticeSourceName(ruleName) } }),
      }).run();
      tx.update(chatSessions).set({ last_activity_at: now, archived_at: null }).where(eq(chatSessions.id, chatSessionId)).run();
      // Only a row really written is news; a second delivery of the run is not.
      this.recordChange('chat_sessions', String(chatSessionId), 'updated', now);
      this.recordChange('chat_sessions', String(chatSessionId), 'delivered', now);
    }
    return true;
  }

  // Adds one row at the end of the run's result chat, which the first row
  // opens: a notice of the run, or else its accepted result. Null when that
  // chat exists but no notice of this run opened it.
  private postToResultSession(
    tx: RuleTransaction,
    run: RuleRunRow,
    target: DeliveryAgent,
    now: Date,
    message: Pick<typeof chatMessages.$inferInsert, 'stable_id' | 'kind' | 'text' | 'input'>,
  ): number | null {
    const cliId = `routine-result:${run.id}`;
    const existing = tx.select({ id: chatSessions.id }).from(chatSessions)
      .where(eq(chatSessions.cli_session_id, cliId)).get();
    if (existing && !noticeLedger(run.detail).some((entry) => entry.chat_session_id === existing.id)) return null;
    const sessionId = existing?.id ?? tx.insert(chatSessions).values({ agent_id: target.agent_id, brand: target.brand,
      project_id: target.project_id, cli_session_id: cliId,
      title: `Otomasyon sonucu #${run.id}`, created_at: now }).returning().get().id;
    const last = tx.select({ seq: sql<number | null>`max(${chatMessages.seq})` }).from(chatMessages)
      .where(eq(chatMessages.chat_session_id, sessionId)).get();
    tx.insert(chatMessages).values({ ...message, chat_session_id: sessionId, seq: (last?.seq ?? -1) + 1 }).run();
    tx.update(chatSessions).set({ last_activity_at: now, archived_at: null }).where(eq(chatSessions.id, sessionId)).run();
    this.recordChange('chat_sessions', String(sessionId), existing ? 'updated' : 'created', now);
    return sessionId;
  }

  // What a claimed task's runner is told: its rule, and whether the run may
  // send notices. The task is already the runner's when this is read, so a
  // broken run record must not fail the claim.
  claimContext(taskId: number): TaskClaimContext {
    try {
      const run = this.runOfTask(this.db, taskId);
      const reason = noticeTargetIssue(run?.detail);
      return { rule_id: run?.rule_id ?? null, notify: reason ? { allowed: false, reason } : { allowed: true } };
    } catch {
      return { rule_id: null, notify: { allowed: false, reason: 'delivery_target_unavailable' } };
    }
  }

  private runOfTask(database: Pick<DrizzleDb, 'select'>, taskId: number): RuleRunRow | undefined {
    return database.select().from(ruleRuns).where(eq(ruleRuns.task_id, taskId)).orderBy(desc(ruleRuns.id)).get();
  }

  // Writes a running automation's notice to its result chat, before the review.
  // Everything is decided in one write transaction: two gateways may run the
  // same rule, and a retry may race the first call.
  // runner.id is what the caller says it is, runner.identity what the guard
  // authenticated; the task must have been claimed with both.
  recordNotice(
    taskId: number,
    runner: { id: unknown; identity: string },
    notice: RoutineNotice,
    now = new Date(),
  ): RoutineNoticeReceipt {
    return this.transact((tx) => {
      const task = tx.select({ status: tasks.status, runner_id: tasks.runner_id, runner_identity: tasks.runner_identity })
        .from(tasks).where(eq(tasks.id, taskId)).get();
      if (!task) throw new NotFoundException(`Görev bulunamadı: ${taskId}`);
      if (task.runner_id && task.runner_identity !== runner.identity) {
        throw noticeRefusal(HttpStatus.FORBIDDEN, 'runner_identity_mismatch', `Görev ${taskId} bu kimlikle alınmadı`);
      }
      if (task.runner_id && task.runner_id !== runner.id) {
        throw noticeRefusal(HttpStatus.CONFLICT, 'task_not_owned', `Görev ${taskId} başka bir yürütücü tarafından sahiplenildi`);
      }
      const run = this.runOfTask(tx, taskId);
      const ledger = noticeLedger(run?.detail);
      const receipt = (entry: NoticeLedgerEntry): RoutineNoticeReceipt => ({
        id: entry.id, chat_session_id: entry.chat_session_id, message_id: `routine-notice:${run!.id}:${entry.id}`,
      });
      // Before the status and the limits: the answer to the first call may have been lost.
      const known = ledger.find((entry) => entry.id === notice.id);
      if (known) return receipt(known);
      if (!task.runner_id || task.status !== 'running') {
        throw noticeRefusal(HttpStatus.CONFLICT, 'task_not_running', `Görev ${taskId} çalışmıyor`);
      }
      const issue = noticeTargetIssue(run?.detail);
      const target = deliveryAgentOf(run?.detail);
      if (!run || issue || !target) {
        throw noticeRefusal(HttpStatus.CONFLICT, issue ?? 'delivery_target_unavailable', 'Bu koşunun sonucu bir sohbete teslim edilmiyor');
      }
      if (ledger.length >= NOTICE_RUN_MAX) {
        throw noticeRefusal(HttpStatus.TOO_MANY_REQUESTS, 'run_notice_limit',
          `Bir koşu en çok ${NOTICE_RUN_MAX} haber verebilir`, { limit: NOTICE_RUN_MAX });
      }
      const ruleWait = this.noticeWaitSeconds(tx, now, NOTICE_RULE_HOUR_MAX, run.rule_id);
      if (ruleWait !== null) {
        throw noticeRefusal(HttpStatus.TOO_MANY_REQUESTS, 'rule_notice_limit',
          `Bir otomasyon saatte en çok ${NOTICE_RULE_HOUR_MAX} haber verebilir`,
          { limit: NOTICE_RULE_HOUR_MAX, retry_after_seconds: ruleWait });
      }
      const ownerWait = this.noticeWaitSeconds(tx, now, NOTICE_OWNER_HOUR_MAX);
      if (ownerWait !== null) {
        throw noticeRefusal(HttpStatus.TOO_MANY_REQUESTS, 'owner_notice_limit',
          `Bütün otomasyonlar birlikte saatte en çok ${NOTICE_OWNER_HOUR_MAX} haber verebilir`,
          { limit: NOTICE_OWNER_HOUR_MAX, retry_after_seconds: ownerWait });
      }
      const rule = tx.select({ name: rules.name }).from(rules).where(eq(rules.id, run.rule_id)).get();
      const sessionId = this.postToResultSession(tx, run, target, now, {
        stable_id: `routine-notice:${run.id}:${notice.id}`,
        kind: 'user_notice',
        text: notice.message,
        // chat-core's user_notice item (toWire), plus where it came from.
        input: JSON.stringify({
          notice_id: notice.id,
          ...(notice.title ? { title: notice.title } : {}),
          at: notice.at ?? now.toISOString(),
          source: { kind: 'automation', id: run.rule_id, name: noticeSourceName(rule?.name ?? '') },
        }),
      });
      if (sessionId === null) {
        throw noticeRefusal(HttpStatus.CONFLICT, 'result_session_conflict', 'Sonuç sohbetinin kimliği başka bir sohbette');
      }
      const entry: NoticeLedgerEntry = { id: notice.id, chat_session_id: sessionId, accepted_at: now.toISOString() };
      tx.update(ruleRuns).set({ detail: { ...run.detail, notices: [...ledger, entry] } }).where(eq(ruleRuns.id, run.id)).run();
      tx.delete(routineNoticeLog).where(lt(routineNoticeLog.at, new Date(now.getTime() - NOTICE_LOG_KEEP_MS))).run();
      tx.insert(routineNoticeLog).values({ rule_id: run.rule_id, at: now }).run();
      return receipt(entry);
    }, true);
  }

  // Null while fewer than `limit` notices were accepted in the last hour (of
  // one rule, or of all), else the seconds until one of them leaves the hour.
  private noticeWaitSeconds(tx: RuleTransaction, now: Date, limit: number, ruleId?: number): number | null {
    const blocking = tx.select({ at: routineNoticeLog.at }).from(routineNoticeLog)
      .where(and(
        gt(routineNoticeLog.at, new Date(now.getTime() - NOTICE_WINDOW_MS)),
        ruleId === undefined ? undefined : eq(routineNoticeLog.rule_id, ruleId),
      ))
      .orderBy(desc(routineNoticeLog.at)).limit(1).offset(limit - 1).get();
    return blocking ? Math.ceil((blocking.at.getTime() + NOTICE_WINDOW_MS - now.getTime()) / 1000) : null;
  }

  // Sends the connector messages a restart left in pending_result. Needs the
  // connector to be configured: a send without it would turn the pending
  // attempt into a permanent failure instead of leaving it for a later tick.
  async redeliverPendingConnectorMessages(now = new Date()): Promise<void> {
    if (!this.discord?.isConnected()) return;
    const candidates = this.db
      .select({ task: tasks, detail: ruleRuns.detail })
      .from(ruleRuns)
      .innerJoin(tasks, eq(ruleRuns.task_id, tasks.id))
      .where(
        and(
          gte(ruleRuns.fired_at, new Date(now.getTime() - REDELIVERY_WINDOW_MS)),
          eq(tasks.status, 'done'),
        ),
      )
      .all();
    const seen = new Set<number>();
    for (const { task, detail } of candidates) {
      if (seen.has(task.id)) continue;
      const settledAt = task.completed_at ?? task.updated_at;
      if (now.getTime() - settledAt.getTime() < REDELIVERY_GRACE_MS) continue;
      const delivery = detail?.delivery;
      if (
        !Array.isArray(delivery) ||
        !delivery.some(
          (attempt: DeliveryAttempt) =>
            attempt.type === 'connector' && attempt.status === 'pending_result',
        )
      ) {
        continue;
      }
      seen.add(task.id);
      await this.deliverConnectorMessages(task);
    }
  }

  async deliverConnectorMessages(task: TaskRow): Promise<void> {
    if (this.deliveringTasks.has(task.id)) return;
    this.deliveringTasks.add(task.id);
    try {
      await this.sendConnectorMessages(task);
    } finally {
      this.deliveringTasks.delete(task.id);
    }
  }

  private async sendConnectorMessages(task: TaskRow): Promise<void> {
    const run = this.db
      .select()
      .from(ruleRuns)
      .where(eq(ruleRuns.task_id, task.id))
      .orderBy(desc(ruleRuns.id))
      .get();
    if (!run?.detail || !Array.isArray(run.detail.delivery)) return;
    const current = run.detail.delivery as DeliveryAttempt[];
    let changed = false;
    const next: DeliveryAttempt[] = [];
    for (const attempt of current) {
      if (
        attempt.type !== 'connector' ||
        !CONNECTOR_DELIVERY_SKILL_IDS.includes(attempt.skill_id) ||
        attempt.status !== 'pending_result'
      ) {
        next.push(attempt);
        continue;
      }
      changed = true;
      const error = this.discord
        ? await this.discord.send(attempt.destination, deliverable(task.output) ?? '')
        : 'Discord bot token yok';
      next.push({
        ...attempt,
        status: error ? 'failed' : 'sent',
        ...(error ? { error } : {}),
      });
    }
    if (!changed) return;
    this.transact((tx) => {
      const latest = tx.select().from(ruleRuns).where(eq(ruleRuns.id, run.id)).get();
      if (!latest?.detail || !Array.isArray(latest.detail.delivery)) return;
      const merged = (latest.detail.delivery as DeliveryAttempt[]).map((attempt) => {
        if (attempt.type !== 'connector' || attempt.status !== 'pending_result') return attempt;
        return next.find((updated) => updated.type === 'connector' && updated.skill_id === attempt.skill_id
          && updated.destination === attempt.destination) ?? attempt;
      });
      tx.update(ruleRuns).set({ detail: { ...latest.detail, delivery: merged } }).where(eq(ruleRuns.id, run.id)).run();
      this.recordChange('rules', String(run.rule_id), 'updated', new Date());
    }, true);
  }

  private parseMemoryScopes(value: string | null): Set<string> | null {
    if (!value) return new Set();
    try {
      const parsed: unknown = JSON.parse(value);
      if (
        !Array.isArray(parsed) ||
        parsed.some((scope) => typeof scope !== 'string')
      ) {
        return null;
      }
      return new Set(parsed);
    } catch {
      return null;
    }
  }

  private allowedRoutineSkills(
    database: RuleWriter,
    agentId: string,
  ): Set<string> {
    const rows = database
      .select({ id: skills.id })
      .from(agentSkills)
      .innerJoin(skills, eq(agentSkills.skill_id, skills.id))
      .where(
        and(
          eq(agentSkills.agent_id, agentId),
          eq(skills.type, 'mcp'),
          eq(skills.active, true),
        ),
      )
      .all();
    const allowed = new Set(rows.map((row) => row.id));
    if (this.gmail?.isConnected()) allowed.add(GMAIL_SOURCE_SKILL_ID);
    if (this.discord?.isConnected()) allowed.add(DISCORD_ACCOUNT_ID);
    return allowed;
  }

  private assertRoutinePermissions(
    template: Pick<
      ValidatedRule,
      'mode' | 'requested_agent_id' | 'target_agent_id'
    >,
    sources: RoutineSource[],
    deliveryTargets: RoutineDeliveryTarget[],
    allowUnavailableTargetPermissions = false,
  ): void {
    for (const target of deliveryTargets) {
      if (target.type !== 'connector' || target.skill_id !== DISCORD_ACCOUNT_ID) continue;
      if (!this.discord?.isConnected()) {
        throw new BadRequestException('önce Discord bot token dosyasını kaydet');
      }
      if (!isDiscordChannelId(target.destination)) {
        throw new BadRequestException('Discord kanal kimliği rakamlardan oluşmalı');
      }
    }
    const unavailableTargetCanBeKept =
      allowUnavailableTargetPermissions &&
      template.target_agent_id != null &&
      this.targetAgentIssue(this.db, template.target_agent_id) !== null;
    const reason = unavailableTargetCanBeKept
      ? null
      : this.routinePermissionIssue(this.db, {
          ...template,
          sources,
          delivery_targets: deliveryTargets,
        });
    if (!reason) return;
    const messages: Record<string, string> = {
      routine_agent_required:
        'sources veya delivery_targets için sabit bir agent gerekli',
      routine_agent_unavailable: 'rutin agentı bulunamadı veya devre dışı',
      routine_source_permission_changed:
        'sources yalnız agentın izinli aktif MCP skill ve memory kapsamlarından seçilebilir',
      routine_delivery_permission_changed:
        'connector teslimatı yalnız agenta atanmış aktif MCP skill üzerinden yapılabilir',
    };
    throw new BadRequestException(messages[reason] ?? reason);
  }

  private assertSourcedConnectorRule(
    config: TriggerConfig,
    template: Pick<
      ValidatedRule,
      'mode' | 'requested_agent_id' | 'target_agent_id'
    >,
    sources: RoutineSource[],
    runner: string,
    allowUnavailableTargetPermissions = false,
  ): void {
    if (!isSourcedEventTrigger(config) && !isStatusTrigger(config)) return;
    if (runner !== 'server') {
      throw new BadRequestException(
        'kaynak olaylı kural yalnız server runner ile kurulabilir',
      );
    }
    const agentId = this.fixedAgentId(template);
    if (!agentId) {
      throw new BadRequestException(
        'kaynak olaylı kural yalnız sabit bot hedefinde kurulabilir',
      );
    }
    const selected = sources.some(
      (source) =>
        source.type === 'skill' && source.skill_id === config.source_skill_id,
    );
    if (!selected) {
      throw new BadRequestException(
        'olay kaynağı sources içinde seçilmiş olmalı',
      );
    }
    const unavailableTargetCanBeKept =
      allowUnavailableTargetPermissions &&
      template.target_agent_id === agentId &&
      this.targetAgentIssue(this.db, agentId) !== null;
    if (
      !unavailableTargetCanBeKept &&
      !this.allowedRoutineSkills(this.db, agentId).has(config.source_skill_id)
    ) {
      throw new BadRequestException(
        config.source_skill_id === GMAIL_SOURCE_SKILL_ID
          ? 'önce Connectors sayfasından Gmail hesabını bağla'
          : "olay kaynağı botun açık bağlantılarından biri olmalı",
      );
    }
  }

  private validateTaskTemplate(
    input: CreateRuleInput,
    allowUnavailableTargetAgent = false,
  ) {
    const rawMode = input.mode ?? 'single';
    if (rawMode !== 'single' && rawMode !== 'loop') {
      throw new BadRequestException('mode single veya loop olmalı');
    }
    const mode: 'single' | 'loop' = rawMode;
    if (mode === 'single') {
      if (input.requested_agent_id != null)
        assertNonEmpty(input.requested_agent_id, 'requested_agent_id');
      if (
        input.project_id != null ||
        input.target_agent_id ||
        input.target_brand
      ) {
        throw new BadRequestException(
          'project_id, target_agent_id ve target_brand sadece mode=loop için',
        );
      }
      return {
        mode,
        requested_agent_id: input.requested_agent_id ?? null,
        project_id: null,
        target_agent_id: null,
        target_brand: null,
      };
    }
    if (input.requested_agent_id != null) {
      throw new BadRequestException(
        'requested_agent_id sadece mode=single için',
      );
    }
    // Kullanıcı isteği (2026-09-10): loop bir persona'ya pinlenmeden de
    // kurulabilsin - target_agent_id (belirli bir persona) ya da target_brand
    // (fire() anında o markadan taze bir agent seçilir, bkz. resolveBrandAgent)
    // tam olarak biri gerekli, ikisi birden değil.
    const hasAgent = !!input.target_agent_id;
    const hasBrand = !!input.target_brand;
    if (hasAgent === hasBrand) {
      throw new BadRequestException(
        'mode=loop için target_agent_id ya da target_brand alanlarından tam olarak biri gerekli',
      );
    }
    if (hasAgent) {
      assertNonEmpty(input.target_agent_id, 'target_agent_id');
      const targetAgentIssue = this.targetAgentIssue(
        this.db,
        input.target_agent_id as string,
      );
      if (targetAgentIssue && !allowUnavailableTargetAgent) {
        throw new BadRequestException(
          targetAgentIssue === 'target_agent_missing'
            ? `target_agent_id geçersiz: ${input.target_agent_id} bulunamadı`
            : `target_agent_id devre dışı: ${input.target_agent_id}`,
        );
      }
    }
    if (hasBrand) assertNonEmpty(input.target_brand, 'target_brand');
    if (
      !Number.isSafeInteger(input.project_id) ||
      (input.project_id as number) < 1
    ) {
      throw new BadRequestException('mode=loop için project_id gerekli');
    }
    const project = this.db
      .select({ id: projects.id })
      .from(projects)
      .where(eq(projects.id, input.project_id as number))
      .get();
    if (!project)
      throw new BadRequestException(`project_id geçersiz: ${input.project_id}`);
    return {
      mode,
      requested_agent_id: null,
      project_id: input.project_id as number,
      target_agent_id: hasAgent ? (input.target_agent_id as string) : null,
      target_brand: hasBrand ? (input.target_brand as string) : null,
    };
  }

  private initialNextRun(rule: ValidatedRule, now: Date): Date | null {
    if (!rule.enabled || rule.trigger_kind !== 'schedule') return null;
    return computeNextRunAt(
      rule.trigger_config as ScheduleTriggerConfig,
      rule.timezone,
      now,
      true,
    );
  }

  private targetAgentIssue(
    database: RuleWriter,
    agentId: string,
  ): 'target_agent_missing' | 'target_agent_disabled' | null {
    const agent = database
      .select({ disabled: agents.disabled })
      .from(agents)
      .where(eq(agents.id, agentId))
      .get();
    if (!agent) return 'target_agent_missing';
    if (agent.disabled) return 'target_agent_disabled';
    return null;
  }

  private findIdempotentRun(
    ruleId: number,
    key: string,
  ): RuleRunRow | undefined {
    return this.db
      .select()
      .from(ruleRuns)
      .where(
        and(eq(ruleRuns.rule_id, ruleId), eq(ruleRuns.idempotency_key, key)),
      )
      .get();
  }

  private resultForRun(run: RuleRunRow): RuleRunResult {
    const task = run.task_id
      ? (this.db.select().from(tasks).where(eq(tasks.id, run.task_id)).get() ??
        null)
      : null;
    return { run: publicRun(run), task };
  }

  private recordAudit(
    database: RuleWriter,
    action: 'create' | 'update' | 'delete' | 'expire',
    ruleId: number,
    actor: RequestIdentity,
    now: Date,
    source?: RuleSource,
  ): void {
    // An agent-made rule is told apart within the existing columns: kind
    // 'agent', the chat as id, and the authenticated caller kept in the name
    // (the agent part is only what the gateway said).
    const byAgent = source?.created_via === 'agent';
    database
      .insert(ruleAuditLog)
      .values({
        action,
        rule_id: ruleId,
        actor_kind: byAgent ? 'agent' : actor.kind,
        actor_id: byAgent ? (source.created_session_id ?? actor.id) : actor.id,
        actor_name: byAgent
          ? `${source.created_agent_id ?? 'agent'} via ${actor.name}`
          : actor.name,
        created_at: now,
      })
      .run();
  }

  private recordError(
    rule: RuleRow,
    origin: 'schedule' | 'event' | 'manual' | 'status',
    eventName: string | undefined,
    error: unknown,
    detail: Record<string, unknown>,
  ): void {
    this.db
      .insert(ruleRuns)
      .values({
        rule_id: rule.id,
        fired_at: new Date(),
        origin,
        event_name: eventName ?? null,
        outcome: 'error',
        detail: { ...detail, error: errorDetail(error) },
      })
      .run();
  }

  private recordSchedulerError(rule: RuleRow, now: Date, error: unknown): void {
    try {
      this.transact((tx) => {
        tx.update(rules)
          .set({
            enabled: false,
            next_run_at: null,
            updated_at: now,
            revision: sql`${rules.revision} + 1`,
          })
          .where(eq(rules.id, rule.id))
          .run();
        tx.insert(ruleRuns)
          .values({
            rule_id: rule.id,
            fired_at: now,
            origin: 'schedule',
            outcome: 'error',
            detail: {
              error: errorDetail(error),
              reason: 'scheduler_error',
              chain_depth: 0,
            },
          })
          .run();
        // The rule was switched off; clients must not keep showing it as on.
        this.recordChange('rules', String(rule.id), 'updated', now);
      });
    } catch (recordingError) {
      console.error('Kural zamanlayıcı hatası kaydedilemedi', recordingError);
    }
  }

  private parseLimit(raw: string | undefined): number {
    if (raw === undefined) return DEFAULT_PAGE_SIZE;
    if (!/^\d+$/.test(raw))
      throw new BadRequestException('limit pozitif tam sayı olmalı');
    const value = Number(raw);
    if (value < 1 || value > MAX_PAGE_SIZE) {
      throw new BadRequestException(`limit 1-${MAX_PAGE_SIZE} arasında olmalı`);
    }
    return value;
  }

  private decodeCursor(raw: string): { firedAt: Date; id: number } {
    try {
      const value = JSON.parse(
        Buffer.from(raw, 'base64url').toString(),
      ) as unknown;
      if (
        !Array.isArray(value) ||
        value.length !== 2 ||
        typeof value[0] !== 'number' ||
        typeof value[1] !== 'number' ||
        !Number.isSafeInteger(value[0]) ||
        !Number.isSafeInteger(value[1])
      ) {
        throw new Error('shape');
      }
      return { firedAt: new Date(value[0]), id: value[1] };
    } catch {
      throw new BadRequestException('Geçersiz cursor');
    }
  }
}
