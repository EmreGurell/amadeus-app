import { locale, t } from "./i18n.ts";
// Usage limits on a chat's terminal error, shared by desktop and mobile.
//
// The gateway marks a usage-limit failure with structured fields on the error event (L1): code "usage_limit",
// error_class, retry_at + retry_source, limit_window, brand, account, has_fallback. Those fields are the source of
// truth. Errors stored before they existed carry only their text: for those (and only those) the CLI's own wording
// is matched as a fallback. Confirmed wording: Claude CLI "You've hit your session limit · resets 1am
// (Europe/Istanbul)" and the router's "rate limit hit mid-stream". Everything else is matched only on explicit
// limit phrases so generic failures (timeouts, context/token limits, auth) stay ordinary errors.

export const USAGE_LIMIT_CODE = "usage_limit";

// How sure the reset time is. provider: the provider/CLI said so; usage_window: the full window's resets_at from the
// usage service; retry_after: HTTP Retry-After; estimate: Amadeus's own cooldown guess.
export type RetrySource = "provider" | "usage_window" | "retry_after" | "estimate";
const RETRY_SOURCES: readonly string[] = ["provider", "usage_window", "retry_after", "estimate"];

// A reset time from these sources is good enough to resend on its own; an estimate is not.
export function isTrustedRetrySource(source: string | undefined): source is "provider" | "usage_window" | "retry_after" {
  return source === "provider" || source === "usage_window" || source === "retry_after";
}

// Classes that are failures of the account, not limits: never drawn as a limit, never resumed on their own.
const NOT_A_LIMIT_CLASSES = new Set(["payment_required", "auth"]);
const LIMIT_CLASSES = new Set(["rate_limited", "quota_exhausted"]);

export interface LimitFields {
  code?: string;
  errorClass?: string;
  retryAt?: string;
  retrySource?: string;
  limitWindow?: string;
  account?: string;
  brand?: string;
  hasFallback?: boolean;
}

const isRecord = (value: unknown): value is Record<string, unknown> => typeof value === "object" && value !== null;
const nonEmpty = (value: unknown): value is string => typeof value === "string" && value.trim() !== "";

// Go's zero time ("0001-01-01T00:00:00Z") is what an event without a retry time carries.
export function knownTime(raw: unknown): raw is string {
  if (!nonEmpty(raw)) return false;
  const at = Date.parse(raw);
  return Number.isFinite(at) && new Date(at).getUTCFullYear() > 1;
}

// The structured fields of an error, read from the snake_case shape the gateway, the journal and the stored item's
// input all use. Unknown or malformed values are left out.
export function limitFieldsFromSnake(raw: unknown): LimitFields {
  if (!isRecord(raw)) return {};
  return {
    ...(nonEmpty(raw.code) ? { code: raw.code } : {}),
    ...(nonEmpty(raw.error_class) ? { errorClass: raw.error_class } : {}),
    ...(knownTime(raw.retry_at) ? { retryAt: raw.retry_at } : {}),
    ...(nonEmpty(raw.retry_source) && RETRY_SOURCES.includes(raw.retry_source) ? { retrySource: raw.retry_source } : {}),
    ...(nonEmpty(raw.limit_window) ? { limitWindow: raw.limit_window } : {}),
    ...(nonEmpty(raw.account) ? { account: raw.account } : {}),
    ...(nonEmpty(raw.brand) ? { brand: raw.brand } : {}),
    ...(typeof raw.has_fallback === "boolean" ? { hasFallback: raw.has_fallback } : {}),
  };
}

export function limitFieldsToSnake(fields: LimitFields): Record<string, unknown> {
  return {
    ...(fields.code ? { code: fields.code } : {}),
    ...(fields.errorClass ? { error_class: fields.errorClass } : {}),
    ...(fields.retryAt ? { retry_at: fields.retryAt } : {}),
    ...(fields.retrySource ? { retry_source: fields.retrySource } : {}),
    ...(fields.limitWindow ? { limit_window: fields.limitWindow } : {}),
    ...(fields.account ? { account: fields.account } : {}),
    ...(fields.brand ? { brand: fields.brand } : {}),
    ...(fields.hasFallback !== undefined ? { has_fallback: fields.hasFallback } : {}),
  };
}

