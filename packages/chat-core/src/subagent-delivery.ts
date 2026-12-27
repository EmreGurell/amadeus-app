import { oneLine } from "./plain-text.ts";
import { emptyTranscript, transcriptReducer, type StreamEvent, type TranscriptItem } from "./transcript.ts";
import { t } from "./i18n.ts";

// What a chat's sub-agent handed to the person (H7.3e-1): its notices, files and pages are events of its own session log,
// drawn in its own view as the main chat draws its own. The main chat has only a mark of the last one (last_notice of
// GET /v1/chat/subagents): that there is one and of which kind, never what it says.

const NAME_LIMIT = 60;
const DELIVERY_TYPES = new Set(["user_notice", "user_file", "user_artifact"]);

// A session log event as the transcript item the main chat's stream event of the same name makes, with the sender's name;
// null for any other event, a damaged one, and one that is already among `earlier`.
export function subagentDelivery(event: { type: string; payload: unknown }, id: string, earlier: TranscriptItem[] = []): TranscriptItem | null {
  const { payload } = event;
  if (!DELIVERY_TYPES.has(event.type) || payload === null || typeof payload !== "object") return null;
  const { items } = transcriptReducer({ ...emptyTranscript, items: earlier }, { type: "event", id, event: { ...payload, type: event.type } as StreamEvent });
  if (items.length === earlier.length) return null;
  const source = (payload as { source?: { name?: unknown } | null }).source;
  const sourceName = oneLine(source?.name, NAME_LIMIT);
  return { ...items.at(-1)!, ...(sourceName ? { sourceName } : {}) };
}

export interface SubagentNotice { id: string; at: string; kind: "notice" | "file" | "artifact" }
export interface SubagentNews { agentId: string; notice: SubagentNotice }

// last_notice as the gateway sent it; undefined when it names no delivery this client knows.
export function parseSubagentNotice(raw: unknown): SubagentNotice | undefined {
  if (raw === null || typeof raw !== "object") return undefined;
  const { id, at, kind } = raw as Record<string, unknown>;
  if (typeof id !== "string" || !id || (kind !== "notice" && kind !== "file" && kind !== "artifact")) return undefined;
  return { id, at: typeof at === "string" ? at : "", kind };
}

const DONE: Record<SubagentNotice["kind"], string> = { notice: t("haber verdi"), file: t("dosya gönderdi"), artifact: t("sayfa hazırladı") };

export function subagentNoticeLine(name: string, kind: SubagentNotice["kind"]): string {
  return `${oneLine(name, NAME_LIMIT) || t("Yardımcı bot")} ${DONE[kind]}`;
}

export function newestFirst(news: readonly SubagentNews[]): SubagentNews[] {
  const time = ({ notice }: SubagentNews) => Date.parse(notice.at) || 0;
  return [...news].sort((left, right) => time(right) - time(left));
}

// Tells a notice that came while the chat was being watched (a notification) from what was there before (history). Fed
// with every list read of the chat, in order.
export function subagentNoticeWatch() {
  let before: { room: string | null; ids: Set<string> } | null = null;
  let first = true;
  return {
    // What is read next is another chat's list, or the same chat's under another session id; the room tells which.
    restart(): void { first = true; },
    // The notices that were not in the list before this one.
    take(room: string | null, news: readonly SubagentNews[]): SubagentNews[] {
      const known = first && (room === null || before?.room !== room) ? null : before;
      before = { room, ids: new Set(news.map(({ notice }) => notice.id)) };
      first = false;
      return known ? news.filter(({ notice }) => !known.ids.has(notice.id)) : [];
    },
  };
}

const SEEN_LIMIT = 500;

// The notices the person has opened, by id and nothing else: the main chat's mark of one goes away once its sub-agent's
// view was opened. Bounded, the oldest out first. `save` keeps the list wherever the client keeps such things.
export function seenSubagentNotices(save: (ids: readonly string[]) => void) {
  let ids: readonly string[] = [];
  const listeners = new Set<() => void>();
  const put = (next: readonly string[]): boolean => {
    const merged = [...new Set([...ids, ...next])].slice(-SEEN_LIMIT);
    if (merged.length === ids.length && merged.every((id, index) => id === ids[index])) return false;
    ids = merged;
    listeners.forEach((listener) => listener());
    return true;
  };
  return {
    // The same array until it changes.
    ids: (): readonly string[] => ids,
    add(id: string): void { if (put([id])) save(ids); },
    // What was saved earlier, as it was read: anything that is not a list of ids counts as none.
    load(stored: string | null): void {
      try {
        const parsed: unknown = JSON.parse(stored ?? "[]");
        if (Array.isArray(parsed)) put(parsed.filter((id): id is string => typeof id === "string"));
      } catch {
        // Unreadable: the marks show again, nothing is lost.
      }
    },
    subscribe(listener: () => void): () => void {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
}
