import { apiJson } from "@/lib/api";
import { apiTargetOf, bodylessTargetTail, targetTail } from "@/lib/session-ref";
import type { StreamEvent } from "@/lib/transcript";
import { t } from "@amadeus/chat-core/i18n";

// A chat's goal (H7.1a/b): the gateway keeps it (GET/POST /v1/chat/goal, POST /v1/chat/goal/budget) and reports each
// change as a `goal` stream event. This file reads both into one state, says how the goal card shows it, and calls
// the endpoints. A gateway from before H7.1a has no route (the router's 404/405) or answers without the goal field: the
// chat then has no goal card, and nothing is shown as an error. Only the missing route is remembered.

export type ChatGoalStatus = "active" | "paused" | "blocked" | "budget_limited" | "usage_limited" | "complete" | "cleared";

export interface ChatGoal {
  id: string;
  objective: string;
  successCriteria: string[];
  // A ChatGoalStatus; another value (a newer gateway) is shown as it is.
  status: string;
  turnsUsed: number;
  maxTurns: number;
  tokensUsed: number;
  // null: the goal has no token budget.
  tokenBudget: number | null;
  lastNote: string;
  lastEvidence: string[];
  closedReason: string;
  elapsedSeconds: number;
}

export interface ChatGoalLimits {
  defaultMaxTurns: number | null;
  maxTurnsCeiling: number | null;
  // null: no ceiling on a goal's token budget.
  tokenBudgetCeiling: number | null;
}

export interface ChatGoalState {
  // The gateway session the answer is for (the one to post to and the one goal events name).
  sessionId: string;
  goal: ChatGoal | null;
  limits: ChatGoalLimits | null;
  // The gateway carries the goal on by itself (a goal turn running, or starting when the chat is next idle).
  continuing: boolean;
  // The last goal turn the gateway started for the chat ("" for none).
  continueTurnId: string;
}

const FINISHED = new Set(["complete", "cleared"]);
export const isGoalFinished = (status: string): boolean => FINISHED.has(status);

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value);
const count = (value: unknown): number => typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : 0;
const countOrNull = (value: unknown): number | null =>
  typeof value === "number" && Number.isFinite(value) && value > 0 ? value : null;
const text = (value: unknown): string => typeof value === "string" ? value : "";
const texts = (value: unknown): string[] => Array.isArray(value)
  ? value.filter((entry): entry is string => typeof entry === "string" && entry.trim() !== "") : [];

// A GoalView as the gateway sends it; null for null, a cleared goal, or one without its id, objective, status or turns.
export function parseGoal(raw: unknown): ChatGoal | null {
  if (!isRecord(raw)) return null;
  const { id, objective, status, max_turns: maxTurns } = raw;
  if (typeof id !== "string" || !id || typeof objective !== "string" || typeof status !== "string" || !status
    || typeof maxTurns !== "number" || status === "cleared") return null;
  return {
    id, objective, successCriteria: texts(raw.success_criteria), status,
    turnsUsed: count(raw.turns_used), maxTurns, tokensUsed: count(raw.tokens_used), tokenBudget: countOrNull(raw.token_budget),
    lastNote: text(raw.last_note), lastEvidence: texts(raw.last_evidence), closedReason: text(raw.closed_reason),
    elapsedSeconds: count(raw.elapsed_seconds),
  };
}

// The endpoints' answer; null when it is not one (no goal field: a gateway that does not know goals).
export function parseChatGoalResponse(raw: unknown): ChatGoalState | null {
  if (!isRecord(raw) || !("goal" in raw)) return null;
  const limits = isRecord(raw.limits) ? {
    defaultMaxTurns: countOrNull(raw.limits.default_max_turns),
    maxTurnsCeiling: countOrNull(raw.limits.max_turns_ceiling),
    tokenBudgetCeiling: countOrNull(raw.limits.token_budget_ceiling),
  } : null;
  return { sessionId: text(raw.session_id), goal: parseGoal(raw.goal), limits, continuing: raw.continuing === true,
    continueTurnId: text(raw.continue_turn_id) };
}

// A goal event on the state: the event's goal is what counts, whatever its goal_change says (a value this client does
// not know included). An event without a goal field changes nothing but a clear; one whose goal cannot be read
// changes nothing. continuing is the gateway's to say (GET): it is kept while the goal stays active.
export function applyGoalEvent(state: ChatGoalState, event: StreamEvent): ChatGoalState {
  if (event.type !== "goal") return state;
  let goal: ChatGoal | null;
  if ("goal" in event && event.goal !== undefined) {
    goal = parseGoal(event.goal);
    if (!goal && event.goal !== null && event.goal_change !== "cleared") return state;
  } else if (event.goal_change === "cleared") {
    goal = null;
  } else {
    return state;
  }
  return { ...state, goal, continuing: state.continuing && goal?.status === "active" };
}

export type GoalBadgeTone = "running" | "waiting" | "warning" | "error" | "done";