// ---------------------------------------------------------------------------------------------------------
// Text fallback (errors stored before the structured fields).

export interface TextUsageLimit {
  brand?: string;
  resetsAt?: Date;
  /** True only when the reset came from an absolute timestamp (epoch). Wall-clock forms ("resets 1am") are
   *  resolved against `now`, so they are wrong for an error read long after it happened. */
  resetsAtAbsolute?: boolean;
}

const LIMIT_PATTERNS: RegExp[] = [
  /you(?:'ve| have) (?:hit|reached|exceeded) (?:your|the|this) (?:[\w'-]+ ){0,3}?(?:usage|session|weekly|monthly|daily|hourly|5-hour|five-hour|rate) limit/,
  /\b(?:usage|session|weekly|monthly|daily|5-hour|five-hour) limit (?:reached|hit|exceeded)/,
  /\bhit your (?:usage|session|weekly|monthly|5-hour) limit/,
  /\brate[ _-]?limit(?:ed|_error|_exceeded)?\b/,
  /\btoo many requests\b/,
  /\b(?:http|status|error|code)[ :]*429\b|\b429 (?:too many|rate)/,
  /\binsufficient_quota\b|exceeded your current quota|\bquota (?:exceeded|exhausted|reached)\b/,
];

const CODE_PATTERN = /^(?:rate_limit(?:ed|_error|_exceeded)?|usage_limit(?:_reached)?|insufficient_quota|too_many_requests)$/;

function normalize(text: string): string {
  return text.replace(/[‘’]/g, "'").toLowerCase();
}

function inferBrand(raw: string): string | undefined {
  if (/\bclaude\b|anthropic/i.test(raw)) return "claude";
  if (/\bcodex\b|openai|chatgpt/i.test(raw)) return "codex";
  return undefined;
}

const MONTHS = ["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"];

function zoneParts(instant: number, zone: string): { y: number; m: number; d: number; h: number; mi: number } {
  const parts = new Intl.DateTimeFormat("en-US", { timeZone: zone, hourCycle: "h23", year: "numeric", month: "numeric",
    day: "numeric", hour: "numeric", minute: "numeric" }).formatToParts(new Date(instant));
  const get = (type: string) => Number(parts.find((part) => part.type === type)?.value);
  return { y: get("year"), m: get("month"), d: get("day"), h: get("hour"), mi: get("minute") };
}

function zonedInstant(y: number, m: number, d: number, h: number, mi: number, zone: string): number {
  const wall = Date.UTC(y, m - 1, d, h, mi);
  let guess = wall;
  for (let i = 0; i < 2; i++) {
    const p = zoneParts(guess, zone);
    guess += wall - Date.UTC(p.y, p.m - 1, p.d, p.h, p.mi);
  }
  return guess;
}

