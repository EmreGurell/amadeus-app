// Automatic resume after a usage limit (L1): one intent per limit card, kept in localStorage so switching chats or
// restarting the app does not lose it, and an app-level clock that wakes intents when their reset time comes.
//
// The clock only marks an intent "due". Sending is done by the chat's own screen (it owns the send path, the
// composer and the queue): a mounted chat sends at once, after the checks in decideResumeFire; a chat that is not
// on screen gets an in-app notice and sends when it is opened, unless more than an hour has passed by then.

import { isTrustedRetrySource } from "@/lib/usage-limit";
import { t } from "@amadeus/chat-core/i18n";

export type ResumeKind = "resend" | "continue";
// scheduled: waiting for its time. due: its time came, the chat has not sent yet. fired: sent (once, ever).
// cancelled: switched off on the card. failed: a check failed; reason says which. stale: woke more than an hour
// late; the card asks before sending.
export type ResumeStatus = "scheduled" | "due" | "fired" | "cancelled" | "failed" | "stale";

export interface ResumeIntent {
  /** messageQueueKey of the chat ("session:<id>"). */
  chatKey: string;
  /** Id of the limit error item the intent belongs to. */
  limitId: string;
  /** When to send: the reset time plus a small grace. Epoch ms. */
  fireAt: number;
  resetsAt: number;
  /** retry_source of the reset time (only trusted ones are ever scheduled). */
  source: string;
  /** What was planned when the intent was made; the chat decides again from its transcript when it sends. */
  kind: ResumeKind;
  createdAt: number;
  account?: string;
  brand?: string;
  status: ResumeStatus;
  reason?: string;
  changedAt: number;
}

/** Wait this long past the stated reset, so a clock a few seconds off cannot cause a second limit error. */
export const AUTO_RESUME_GRACE_MS = 15_000;
/** A reset closer than this (or already past) is not scheduled: the user can retry by hand. */
export const MIN_LEAD_MS = 30_000;
/** A timer may fire a little early: this close before its time an intent counts as on time. */
export const EARLY_FIRE_TOLERANCE_MS = 1_000;
/** Woken later than this after its time (sleep, closed app): never sent on its own. */
export const MAX_LATE_MS = 60 * 60_000;
/** Intents of one account wake one at a time, at least this far apart. */
export const ACCOUNT_GAP_MS = 10_000;
/** No reset is further off than a weekly window: an intent that fires later than this after it was made is not real. */
export const MAX_RESUME_HORIZON_MS = 8 * 24 * 3_600_000;
/** Finished intents are forgotten after this long. */
const KEEP_FINISHED_MS = 7 * 24 * 3_600_000;
const MAX_INTENTS = 100;

export const CONTINUE_PROMPT = "Kullanım limiti nedeniyle yarıda kaldı. Kaldığın yerden devam et; tamamlanmış adımları yeniden yapma.";

const STORAGE_KEY = "amadeus.v2.usage-limit.resume-intents";
const STATUSES: readonly ResumeStatus[] = ["scheduled", "due", "fired", "cancelled", "failed", "stale"];

const isRecord = (value: unknown): value is Record<string, unknown> => typeof value === "object" && value !== null;
const finite = (value: unknown): value is number => typeof value === "number" && Number.isFinite(value);
const text = (value: unknown): value is string => typeof value === "string" && value !== "";

/** Why an intent may not send on its own, or null. Its time must come from a trusted source (an estimate never
 *  schedules) and be sane: after the intent was made, at or after the reset, within the horizon. Checked when
 *  intents are read from storage and again right before one is sent. */
export function resumeIntentProblem(intent: Pick<ResumeIntent, "source" | "fireAt" | "resetsAt" | "createdAt">): string | null {
  if (!isTrustedRetrySource(intent.source)) return t("sıfırlanma saatinin kaynağı güvenilir değil");
  if (!finite(intent.fireAt) || !finite(intent.resetsAt) || !finite(intent.createdAt) || intent.fireAt < intent.resetsAt
    || intent.fireAt <= intent.createdAt || intent.fireAt - intent.createdAt > MAX_RESUME_HORIZON_MS) {
    return t("otomatik devam zamanı geçersiz");
  }
  return null;
}

/** Its time has not come yet: it is not sent, whatever its status says. */
const isEarly = (fireAt: number, now: number) => fireAt - now > EARLY_FIRE_TOLERANCE_MS;

