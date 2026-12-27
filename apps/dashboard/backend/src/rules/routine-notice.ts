import { BadRequestException, HttpException, HttpStatus } from '@nestjs/common';
import type { RequestIdentity } from '../devices/auth-identity';

// H7.3e-3a: the one-line notice a running automation may send before a person
// reviews its result. Written by RulesService.recordNotice.
export const NOTICE_MESSAGE_MAX_CHARS = 200;
export const NOTICE_TITLE_MAX_CHARS = 60;
export const NOTICE_RUN_MAX = 5;
export const NOTICE_RULE_HOUR_MAX = 12;
// All rules together, deleted ones included: making a rule again does not
// give it a fresh hour.
export const NOTICE_OWNER_HOUR_MAX = 30;
export const NOTICE_WINDOW_MS = 60 * 60_000;
export const NOTICE_LOG_KEEP_MS = 24 * 60 * 60_000;
const NOTICE_SOURCE_NAME_MAX_CHARS = 80;

const NOTICE_ID = /^[A-Za-z0-9_-]{8,64}$/;
const RFC3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/;

// The gateway tells these apart by code: a 409 of PATCH means the task is
// lost, while here only task_not_owned and task_not_running do; the others
// only mean "no notice".
export type NoticeRefusalCode =
  | 'runner_credential_required'
  | 'runner_identity_mismatch'
  | 'task_not_owned'
  | 'task_not_running'
  | 'delivery_target_not_chat'
  | 'delivery_target_unavailable'
  | 'result_session_conflict'
  | 'run_notice_limit'
  | 'rule_notice_limit'
  | 'owner_notice_limit';

export interface RoutineNotice {
  id: string;
  message: string;
  title?: string;
  at?: string;
}

export interface RoutineNoticeReceipt {
  id: string;
  chat_session_id: number;
  message_id: string;
}

// What a run keeps of its notices, in rule_runs.detail.notices (at most
// NOTICE_RUN_MAX). It outlives the chat, so deleting the chat neither resets
// the run's limit nor lets a repeated id write twice. The hourly limits are
// counted in routine_notice_log instead, which outlives the rule too.
export interface NoticeLedgerEntry {
  id: string;
  chat_session_id: number;
  accepted_at: string; // the server's clock, never the runner's
}

export interface TaskClaimContext {
  rule_id: number | null;
  notify: { allowed: boolean; reason?: NoticeRefusalCode };
}

export function noticeLedger(detail: Record<string, unknown> | null | undefined): NoticeLedgerEntry[] {
  return Array.isArray(detail?.notices) ? (detail.notices as NoticeLedgerEntry[]) : [];
}

const REFUSAL_ERRORS = {
  [HttpStatus.FORBIDDEN]: 'Forbidden',
  [HttpStatus.CONFLICT]: 'Conflict',
  [HttpStatus.TOO_MANY_REQUESTS]: 'Too Many Requests',
} as const;

export function noticeRefusal(
  status: keyof typeof REFUSAL_ERRORS,
  code: NoticeRefusalCode,
  message: string,
  extra: Record<string, number> = {},
): HttpException {
  return new HttpException({ statusCode: status, error: REFUSAL_ERRORS[status], code, message, ...extra }, status);
}

// The credential a runner works with: its own device token, or the deprecated
// shared service token. A person's session (or no identity at all) is neither.
export function assertRunnerCredential(identity: RequestIdentity | undefined): asserts identity is RequestIdentity {
  if (identity?.kind === 'device' || identity?.kind === 'legacy') return;
  throw noticeRefusal(HttpStatus.FORBIDDEN, 'runner_credential_required', 'Haber yalnız görevi çalıştıran yürütücünün kimliğiyle gönderilebilir');
}

// The form tasks.runner_identity keeps.
export function runnerIdentityKey(identity: RequestIdentity): string {
  return `${identity.kind}:${identity.id}`;
}

// One visible line, by the gateway's NotifyUser rule: white space controls
// become a space, other control and format characters (and lone surrogates)
// are dropped.
function noticeLine(value: string): string {
  return value
    .replace(/[\n\r\t\v\f\x85\p{Zl}\p{Zp}]/gu, ' ')
    .replace(/[\p{Cc}\p{Cf}\p{Cs}]/gu, '')
    .replace(/\s+/g, ' ')
    .trim();
}

// A rule's name has no length limit of its own, and every notice carries it.
export function noticeSourceName(name: string): string {
  return Array.from(noticeLine(name)).slice(0, NOTICE_SOURCE_NAME_MAX_CHARS).join('').trimEnd();
}

export function parseRoutineNotice(input: unknown): RoutineNotice {
  if (input === null || typeof input !== 'object' || Array.isArray(input)) {
    throw new BadRequestException('JSON nesnesi gerekli');
  }
  const { id, type, message, title, at } = input as Record<string, unknown>;
  if (type !== 'notice') throw new BadRequestException('type yalnız notice olabilir');
  if (typeof id !== 'string' || !NOTICE_ID.test(id)) {
    throw new BadRequestException('id 8-64 karakter olmalı (harf, rakam, _ ve -)');
  }
  const line = typeof message === 'string' ? noticeLine(message) : '';
  if (line === '' || Array.from(line).length > NOTICE_MESSAGE_MAX_CHARS) {
    throw new BadRequestException(`message temizlendikten sonra 1-${NOTICE_MESSAGE_MAX_CHARS} karakter olmalı`);
  }
  const notice: RoutineNotice = { id, message: line };
  if (title !== undefined && title !== null) {
    const titleLine = typeof title === 'string' ? noticeLine(title) : null;
    if (titleLine === null || Array.from(titleLine).length > NOTICE_TITLE_MAX_CHARS) {
      throw new BadRequestException(`title en fazla ${NOTICE_TITLE_MAX_CHARS} karakterli bir metin olmalı`);
    }
    if (titleLine !== '') notice.title = titleLine;
  }
  if (at !== undefined && at !== null) {
    const time = typeof at === 'string' && RFC3339.test(at) ? Date.parse(at) : NaN;
    if (Number.isNaN(time)) throw new BadRequestException('at RFC 3339 biçiminde bir zaman olmalı');
    notice.at = new Date(time).toISOString();
  }
  return notice;
}