function parseResetsAt(raw: string, now: Date): Pick<TextUsageLimit, "resetsAt" | "resetsAtAbsolute"> {
  const epoch = /limit reached\|(\d{10,13})\b/i.exec(raw);
  if (epoch) {
    const value = Number(epoch[1]);
    const date = new Date(epoch[1]!.length === 13 ? value : value * 1000);
    return Number.isNaN(date.getTime()) ? {} : { resetsAt: date, resetsAtAbsolute: true };
  }
  // "resets 1am (Europe/Istanbul)", "resets 2:30pm (UTC)", "resets Oct 30, 2pm (Europe/Istanbul)".
  // A zone is required: without it the wall-clock time cannot be placed, so nothing is guessed.
  const match = /resets?\s+(?:at\s+)?(?:(?:on\s+)?([a-z]{3})[a-z]*\.?\s+(\d{1,2}),?\s+(?:at\s+)?)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\s*\(([A-Za-z_]+(?:\/[A-Za-z_+\-0-9]+)*)\)/i.exec(raw);
  if (!match) return {};
  const [, monthName, day, hourText, minuteText, meridiem, zone] = match;
  if (!meridiem && minuteText === undefined) return {};
  let hour = Number(hourText);
  const minute = minuteText === undefined ? 0 : Number(minuteText);
  if (meridiem) {
    if (hour < 1 || hour > 12) return {};
    hour = (hour % 12) + (meridiem.toLowerCase() === "pm" ? 12 : 0);
  }
  if (hour > 23 || minute > 59) return {};
  try {
    const today = zoneParts(now.getTime(), zone!);
    let resets: number;
    if (monthName) {
      const month = MONTHS.indexOf(monthName.toLowerCase()) + 1;
      if (month === 0) return {};
      resets = zonedInstant(today.y, month, Number(day), hour, minute, zone!);
      if (resets < now.getTime() - 24 * 3_600_000) resets = zonedInstant(today.y + 1, month, Number(day), hour, minute, zone!);
    } else {
      resets = zonedInstant(today.y, today.m, today.d, hour, minute, zone!);
      if (resets <= now.getTime()) resets = zonedInstant(today.y, today.m, today.d + 1, hour, minute, zone!);
    }
    return Number.isFinite(resets) ? { resetsAt: new Date(resets) } : {};
  } catch {
    return {};
  }
}

/** The legacy text match: a limit by the CLI's wording (or a limit-like code). */
export function classifyUsageLimit(
  message: string | undefined | null,
  options: { brand?: string; code?: string; now?: Date } = {},
): TextUsageLimit | null {
  const raw = (message ?? "").trim();
  const code = (options.code ?? "").toLowerCase();
  if (!raw && !CODE_PATTERN.test(code)) return null;
  const text = normalize(raw);
  if (!CODE_PATTERN.test(code) && !LIMIT_PATTERNS.some((pattern) => pattern.test(text))) return null;
  const brand = options.brand || inferBrand(raw);
  return { ...(brand ? { brand } : {}), ...parseResetsAt(raw, options.now ?? new Date()) };
}

// ---------------------------------------------------------------------------------------------------------
// One answer for "is this error a usage limit, and what do we know about it".

export interface UsageLimitInfo {
  /** True when the gateway's structured fields said so; false for the text fallback. */
  structured: boolean;
  brand?: string;
  account?: string;
  limitWindow?: string;
  errorClass?: string;
  resetsAt?: Date;
  /** Where resetsAt came from; "text" for the legacy wording match. */
  source?: RetrySource | "text";
  /** For the text fallback: the reset was an absolute timestamp, not a wall-clock time. */
  resetsAtAbsolute?: boolean;
  /** Known only from the structured fields: another account this chat could use exists (true) or none (false). */
  hasFallback?: boolean;
}

interface LimitErrorLike extends LimitFields {
  kind: string;
  text?: string;
}

export function usageLimitOf(item: LimitErrorLike | undefined | null, options: { brand?: string; now?: Date } = {}): UsageLimitInfo | null {
  if (!item || item.kind !== "error") return null;
  if (item.errorClass && NOT_A_LIMIT_CLASSES.has(item.errorClass)) return null;
  const structured = item.code === USAGE_LIMIT_CODE || (!item.code && !!item.errorClass && LIMIT_CLASSES.has(item.errorClass));
  if (structured) {
    const at = knownTime(item.retryAt) ? new Date(item.retryAt) : undefined;
    const source: RetrySource | undefined = at
      ? (item.retrySource && RETRY_SOURCES.includes(item.retrySource) ? item.retrySource as RetrySource : "estimate")
      : undefined;
    const brand = item.brand || options.brand;
    return {
      structured: true,
      ...(brand ? { brand } : {}),
      ...(item.account ? { account: item.account } : {}),
      ...(item.limitWindow ? { limitWindow: item.limitWindow } : {}),
      ...(item.errorClass ? { errorClass: item.errorClass } : {}),
      ...(at ? { resetsAt: at, source } : {}),
      ...(item.hasFallback !== undefined ? { hasFallback: item.hasFallback } : {}),
    };
  }
  // A structured code that is not a limit (authentication_failed, a future one) is not guessed from text.
  if (item.code && !CODE_PATTERN.test(item.code.toLowerCase())) return null;
  const text = classifyUsageLimit(item.text, { brand: options.brand, code: item.code, now: options.now });
  if (!text) return null;
  return {
    structured: false,
    ...(text.brand ? { brand: text.brand } : {}),
    ...(text.resetsAt ? { resetsAt: text.resetsAt, source: "text" as const } : {}),
    ...(text.resetsAtAbsolute ? { resetsAtAbsolute: true } : {}),
  };
}