// A stored record becomes an intent only when every field has its type and resumeIntentProblem finds nothing.
// Anything else (an unknown source, a missing field, a time that is not a number or makes no sense) is dropped.
// "due" with a time still ahead (a damaged record, a clock set back) is read as scheduled: the person's choice is
// kept and the clock wakes it at its time.
function parseIntent(raw: unknown, now: number): ResumeIntent | null {
  if (!isRecord(raw) || !text(raw.chatKey) || !text(raw.limitId) || !finite(raw.fireAt) || !finite(raw.resetsAt)
    || !finite(raw.createdAt) || !finite(raw.changedAt) || !text(raw.source)
    || (raw.kind !== "resend" && raw.kind !== "continue") || !STATUSES.includes(raw.status as ResumeStatus)) return null;
  for (const optional of [raw.account, raw.brand, raw.reason]) if (optional !== undefined && typeof optional !== "string") return null;
  if (resumeIntentProblem({ source: raw.source, fireAt: raw.fireAt, resetsAt: raw.resetsAt, createdAt: raw.createdAt })) return null;
  const status = raw.status === "due" && isEarly(raw.fireAt, now) ? "scheduled" : raw.status as ResumeStatus;
  return {
    chatKey: raw.chatKey, limitId: raw.limitId, fireAt: raw.fireAt, resetsAt: raw.resetsAt, source: raw.source,
    kind: raw.kind, createdAt: raw.createdAt, changedAt: raw.changedAt, status,
    ...(text(raw.account) ? { account: raw.account } : {}), ...(text(raw.brand) ? { brand: raw.brand } : {}),
    ...(text(raw.reason) ? { reason: raw.reason } : {}),
  };
}

let cache: readonly ResumeIntent[] | null = null;
const listeners = new Set<() => void>();

function load(): readonly ResumeIntent[] {
  if (cache) return cache;
  try {
    const raw: unknown = JSON.parse(window.localStorage.getItem(STORAGE_KEY) ?? "[]");
    cache = Array.isArray(raw) ? raw.flatMap((entry) => { const intent = parseIntent(entry, Date.now()); return intent ? [intent] : []; }) : [];
  } catch {
    cache = [];
  }
  return cache;
}

function save(next: ResumeIntent[], now = Date.now()): void {
  const kept = next.filter((intent) => isOpen(intent) || now - intent.changedAt < KEEP_FINISHED_MS).slice(-MAX_INTENTS);
  cache = kept;
  try { window.localStorage.setItem(STORAGE_KEY, JSON.stringify(kept)); } catch { /* Optional; lives in memory then. */ }
  for (const listener of [...listeners]) listener();
}

/** Still waiting to be sent (by the clock or by its chat). */
export function isOpen(intent: ResumeIntent): boolean {
  return intent.status === "scheduled" || intent.status === "due";
}

export function listResumeIntents(): readonly ResumeIntent[] { return load(); }

/** Forgets the in-memory copy, so the next read comes from localStorage (an app restart, in tests). */
export function reloadResumeIntents(): void { cache = null; }

export function subscribeResumeIntents(listener: () => void): () => void {
  listeners.add(listener);
  const onStorage = (event: StorageEvent) => { if (event.key === STORAGE_KEY) { cache = null; listener(); } };
  window.addEventListener("storage", onStorage);
  return () => { listeners.delete(listener); window.removeEventListener("storage", onStorage); };
}

export function getResumeIntent(chatKey: string, limitId: string): ResumeIntent | undefined {
  return load().find((intent) => intent.chatKey === chatKey && intent.limitId === limitId);
}

function update(match: (intent: ResumeIntent) => boolean, change: Partial<ResumeIntent>, now = Date.now()): void {
  let changed = false;
  const next = load().map((intent) => {
    if (!match(intent)) return intent;
    changed = true;
    return { ...intent, ...change, changedAt: now };
  });
  if (changed) save(next, now);
}

/** Why an intent cannot be made, or null when it can. */
export function resumeRefusal(resetsAt: number, now: number): string | null {
  return resetsAt - now < MIN_LEAD_MS ? t("Sıfırlanma saati çok yakın ya da geçmiş; elle yeniden dene") : null;
}

export interface ResumePlan { chatKey: string; limitId: string; resetsAt: number; source: string; kind: ResumeKind;
  account?: string; brand?: string }