export function goalBadge(goal: ChatGoal, continuing: boolean): { label: string; tone: GoalBadgeTone } {
  switch (goal.status) {
    case "active": return continuing ? { label: t("Sürüyor"), tone: "running" } : { label: t("Bekliyor"), tone: "waiting" };
    case "paused": return { label: t("Duraklatıldı"), tone: "waiting" };
    case "blocked": return { label: t("Engellendi"), tone: "error" };
    case "budget_limited": return { label: t("Bütçe doldu"), tone: "warning" };
    case "usage_limited": return { label: t("Kullanım limiti"), tone: "warning" };
    case "complete": return { label: t("Tamamlandı"), tone: "done" };
    default: return { label: goal.status, tone: "waiting" };
  }
}

export interface GoalActions { pause: boolean; resume: boolean; clear: boolean; raise: boolean; dismiss: boolean }

// What the person can do with the goal, as the gateway lets them (room.GoalTransitionAllowed for the person, and
// handleChatGoal / handleChatGoalBudget):
// - pause: an active or blocked goal (a paused one is paused already, a limited one is not paused by the person);
// - resume: a paused, blocked or usage-limited one (a budget-limited one needs a bigger budget first: the endpoint
//   answers 409, and a raise makes it active by itself; an active one is going on);
// - clear: any unfinished goal;
// - raise (budget): any unfinished goal (SetGoalBudget refuses only a finished one).
// A finished goal's card can be closed. A status this client does not know offers clear only.
const PERSON_PAUSES = new Set(["active", "blocked"]);
const PERSON_RESUMES = new Set(["paused", "blocked", "usage_limited"]);
const BUDGET_CHANGES = new Set(["active", "paused", "blocked", "budget_limited", "usage_limited"]);

export function goalActions(goal: ChatGoal): GoalActions {
  const s = goal.status;
  const finished = isGoalFinished(s);
  return {
    pause: PERSON_PAUSES.has(s),
    resume: PERSON_RESUMES.has(s),
    clear: !finished,
    raise: BUDGET_CHANGES.has(s),
    dismiss: finished,
  };
}

const oneDecimal = (value: number): string => {
  const rounded = Math.round(value * 10) / 10;
  return (Number.isInteger(rounded) ? String(rounded) : rounded.toFixed(1)).replace(".", ",");
};

// "999", "12,4 bin", "1,3 milyon".
export function formatGoalTokens(value: number): string {
  if (value < 1000) return String(Math.round(value));
  if (value < 999_950) return `${oneDecimal(value / 1000)} bin`;
  return `${oneDecimal(value / 1_000_000)} milyon`;
}

export function goalBudgetText(goal: ChatGoal): { turns: string; tokens: string } {
  return {
    turns: t("Tur {turnsUsed}/{maxTurns}", { turnsUsed: goal.turnsUsed, maxTurns: goal.maxTurns }),
    tokens: goal.tokenBudget === null ? t("{tokensUsed} token", { tokensUsed: formatGoalTokens(goal.tokensUsed) })
      : `${formatGoalTokens(goal.tokensUsed)} / ${formatGoalTokens(goal.tokenBudget)} token`,
  };
}

// How full the budget is: the fuller of turns and tokens (the one that stops the goal first), 0..1.
export function goalProgress(goal: ChatGoal): number {
  const turns = goal.maxTurns > 0 ? goal.turnsUsed / goal.maxTurns : 0;
  const tokens = goal.tokenBudget ? goal.tokensUsed / goal.tokenBudget : 0;
  return Math.min(1, Math.max(0, turns, tokens));
}

// --- the endpoints -----------------------------------------------------------------------------------------------

// The route is not there: the router's own 404/405 (a plain-text body). The gateway never answers GET /v1/chat/goal with
// a 404 of its own (a chat without a goal is a 200 with goal: null; its 404 "no goal" is a POST's, and a JSON
// {"error": ...}), so a gateway-written error, a 503 or a failed connection is no sign of an older gateway.
export function endpointMissing(error: unknown): boolean {
  const status = (error as { status?: unknown } | null)?.status;
  if (status !== 404 && status !== 405) return false;
  const body = (error as { body?: unknown } | null)?.body;
  if (typeof body !== "string") return true;
  try {
    const parsed: unknown = JSON.parse(body);
    return !(isRecord(parsed) && typeof parsed.error === "string");
  } catch {
    return true;
  }
}

// Gateways (by target; "" = this Mac) whose router has no goal route, with when that was seen. For five minutes they are
// not asked again (the chat shows no goal card); then once more, so a passing 404 does not hide goals for the app
// session. The mark is per target: this side of the app does not know the address a target resolves to, so a target
// that is pointed at another gateway is asked again when the mark runs out (or the app restarts).
export const CHAT_GOAL_OLD_GATEWAY_RETRY_MS = 5 * 60_000;
const oldGateways = new Map<string, number>();
const gatewayKey = (env?: string): string => apiTargetOf(env) ?? "";
let clock: () => number = () => Date.now();
const isOldGateway = (key: string): boolean => {
  const markedAt = oldGateways.get(key);
  return markedAt !== undefined && clock() - markedAt < CHAT_GOAL_OLD_GATEWAY_RETRY_MS;
};