/** Plain-language kind of limit, or undefined when nothing is known. */
export function limitKindLabel(info: Pick<UsageLimitInfo, "limitWindow" | "errorClass">): string | undefined {
  switch (info.limitWindow) {
    case "five_hour": return t("5 saatlik oturum limiti");
    case "weekly": return t("haftalık limit");
    case "weekly_model": return t("haftalık model limiti");
    case "primary": return t("kısa dönem kullanım limiti");
    case "secondary": return t("uzun dönem kullanım limiti");
    default: break;
  }
  if (info.errorClass === "quota_exhausted") return "kota";
  if (info.errorClass === "rate_limited") return t("hız sınırı");
  return undefined;
}

/** "yaklaşık 3 saat sonra · 01:00" (adds the day when it is not today). */
export function formatUsageReset(resetsAt: Date, now: Date = new Date()): string {
  const minutes = Math.round((resetsAt.getTime() - now.getTime()) / 60_000);
  const time = formatClock(resetsAt);
  const sameDay = resetsAt.toDateString() === now.toDateString();
  const clock = sameDay ? time : `${new Intl.DateTimeFormat(locale(), { day: "numeric", month: "short" }).format(resetsAt)} ${time}`;
  if (minutes <= 0) return clock;
  const relative = minutes < 60 ? t("{minutes} dk sonra", { minutes })
    : minutes < 48 * 60 ? t("yaklaşık {minutes} saat sonra", { minutes: Math.round(minutes / 60) })
      : t("{minutes} gün sonra", { minutes: Math.round(minutes / 1440) });
  return `${relative} · ${clock}`;
}