function intentOf(input: ResumePlan, status: ResumeStatus, now: number): ResumeIntent {
  return {
    chatKey: input.chatKey, limitId: input.limitId, resetsAt: input.resetsAt, fireAt: input.resetsAt + AUTO_RESUME_GRACE_MS,
    source: input.source, kind: input.kind, createdAt: now, changedAt: now, status,
    ...(input.account ? { account: input.account } : {}), ...(input.brand ? { brand: input.brand } : {}),
  };
}

export function scheduleResume(input: ResumePlan, now = Date.now()): ResumeIntent | null {
  if (resumeRefusal(input.resetsAt, now)) return null;
  const intent = intentOf(input, "scheduled", now);
  if (resumeIntentProblem(intent)) return null;
  // One live intent per chat: an older card's open intent is gone with its card.
  const next = load().filter((entry) => entry.chatKey !== input.chatKey || (entry.limitId !== input.limitId && !isOpen(entry)));
  save([...next, intent], now);
  return intent;
}

/** The card's switch was turned off: kept as cancelled, so the card does not schedule it again by itself. A card
 *  that never had an intent remembers the choice with the plan it shows, as a valid record that survives a reload;
 *  without a valid plan nothing could ever send, so nothing is stored. */
export function cancelResume(chatKey: string, limitId: string, now = Date.now(),
  plan?: Omit<ResumePlan, "chatKey" | "limitId">): void {
  const existing = getResumeIntent(chatKey, limitId);
  if (existing) {
    if (existing.status !== "fired") update((intent) => intent === existing, { status: "cancelled", reason: undefined }, now);
    return;
  }
  if (!plan) return;
  const intent = intentOf({ ...plan, chatKey, limitId }, "cancelled", now);
  if (!resumeIntentProblem(intent)) save([...load(), intent], now);
}

export function failResume(chatKey: string, limitId: string, reason: string, now = Date.now()): void {
  update((intent) => intent.chatKey === chatKey && intent.limitId === limitId && (isOpen(intent) || intent.status === "stale"),
    { status: "failed", reason }, now);
}

export function markResumeFired(chatKey: string, limitId: string, now = Date.now()): boolean {
  const existing = getResumeIntent(chatKey, limitId);
  if (!existing || existing.status === "fired" || existing.status === "cancelled") return false;
  update((intent) => intent === existing, { status: "fired", reason: undefined }, now);
  return true;
}

/** Marked due but its time has not come (the clock was set back): it waits for its time again. */
export function rescheduleResume(chatKey: string, limitId: string, now = Date.now()): void {
  update((intent) => intent.chatKey === chatKey && intent.limitId === limitId && intent.status === "due",
    { status: "scheduled" }, now);
}

/** Woke more than an hour late: the card asks instead of sending. */
export function staleResume(chatKey: string, limitId: string, now = Date.now()): void {
  update((intent) => intent.chatKey === chatKey && intent.limitId === limitId && isOpen(intent), { status: "stale" }, now);
}

/** The chat's open intents for limits that are no longer its active one: the user wrote something meanwhile. */
export function dropSupersededResumes(chatKey: string, activeLimitId: string | null, reason: string, now = Date.now()): void {
  update((intent) => intent.chatKey === chatKey && intent.limitId !== activeLimitId && (isOpen(intent) || intent.status === "stale"),
    { status: "failed", reason }, now);
}

/** A resume of this account hit the limit again: its other waiting intents would too. */
export function dropAccountResumes(accountKey: string, exceptChatKey: string, reason: string, now = Date.now()): void {
  update((intent) => intent.chatKey !== exceptChatKey && resumeAccountKey(intent) === accountKey
    && (isOpen(intent) || intent.status === "stale"), { status: "failed", reason }, now);
}

/** The chat was deleted. */
export function forgetChatResumes(chatKey: string, now = Date.now()): void {
  const next = load().filter((intent) => intent.chatKey !== chatKey);
  if (next.length !== load().length) save(next, now);
}

/** Intents the app no longer owns (a server's gateway keeps them now, chat-resume-server.ts): dropped, never sent. */
export function forgetResumesWhere(match: (intent: ResumeIntent) => boolean, now = Date.now()): void {
  const next = load().filter((intent) => !match(intent));
  if (next.length !== load().length) save(next, now);
}

/** Intents of one account (or, without an account, one brand) wake one at a time. */
export function resumeAccountKey(intent: { account?: string; brand?: string }): string | undefined {
  return intent.account ? `account:${intent.account}` : intent.brand ? `brand:${intent.brand}` : undefined;
}

// ---------------------------------------------------------------------------------------------------------
// The clock. Pure: given the intents and the time, which become due or stale, and when to look again.

