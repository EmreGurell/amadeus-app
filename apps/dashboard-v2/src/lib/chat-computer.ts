import type { TranscriptItem } from "@amadeus/chat-core/transcript";
import { oneLine } from "@amadeus/chat-core/plain-text";
import { apiJson } from "@/lib/api";
import { CHAT_GOAL_OLD_GATEWAY_RETRY_MS, endpointMissing } from "@/lib/chat-goal";
import { apiTargetOf } from "@/lib/session-ref";
import { t } from "@amadeus/chat-core/i18n";

// What a chat's bot does in the apps of this Mac (H9.1h): GET and POST /v1/chat/computer. The app is on the person's own
// screen, so it is told in words here; the window's title and an element's name are the app's: plain text on one line.

export interface ChatComputer {
  sessionId: string; open: boolean; control: boolean; busy: boolean; waiting: boolean; app: string; window: string;
  doing: string; done: boolean; name: string;
}
export type ComputerAction = "take" | "release" | "end" | "show";

export function parseChatComputer(raw: unknown): ChatComputer | null {
  if (typeof raw !== "object" || raw === null || typeof (raw as { open?: unknown }).open !== "boolean") return null;
  const from = raw as Record<string, unknown>;
  const text = (key: string, max: number) => typeof from[key] === "string" ? oneLine(from[key] as string, max) : "";
  return { sessionId: text("session_id", 200), open: from.open === true, control: from.control === true, busy: from.busy === true,
    waiting: from.waiting === true, app: text("app", 80), window: text("window", 120), doing: text("doing", 20), done: from.done === true,
    name: text("name", 80) };
}

const COMPUTER_TOOL = /^(?:mcp__amadeus__)?computer(?:act)?$/i;
export const computerCalls = (items: readonly TranscriptItem[]): number =>
  items.reduce((n, item) => item.kind === "tool" && item.tool && COMPUTER_TOOL.test(item.tool) ? n + 1 : n, 0);
// The last turn whose answer used an app; -1 when none did.
export const computerTurn = (turns: readonly { items: readonly TranscriptItem[] }[]): number =>
  turns.reduce((last, turn, index) => computerCalls(turn.items) > 0 ? index : last, -1);

const STEPS = new Map<string, readonly [now: string, done: string]>([
  ["open", [t("Uygulamayı açıyor"), t("Uygulamayı açtı")]], ["read", [t("Pencereyi okuyor"), t("Pencereyi okudu")]],
  ["picture", [t("Pencerenin görüntüsünü alıyor"), t("Pencerenin görüntüsünü aldı")]], ["press", [t("Basıyor"), t("Bastı")]],
  ["fill", [t("Yazıyor"), t("Yazdı")]], ["key", [t("Tuşa basıyor"), t("Tuşa bastı")]], ["scroll", [t("Kaydırıyor"), t("Kaydırdı")]],
  ["point", [t("Bir noktaya basıyor"), t("Bir noktaya bastı")]], ["menu", [t("Menüden seçiyor"), t("Menüden seçti")]],
]);
export function computerStepText(live: ChatComputer): string {
  if (live.control) return live.busy ? t("Durduruluyor, son adım bitiyor…") : t("Bot durdu, uygulama sende");
  if (live.waiting) return t("Sen kullanıyorsun, bot bekliyor");
  const step = STEPS.get(live.doing);
  if (!step) return live.busy ? t("Çalışıyor") : "";
  if (!live.busy && !live.done) return t("Son adım tamamlanmadı");
  return `${step[live.busy && !live.done ? 0 : 1]}${live.name ? `: ${live.name}` : ""}`;
}

const oldGateways = new Map<string, number>();
export function resetComputerEndpointMemory(): void { oldGateways.clear(); }

// null: the gateway has no such thing (an older one, or no Mac). Other failures throw.
export async function readChatComputer(ids: { sessionId?: string | null; cliSessionId?: string | null }, env?: string): Promise<ChatComputer | null> {
  const key = apiTargetOf(env) ?? "";
  const markedAt = oldGateways.get(key);
  if (markedAt !== undefined && Date.now() - markedAt < CHAT_GOAL_OLD_GATEWAY_RETRY_MS) return null;
  const query = ids.sessionId ? `session_id=${encodeURIComponent(ids.sessionId)}` : `cli_session_id=${encodeURIComponent(ids.cliSessionId ?? "")}`;
  try {
    return parseChatComputer(await apiJson<unknown>("gateway", "GET", `/v1/chat/computer?${query}`, undefined, 15_000, undefined, apiTargetOf(env)));
  } catch (error) {
    if (endpointMissing(error)) { oldGateways.set(key, Date.now()); return null; }
    throw error;
  }
}

// Longer than the gateway waits for the step under way.
const STEP_TIMEOUT_MS = 40_000;
export async function postChatComputer(sessionId: string, action: ComputerAction, env?: string): Promise<ChatComputer> {
  const live = parseChatComputer(await apiJson<unknown>("gateway", "POST", "/v1/chat/computer", { session_id: sessionId, action },
    STEP_TIMEOUT_MS, undefined, apiTargetOf(env)));
  if (!live) throw new Error(t("Yanıt okunamadı"));
  return live;
}

export function computerErrorText(error: unknown): string {
  const body = (error as { body?: unknown } | null)?.body;
  if (typeof body === "string") {
    try {
      const reason = (JSON.parse(body) as { error?: unknown } | null)?.error;
      if (typeof reason === "string" && reason.trim()) return oneLine(reason, 200);
    } catch { /* not the gateway's JSON */ }
  }
  return t("Yapılamadı: Amadeus'a ulaşılamadı.");
}