/** "14:05" */
export function formatClock(at: Date): string {
  return new Intl.DateTimeFormat(locale(), { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(at);
}

/** "3 sa 12 dk" / "4 dk 05 sn" / "12 sn" for a countdown. */
export function formatCountdown(ms: number): string {
  const total = Math.max(0, Math.ceil(ms / 1000));
  const h = Math.floor(total / 3600), m = Math.floor((total % 3600) / 60), s = total % 60;
  if (h > 0) return `${h} sa ${String(m).padStart(2, "0")} dk`;
  if (m > 0) return `${m} dk ${String(s).padStart(2, "0")} sn`;
  return `${s} sn`;
}

// ---------------------------------------------------------------------------------------------------------
// Active limit in a transcript (moved from the desktop, VPS-3; it re-exports these unchanged). Pure so it can be tested
// without UI.

export interface LimitItem {
  id: string; kind: string; text?: string; code?: string; errorClass?: string; retryAt?: string; retrySource?: string;
  limitWindow?: string; account?: string; brand?: string; hasFallback?: boolean; attachments?: unknown[]; input?: unknown;
}

// A mid-turn user message (N41, input.mid_turn) is inside a turn: it never opens one.
const opensTurn = (item: LimitItem) => (item.kind === "user" && (item.input as { mid_turn?: unknown } | null | undefined)?.mid_turn !== true)
  || item.kind === "room_update";

// A user message the app sent on its own to resume after a limit (input.auto_resume: "resend" | "continue").
export const AUTO_RESUME_INPUT_KEY = "auto_resume";
export function autoResumeKindOf(item: { kind: string; input?: unknown } | undefined): "resend" | "continue" | undefined {
  if (item?.kind !== "user" || typeof item.input !== "object" || item.input === null) return undefined;
  const value = (item.input as Record<string, unknown>)[AUTO_RESUME_INPUT_KEY];
  return value === "resend" || value === "continue" ? value : undefined;
}

// A user message the gateway sent when a ScheduleWakeup came due (input.auto_resume: "wakeup", H7.2c). Kept apart from
// autoResumeKindOf on purpose: that one means "after a usage limit" (the mobile app labels it so, and a failed turn
// that opened with one is a follow-up), and a wakeup is neither.
export function isWakeupTurn(item: { kind: string; input?: unknown } | undefined): boolean {
  if (item?.kind !== "user" || typeof item.input !== "object" || item.input === null) return false;
  return (item.input as Record<string, unknown>)[AUTO_RESUME_INPUT_KEY] === "wakeup";
}

export interface ActiveUsageLimit<T extends LimitItem = LimitItem> {
  /** Id of the limit error item; a new limit error is a new id. */
  id: string;
  text: string;
  /** The limit error item itself (structured fields when the gateway sent them). */
  item: T;
  /** The user message this failure belongs to. Absent when it cannot be told safely (see below). */
  user?: T;
  /** The failed turn ran a tool or showed part of an answer: sending the same message again could repeat work. */
  partial: boolean;
  /** The failed turn was itself an automatic resume (its opener carries input.auto_resume). */
  followUp: boolean;
}

const isLimitError = (item: LimitItem | undefined) => !!item && item.kind === "error" && usageLimitOf(item) !== null;
const isBookkeeping = (item: LimitItem) => item.kind === "done" || item.kind === "fast_warning";

/** The limit the composer should show a card for: the transcript's last meaningful item is a usage-limit error
 *  (or a plain error right after one in the same turn: an older gateway could add a second, generic failure after
 *  the limit). Sending anything new puts a user item after it, so the card goes away on its own. `user` is only
 *  set when no finished turn (`done`) sits between that message and the error; otherwise the failed prompt was
 *  handed back to the composer and the last user item in the transcript is an older, already answered one. */
export function findActiveUsageLimit<T extends LimitItem>(items: readonly T[]): ActiveUsageLimit<T> | null {
  let end = items.length - 1;
  while (end >= 0 && isBookkeeping(items[end]!)) end--;
  let last = items[end];
  if (last?.kind === "error" && !isLimitError(last)) {
    let before = end - 1;
    while (before >= 0 && isBookkeeping(items[before]!)) before--;
    if (isLimitError(items[before])) { end = before; last = items[before]; }
  }
  if (!last || !isLimitError(last)) return null;
  let userIndex = end - 1;
  while (userIndex >= 0 && !opensTurn(items[userIndex]!)) userIndex--;
  const turnItems = items.slice(Math.max(userIndex + 1, 0), end);
  const opener = userIndex >= 0 ? items[userIndex] : undefined;
  const user = opener && opener.kind === "user" && !turnItems.some((item) => item.kind === "done") ? opener : undefined;
  const partial = turnItems.some((item) => item.kind === "tool" || item.kind === "image"
    || (item.kind === "text" && (item.text ?? "").trim() !== ""));
  return { id: last.id, text: last.text ?? "", item: last, ...(user ? { user } : {}), partial,
    followUp: autoResumeKindOf(user ?? opener) !== undefined };
}

/** Reset time and its trust for a card: structured fields as sent; a text time only when it can be placed (an
 *  absolute epoch, or a wall-clock time seen live and resolved against when it was seen). */
export function cardLimitInfo(item: LimitItem, options: { brand?: string; live: boolean; observedAt: Date }): UsageLimitInfo | null {
  const info = usageLimitOf(item, { brand: options.brand, now: options.observedAt });
  if (!info) return null;
  if (info.source !== "text") return info;
  if (info.resetsAtAbsolute || options.live) return { ...info, source: "provider" };
  const { resetsAt: _drop, source: _source, ...rest } = info;
  return rest;
}