export function resetGoalEndpointMemory(): void { oldGateways.clear(); }
/** For tests: the clock the old-gateway mark is timed by (none = the real one). */
export function setGoalEndpointClock(next?: () => number): void { clock = next ?? (() => Date.now()); }

// null: the gateway does not know goals. Other failures throw.
export async function readChatGoal(ids: { sessionId?: string | null; cliSessionId?: string | null },
  env?: string): Promise<ChatGoalState | null> {
  const key = gatewayKey(env);
  if (isOldGateway(key)) return null;
  const query = ids.sessionId ? `session_id=${encodeURIComponent(ids.sessionId)}`
    : `cli_session_id=${encodeURIComponent(ids.cliSessionId ?? "")}`;
  let raw: unknown;
  try {
    raw = await apiJson<unknown>("gateway", "GET", `/v1/chat/goal?${query}`, ...bodylessTargetTail(env));
  } catch (error) {
    if (endpointMissing(error)) { oldGateways.set(key, clock()); return null; }
    throw error;
  }
  // An answer that is no goal answer (no goal field) shows no card either, but is not remembered: it is not the router
  // saying the route is missing.
  const state = parseChatGoalResponse(raw);
  if (state) oldGateways.delete(key);
  return state;
}

export type ChatGoalAction = "pause" | "resume" | "clear";

function answerOf(raw: unknown): ChatGoalState {
  const state = parseChatGoalResponse(raw);
  if (!state) throw new Error(t("Hedef yanıtı okunamadı"));
  return state;
}

export async function postChatGoalAction(sessionId: string, action: ChatGoalAction, env?: string): Promise<ChatGoalState> {
  return answerOf(await apiJson<unknown>("gateway", "POST", "/v1/chat/goal", { session_id: sessionId, action }, ...targetTail(env)));
}

export interface ChatGoalBudget { maxTurns?: number; tokenBudget?: number }

export async function postChatGoalBudget(sessionId: string, budget: ChatGoalBudget, env?: string): Promise<ChatGoalState> {
  return answerOf(await apiJson<unknown>("gateway", "POST", "/v1/chat/goal/budget", {
    session_id: sessionId,
    ...(budget.maxTurns !== undefined ? { max_turns: budget.maxTurns } : {}),
    ...(budget.tokenBudget !== undefined ? { token_budget: budget.tokenBudget } : {}),
  }, ...targetTail(env)));
}

const MAX_ERROR_LENGTH = 200;

// The card's error line: the gateway's own reason ({"error": ...}: "önce bütçeyi artır", the ceiling of a budget),
// else the status. The reason is the gateway's fixed Turkish text about the goal; it is clipped to one short line.
export function goalErrorText(error: unknown): string {
  const status = (error as { status?: unknown } | null)?.status;
  const body = (error as { body?: unknown } | null)?.body;
  if (typeof body === "string") {
    try {
      const reason = (JSON.parse(body) as { error?: unknown } | null)?.error;
      if (typeof reason === "string" && reason.trim()) {
        const line = reason.trim().replace(/\s+/g, " ");
        return line.length > MAX_ERROR_LENGTH ? `${line.slice(0, MAX_ERROR_LENGTH - 1)}…` : line;
      }
    } catch { /* not the gateway's JSON */ }
  }
  return typeof status === "number" && status > 0 ? t("Hedef güncellenemedi (HTTP {status}).", { status }) : t("Hedef güncellenemedi.");
}

// --- goal events from the streams ------------------------------------------------------------------------------

// The chat's streams (a turn this window sent, one it recovered) hand their goal events here; the goal card of the
// chat they name (event.session_id) takes them.
type GoalEventListener = (event: StreamEvent) => void;
const goalListeners = new Set<GoalEventListener>();

export function publishChatGoalEvent(event: StreamEvent): void {
  if (event.type !== "goal") return;
  for (const listener of [...goalListeners]) listener(event);
}

export function subscribeChatGoalEvents(listener: GoalEventListener): () => void {
  goalListeners.add(listener);
  return () => { goalListeners.delete(listener); };
}

// --- a closed card ---------------------------------------------------------------------------------------------

// A finished goal's card the person closed, per chat (scope) and goal: a new goal shows its card again.
const dismissedKey = (scope: string) => `amadeus.goal-dismissed.${scope}`;
const dismissedMemory = new Map<string, string>();

export function dismissedGoalOf(scope: string): string | null {
  try {
    const stored = localStorage.getItem(dismissedKey(scope));
    if (stored) return stored;
  } catch { /* the memory below */ }
  return dismissedMemory.get(scope) ?? null;
}

export function dismissGoal(scope: string, goalId: string): void {
  dismissedMemory.set(scope, goalId);
  try { localStorage.setItem(dismissedKey(scope), goalId); } catch { /* kept for this run only */ }
}

export function resetGoalDismissMemory(): void { dismissedMemory.clear(); }
