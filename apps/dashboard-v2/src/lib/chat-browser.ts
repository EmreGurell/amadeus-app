import type { TranscriptItem } from "@amadeus/chat-core/transcript";
import { oneLine } from "@amadeus/chat-core/plain-text";
import { apiJson } from "@/lib/api";
import { CHAT_GOAL_OLD_GATEWAY_RETRY_MS, endpointMissing } from "@/lib/chat-goal";
import { apiTargetOf } from "@/lib/session-ref";
import { t } from "@amadeus/chat-core/i18n";

// The page a chat's bot has open in its own browser (H9.1c): GET and POST /v1/chat/browser. The person may watch it and
// take it over; what they type goes to the page only and is kept nowhere here.

export interface BrowserDialog { id: number; kind: string; message: string }
export interface ChatBrowser {
  sessionId: string; open: boolean; control: boolean; turn: string; busy: boolean; url: string; title: string;
  width: number; height: number; dialog: BrowserDialog | null; image: string | null;
  /** The site logins are remembered by ("" on a gateway that remembers none); saved: for this chat's bot; signedIn: in this page. */
  site: string; saved: boolean; signedIn: boolean;
  /** What is shown is a window the page opened (signing in with another account); turn names it too. */
  window: boolean;
  /** Names what this answer showed, for the next question; "": the gateway takes single pictures only. */
  mark: string;
}
export type BrowserInput =
  | { type: "click"; x: number; y: number; clicks?: number }
  | { type: "scroll"; x: number; y: number; dy: number }
  | { type: "text"; text: string }
  | { type: "key"; key: string; shift?: boolean }
  | { type: "open"; url: string }
  | { type: "back" } | { type: "reload" } | { type: "close" }
  | { type: "dialog"; accept: boolean; box: number; text?: string };
export type BrowserAction = "take" | "release" | "close" | "remember";

const isRecord = (value: unknown): value is Record<string, unknown> => typeof value === "object" && value !== null && !Array.isArray(value);
const text = (value: unknown): string => typeof value === "string" ? value : "";

export function parseChatBrowser(raw: unknown): ChatBrowser | null {
  if (!isRecord(raw) || typeof raw.open !== "boolean") return null;
  const size = (value: unknown, otherwise: number) => typeof value === "number" && value > 0 ? value : otherwise;
  const image = text(raw.image);
  return {
    sessionId: text(raw.session_id), open: raw.open, control: raw.control === true, turn: text(raw.turn), busy: raw.busy === true,
    url: text(raw.url), title: text(raw.title), width: size(raw.width, 1280), height: size(raw.height, 800),
    dialog: isRecord(raw.dialog) ? { id: typeof raw.dialog.id === "number" ? raw.dialog.id : 0, kind: text(raw.dialog.kind), message: text(raw.dialog.message) } : null,
    site: oneLine(text(raw.site), 260), saved: raw.saved === true, signedIn: raw.signed_in === true, window: raw.window === true,
    image: /^[A-Za-z0-9+/]+=*$/.test(image) ? image : null, mark: text(raw.mark),
  };
}

const BROWSER_TOOL = /^(?:mcp__amadeus__)?browser(?:act)?$/i;
// How many browser calls the chat has: one more means the page may have changed.
export const browserCalls = (items: readonly TranscriptItem[]): number =>
  items.reduce((n, item) => item.kind === "tool" && item.tool && BROWSER_TOOL.test(item.tool) ? n + 1 : n, 0);

// The last turn whose answer used the browser: the picture stands under it; -1 when none did.
export const browserTurn = (turns: readonly { items: readonly TranscriptItem[] }[]): number =>
  turns.reduce((last, turn, index) => browserCalls(turn.items) > 0 ? index : last, -1);

// The site's host, or the title when there is no address; the page's words are untrusted: one plain line.
export function browserSiteLine(page: Pick<ChatBrowser, "url" | "title">): string {
  let host = "";
  try { host = new URL(page.url).host; } catch { /* no address yet */ }
  return oneLine([host, page.title].filter(Boolean).join(" · "), 160) || t("boş sayfa");
}

// What was typed into the address box, with https:// when no scheme was given; null when it is no web address.
export function typedAddress(raw: string): string | null {
  const value = raw.trim();
  if (!value || /\s/.test(value)) return null;
  const url = /^https?:\/\//i.test(value) ? value : `https://${value}`;
  try { return new URL(url).host ? url : null; } catch { return null; }
}

