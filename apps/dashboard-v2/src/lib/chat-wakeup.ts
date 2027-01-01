import { oneLine } from "@amadeus/chat-core/plain-text";
import { apiJson } from "@/lib/api";
import { CHAT_GOAL_OLD_GATEWAY_RETRY_MS, endpointMissing } from "@/lib/chat-goal";
import { apiTargetOf, bodylessTargetTail, targetTail } from "@/lib/session-ref";
import { locale, t } from "@amadeus/chat-core/i18n";

// A chat's pending wakeup (H7.2c ScheduleWakeup, shown in H7.2e): GET /v1/chat/wakeup and the cancel POST. The answer
// carries the reason the model gave and when it will wake; its note to itself is never sent to a client.

export interface ChatWakeup { wakeAt: string; reason: string; chain: number }
/** Results of sub-agents that will wake the chat once it is idle (H6.1d): how many, and since when. */
export interface SubagentWake { count: number; since: string }
/** The chat's Workflow that goes on in the background (H7.4d): the model's title, and since when. */
export interface BackgroundWorkflow { title: string; since: string }
export interface ChatWakeupState { sessionId: string; wakeup: ChatWakeup | null; subagent: SubagentWake | null; workflow: BackgroundWorkflow | null }

const isRecord = (value: unknown): value is Record<string, unknown> => typeof value === "object" && value !== null && !Array.isArray(value);

// null: not an answer of the wakeup route (no `wakeup` field).
export function parseChatWakeupResponse(raw: unknown): ChatWakeupState | null {
  if (!isRecord(raw) || !("wakeup" in raw)) return null;
  const sessionId = typeof raw.session_id === "string" ? raw.session_id : "";
  const sub = raw.subagent;
  const subagent: SubagentWake | null = isRecord(sub) && typeof sub.count === "number" && sub.count > 0
    ? { count: sub.count, since: typeof sub.since === "string" ? sub.since : "" } : null;
  const run = raw.workflow;
  const workflow: BackgroundWorkflow | null = isRecord(run) && typeof run.title === "string"
    ? { title: run.title, since: typeof run.since === "string" ? run.since : "" } : null;
  const wake = raw.wakeup;
  if (!isRecord(wake) || typeof wake.wake_at !== "string" || Number.isNaN(Date.parse(wake.wake_at))) return { sessionId, wakeup: null, subagent, workflow };
  return { sessionId, subagent, workflow, wakeup: {
    wakeAt: wake.wake_at, reason: typeof wake.reason === "string" ? wake.reason : "",
    chain: typeof wake.chain === "number" ? wake.chain : 1,
  } };
}

export const WAKEUP_REASON_MAX_CHARS = 200;
// The model's reason is untrusted: one line of plain text, no invisible characters, clipped.
export const wakeupReasonLine = (reason: string): string => oneLine(reason, WAKEUP_REASON_MAX_CHARS);

// "14:05", with the day first when it is not today.
export function wakeupWhenText(wakeAt: string, now: Date = new Date()): string {
  const when = new Date(wakeAt);
  const clock = when.toLocaleTimeString(locale(), { hour: "2-digit", minute: "2-digit", hour12: false });
  if (when.toDateString() === now.toDateString()) return clock;
  return `${when.toLocaleDateString(locale(), { day: "numeric", month: "short" })} ${clock}`;
}

// Gateways (by target; "" = this Mac) whose router has no wakeup route (an older one, or -chat-wakeup off), with when that
// was seen: not asked again for a while (the same rule the goal card follows), so a chat opened or a turn ended costs
// no request there.
const oldGateways = new Map<string, number>();
const gatewayKey = (env?: string): string => apiTargetOf(env) ?? "";
let clock: () => number = () => Date.now();
const isOldGateway = (key: string): boolean => {
  const markedAt = oldGateways.get(key);
  return markedAt !== undefined && clock() - markedAt < CHAT_GOAL_OLD_GATEWAY_RETRY_MS;
};
export function resetWakeupEndpointMemory(): void { oldGateways.clear(); }

// null: the gateway does not know wakeups. Other failures throw.
export async function readChatWakeup(ids: { sessionId?: string | null; cliSessionId?: string | null },
  env?: string): Promise<ChatWakeupState | null> {
  const key = gatewayKey(env);
  if (isOldGateway(key)) return null;
  const query = ids.sessionId ? `session_id=${encodeURIComponent(ids.sessionId)}`
    : `cli_session_id=${encodeURIComponent(ids.cliSessionId ?? "")}`;
  let raw: unknown;
  try {
    raw = await apiJson<unknown>("gateway", "GET", `/v1/chat/wakeup?${query}`, ...bodylessTargetTail(env));
  } catch (error) {
    if (endpointMissing(error)) { oldGateways.set(key, clock()); return null; }
    throw error;
  }
  const state = parseChatWakeupResponse(raw);
  if (state) oldGateways.delete(key);
  return state;
}

export async function cancelChatWakeup(sessionId: string, env?: string): Promise<ChatWakeupState> {
  const state = parseChatWakeupResponse(await apiJson<unknown>("gateway", "POST", "/v1/chat/wakeup",
    { session_id: sessionId, action: "cancel" }, ...targetTail(env)));
  if (!state) throw new Error(t("Uyandırma yanıtı okunamadı"));
  return state;
}

// Cancelling the sub-agent wake writes its results off: the chat is not woken for them (H6.1d).
export async function cancelSubagentWake(sessionId: string, env?: string): Promise<ChatWakeupState> {
  const state = parseChatWakeupResponse(await apiJson<unknown>("gateway", "POST", "/v1/chat/wakeup",
    { session_id: sessionId, action: "cancel", target: "subagent" }, ...targetTail(env)));
  if (!state) throw new Error(t("Uyandırma yanıtı okunamadı"));
  return state;
}

// Ends the chat's background workflow, its helpers with it (H7.4d).
export async function stopBackgroundWorkflow(sessionId: string, env?: string): Promise<ChatWakeupState> {
  const state = parseChatWakeupResponse(await apiJson<unknown>("gateway", "POST", "/v1/chat/wakeup",
    { session_id: sessionId, action: "cancel", target: "workflow" }, ...targetTail(env)));
  if (!state) throw new Error(t("Uyandırma yanıtı okunamadı"));
  return state;
}

const MAX_ERROR_LENGTH = 200;
// The strip's error line: the gateway's own Turkish reason ({"error": ...}), else a fixed line.
export function wakeupErrorText(error: unknown): string {
  const body = (error as { body?: unknown } | null)?.body;
  if (typeof body === "string") {
    try {
      const reason = (JSON.parse(body) as { error?: unknown } | null)?.error;
      if (typeof reason === "string" && reason.trim()) return oneLine(reason, MAX_ERROR_LENGTH);
    } catch { /* not the gateway's JSON */ }
  }
  return t("Uyandırma iptal edilemedi.");
}

// A notice reached a chat (the model's "wakeup set" line, a missed or cancelled one): the chat's strip reads again. The
// chat's own stream hands it over; nothing here polls.
type HintListener = (sessionId: number) => void;
const hintListeners = new Set<HintListener>();
export function publishChatNoticeHint(sessionId: number): void {
  for (const listener of [...hintListeners]) listener(sessionId);
}
export function subscribeChatNoticeHints(listener: HintListener): () => void {
  hintListeners.add(listener);
  return () => { hintListeners.delete(listener); };
}
