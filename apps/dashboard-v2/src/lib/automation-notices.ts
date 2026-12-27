import type { ChatSession } from "@/lib/api";
import { fromWire, type TranscriptItem, type WireItem } from "@/lib/transcript";

// A running automation's notices (H7.3e-3): the backend writes them, and later the accepted result, to the run's result
// chat. No turn of this app is involved, so what is new is learned from the backend's change events.

const RESULT_CHAT = /^routine-result:([1-9]\d*)$/;

// The run a result chat belongs to; null for any other chat.
export function automationRunId(cliSessionId: string | null | undefined): number | null {
  const match = RESULT_CHAT.exec(cliSessionId ?? "");
  return match ? Number(match[1]) : null;
}

// A change event of a chat: the event does not say what changed. `at` is when, by the backend's clock.
// `delivered`: the event says an automation result was written to the chat.
export interface ChatTouch { kind: "created" | "updated"; at?: string; delivered?: boolean }

const MAX_TOUCHED = 200;
// How much older than the change event its notice may be: the gateway stamps the notice, and may send it twice.
const NOTICE_AGE_MS = 10 * 60_000;

const time = (at: string | undefined): number => Date.parse(at ?? "");

// Tells a new notice from everything else that changes a chat. Fed with the change events and with every chat list; a
// result chat is read when an event names it, never because it is in the list, so what was there before is history.
export function automationNoticeWatch({ read, onRead, onNews, isOpen = () => false }: {
  read: (sessionId: number) => Promise<WireItem[]>;
  // The chat's rows, for a view that has it open.
  onRead: (sessionId: number, items: WireItem[]) => void;
  onNews: (chat: ChatSession, noticeIds: string[]) => void;
  // Whether a view has this chat open. An ordinary chat is read on its change events only then: what is written to it
  // without a turn here (H7.2d results, other devices) reaches the open view through this read and nowhere else.
  isOpen?: (sessionId: number) => boolean;
}) {
  let chats: readonly ChatSession[] = [];
  const touched = new Map<number, ChatTouch>();
  const known = new Map<number, Set<string>>();
  let scheduled = false;

  const put = (sessionId: number, touch: ChatTouch) => {
    const earlier = touched.get(sessionId);
    touched.set(sessionId, earlier ? { kind: earlier.kind === "created" ? "created" : touch.kind,
      at: time(earlier.at) <= time(touch.at) ? earlier.at : touch.at,
      ...(earlier.delivered || touch.delivered ? { delivered: true } : {}) } : touch);
    if (touched.size > MAX_TOUCHED) touched.delete(touched.keys().next().value!);
  };
  const take = (chat: ChatSession, touch: ChatTouch, items: WireItem[]) => {
    const notices = fromWire(items).filter((item) => item.kind === "user_notice" && item.source && item.noticeId);
    const before = known.get(chat.id);
    // The first read of a chat that was there before: only what its event can be about is new.
    const isNew = (id: string, at?: string) => before ? !before.has(id)
      : touch.kind === "created" || time(at) >= time(touch.at) - NOTICE_AGE_MS;
    const news = notices.filter((item) => isNew(item.noticeId!, item.at)).map((item) => item.noticeId!);
    known.set(chat.id, new Set([...before ?? [], ...notices.map((item) => item.noticeId!)]));
    onRead(chat.id, items);
    if (news.length > 0) onNews(chat, news);
  };
  const check = () => {
    for (const [sessionId, touch] of [...touched]) {
      const chat = chats.find((row) => row.id === sessionId);
      // Not listed yet: a new chat, its event comes before the refreshed list.
      if (!chat) continue;
      touched.delete(sessionId);
      if (automationRunId(chat.cli_session_id) === null) {
        // Any change of an open chat is read: another device's message or an outside room update has no turn here.
        if (isOpen(sessionId)) void read(sessionId).then((items) => onRead(sessionId, items), () => undefined);
        continue;
      }
      void read(sessionId).then((items) => take(chat, touch, items), () => {
        console.warn("Otomasyon sohbeti okunamadı; liste yenilenince yeniden denenecek.");
        put(sessionId, touch);
      });
    }
  };
  return {
    // The check waits a microtask so an `updated` + `delivered` pair of one write is read once, not twice.
    touch(sessionId: number, touch: ChatTouch): void {
      put(sessionId, touch);
      if (!scheduled) { scheduled = true; queueMicrotask(() => { scheduled = false; check(); }); }
    },
    list(sessions: readonly ChatSession[]): void { chats = sessions; check(); },
  };
}

type ResultChatListener = (sessionId: number, items: WireItem[]) => void;
const listeners = new Set<ResultChatListener>();

// What the watch read, for the view that has the chat open: no turn runs there, so nothing else refreshes it.
export function publishResultChat(sessionId: number, items: WireItem[]): void {
  for (const listener of [...listeners]) listener(sessionId, items);
}
export function onResultChat(listener: ResultChatListener): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

// The chats a view has open, counted, so the watch reads an ordinary chat only while it is on screen.
const openChats = new Map<number, number>();
export function watchOpenChat(sessionId: number): () => void {
  openChats.set(sessionId, (openChats.get(sessionId) ?? 0) + 1);
  return () => {
    const left = (openChats.get(sessionId) ?? 1) - 1;
    if (left > 0) openChats.set(sessionId, left);
    else openChats.delete(sessionId);
  };
}
export const isChatOpen = (sessionId: number): boolean => openChats.has(sessionId);

// The automation results in a chat's rows that the shown transcript does not have yet (matched by their stable id).
export function freshAutomationResults(rows: WireItem[], shown: readonly TranscriptItem[]): TranscriptItem[] {
  const known = new Set(shown.map((item) => item.id));
  return fromWire(rows).filter((item) => item.kind === "text" && item.source?.kind === "automation" && !known.has(item.id));
}