export const BROWSER_MAX_INPUTS = 50;
const MAX_TEXT = 2000;
// Adds what the person did to what is waiting to be sent: typed letters join into one text, wheel steps into one scroll.
export function queueInput(queue: readonly BrowserInput[], next: BrowserInput): BrowserInput[] {
  if (next.type === "text" && next.text.length > MAX_TEXT) {
    const parts = Array.from(next.text);
    const out = [...queue];
    for (let i = 0; i < parts.length; i += MAX_TEXT) out.push({ type: "text", text: parts.slice(i, i + MAX_TEXT).join("") });
    return out;
  }
  const last = queue.at(-1);
  if (last?.type === "text" && next.type === "text" && last.text.length + next.text.length <= MAX_TEXT) {
    return [...queue.slice(0, -1), { type: "text", text: last.text + next.text }];
  }
  if (last?.type === "scroll" && next.type === "scroll") {
    const dy = Math.max(-3000, Math.min(3000, last.dy + next.dy));
    return [...queue.slice(0, -1), { ...next, dy }];
  }
  return [...queue, next];
}

const describes = (page: ChatBrowser): string => JSON.stringify({ ...page, image: null, mark: "" });

// The pictures of one page, apart from the chat's state: they come up to forty times a second, and only what draws them
// may be drawn anew.
export class BrowserPictures {
  image: string | null = null;
  /** Of the last answer, while its picture is still here. */
  mark = "";
  private page: ChatBrowser | null = null;
  private listeners = new Set<() => void>();
  subscribe = (listener: () => void) => { this.listeners.add(listener); return () => { this.listeners.delete(listener); }; };
  has = () => this.image !== null;
  // Takes an answer's picture. Without one the last stays while it still shows what is in front: never a window that is gone.
  take(page: ChatBrowser | null): void {
    const before = this.page;
    const stays = before?.turn === page?.turn || (!before?.window && !page?.window);
    const image = page?.open ? page.image ?? (stays ? this.image : null) : null;
    this.page = page;
    this.mark = image === null ? "" : page?.mark || this.mark;
    if (image === this.image) return;
    this.image = image;
    for (const listener of this.listeners) listener();
  }
}

export const samePage = (a: ChatBrowser | null, b: ChatBrowser | null): boolean =>
  a === b || (a !== null && b !== null && describes(a) === describes(b));

const oldGateways = new Map<string, number>();
const gatewayKey = (env?: string): string => apiTargetOf(env) ?? "";
export function resetBrowserEndpointMemory(): void { oldGateways.clear(); }

// null: the gateway has no browser to watch (an older one, or -browser off). Other failures throw.
// after (a mark, or "" for the first): answered once there is something new, within a few seconds.
export async function readChatBrowser(ids: { sessionId?: string | null; cliSessionId?: string | null }, frame: boolean,
  env?: string, after: string | null = null): Promise<ChatBrowser | null> {
  const key = gatewayKey(env);
  const markedAt = oldGateways.get(key);
  if (markedAt !== undefined && Date.now() - markedAt < CHAT_GOAL_OLD_GATEWAY_RETRY_MS) return null;
  const query = ids.sessionId ? `session_id=${encodeURIComponent(ids.sessionId)}`
    : `cli_session_id=${encodeURIComponent(ids.cliSessionId ?? "")}`;
  try {
    return parseChatBrowser(await apiJson<unknown>("gateway", "GET", `/v1/chat/browser?${query}${frame ? "&frame=1" : ""}${frame && after !== null ? `&after=${encodeURIComponent(after)}` : ""}`,
      undefined, 15_000, undefined, apiTargetOf(env)));
  } catch (error) {
    if (endpointMissing(error)) { oldGateways.set(key, Date.now()); return null; }
    throw error;
  }
}

// Longer than the gateway waits for the bot's step to end.
const STEP_TIMEOUT_MS = 60_000;
export async function postChatBrowser(sessionId: string, action: BrowserAction | "input" | "size",
  input: { turn: string; inputs: readonly BrowserInput[] } | { height: number } | null,
  env?: string): Promise<ChatBrowser> {
  const state = parseChatBrowser(await apiJson<unknown>("gateway", "POST", "/v1/chat/browser",
    { session_id: sessionId, action, ...input }, STEP_TIMEOUT_MS, undefined, apiTargetOf(env)));
  if (!state) throw new Error(t("Tarayıcı yanıtı okunamadı"));
  return state;
}

export function browserErrorText(error: unknown): string {
  const body = (error as { body?: unknown } | null)?.body;
  if (typeof body === "string") {
    try {
      const reason = (JSON.parse(body) as { error?: unknown } | null)?.error;
      if (typeof reason === "string" && reason.trim()) return oneLine(reason, 200);
    } catch { /* not the gateway's JSON */ }
  }
  return t("Tarayıcıya ulaşılamadı.");
}