export interface ClockStep { due: ResumeIntent[]; stale: ResumeIntent[]; wakeAt?: number }

export function resumeClockStep(intents: readonly ResumeIntent[], now: number): ClockStep {
  const due: ResumeIntent[] = [];
  const stale: ResumeIntent[] = [];
  let wakeAt: number | undefined;
  const wake = (at: number) => { wakeAt = wakeAt === undefined ? at : Math.min(wakeAt, at); };
  // The last time an intent of each account was woken (or sent): the next one waits ACCOUNT_GAP_MS after it.
  const lastWoken = new Map<string, number>();
  for (const intent of intents) {
    const key = resumeAccountKey(intent);
    if (!key || (intent.status !== "due" && intent.status !== "fired")) continue;
    lastWoken.set(key, Math.max(lastWoken.get(key) ?? 0, intent.changedAt));
  }
  const scheduled = intents.filter((intent) => intent.status === "scheduled").sort((a, b) => a.fireAt - b.fireAt);
  for (const intent of scheduled) {
    if (intent.fireAt > now) { wake(intent.fireAt); continue; }
    if (now - intent.fireAt > MAX_LATE_MS) { stale.push(intent); continue; }
    const key = resumeAccountKey(intent);
    const last = key ? lastWoken.get(key) : undefined;
    if (last !== undefined && now - last < ACCOUNT_GAP_MS) { wake(last + ACCOUNT_GAP_MS); continue; }
    due.push(intent);
    if (key) lastWoken.set(key, now);
  }
  return { due, stale, ...(wakeAt !== undefined ? { wakeAt } : {}) };
}

/** Applies one clock step to the store; returns when to look again. */
export function runResumeClock(now = Date.now()): number | undefined {
  const step = resumeClockStep(load(), now);
  const dueSet = new Set(step.due), staleSet = new Set(step.stale);
  if (dueSet.size || staleSet.size) {
    save(load().map((intent) => dueSet.has(intent) ? { ...intent, status: "due" as const, changedAt: now }
      : staleSet.has(intent) ? { ...intent, status: "stale" as const, changedAt: now } : intent), now);
  }
  return step.wakeAt;
}

// ---------------------------------------------------------------------------------------------------------
// The chat's checks right before it sends.

export interface ResumeFireContext {
  /** The chat's history is loaded and no load is in progress: the checks below can be trusted. */
  ready: boolean;
  /** The chat still exists. */
  chatExists: boolean;
  /** Id of the chat's active limit error (the last meaningful item), or null. */
  activeLimitId: string | null;
  /** A turn is running in this chat. */
  sending: boolean;
  /** Composer text or attachments. */
  composerBusy: boolean;
  /** Queued messages. */
  queueBusy: boolean;
  /** The chat can take a message right now (target ready, not read-only...). */
  canSend: boolean;
  /** A resend needs the failed message; a continue does not. */
  hasMessage: boolean;
  kind: ResumeKind;
}

// early: its time has not come; nothing is sent and the intent goes back to scheduled.
export type ResumeFireDecision = { action: "send" } | { action: "wait" } | { action: "fail"; reason: string } | { action: "stale" }
  | { action: "early" };

export function decideResumeFire(intent: ResumeIntent, ctx: ResumeFireContext, now: number): ResumeFireDecision {
  // Source and time once more, right before the send: an intent that is not sane is closed without sending.
  const problem = resumeIntentProblem(intent);
  if (problem) return { action: "fail", reason: problem };
  if (isEarly(intent.fireAt, now)) return { action: "early" };
  if (now - intent.fireAt > MAX_LATE_MS) return { action: "stale" };
  if (!ctx.ready) return { action: "wait" };
  if (!ctx.chatExists) return { action: "fail", reason: t("sohbet bulunamadı") };
  if (ctx.activeLimitId !== intent.limitId) return { action: "fail", reason: t("sohbette bu limitten sonra yeni bir mesaj var") };
  if (ctx.sending) return { action: "fail", reason: t("sohbette süren bir tur var") };
  if (ctx.composerBusy) return { action: "fail", reason: t("yazı alanında mesaj ya da ek var") };
  if (ctx.queueBusy) return { action: "fail", reason: t("kuyrukta bekleyen mesaj var") };
  if (ctx.kind === "resend" && !ctx.hasMessage) return { action: "fail", reason: t("gönderilemeyen mesaj bulunamadı") };
  if (!ctx.canSend) return { action: "wait" };
  return { action: "send" };
}
