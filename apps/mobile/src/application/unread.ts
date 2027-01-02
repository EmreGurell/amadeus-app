// Chats with something the person has not seen on this phone: a message that landed after they last had the chat open.
// Chats from before the phone first looked count as read.
import type { KeyValueStore } from '../domain/repositories.ts';

const KEY = 'amadeus.seen';
const KEPT = 500;
// The phone's and the other side's clocks may differ a little.
const SLACK_MS = 2_000;

// `marked`: set back to unread by hand, until the chat is opened again.
interface Seen { since: number; at: Record<string, number>; marked?: string[] }
interface Chat { id: number; createdAt: string; lastActivityAt?: string | null }

const activity = (chat: Omit<Chat, 'id'>): number => Date.parse(chat.lastActivityAt ?? chat.createdAt) || 0;

function parse(raw: string | null): Seen | null {
  try {
    const value = JSON.parse(raw ?? '') as Partial<Seen>;
    if (typeof value.since !== 'number' || typeof value.at !== 'object' || value.at === null) return null;
    return { since: value.since, at: Object.fromEntries(Object.entries(value.at).filter(([, at]) => typeof at === 'number')),
      ...(Array.isArray(value.marked) ? { marked: value.marked.filter((id) => typeof id === 'string') } : {}) };
  } catch { return null; }
}

export function createUnread(storage: KeyValueStore, now: () => number = Date.now) {
  // Null until read: nothing is marked before that.
  let seen: Seen | null = null;
  const early = new Map<string, number>();
  const listeners = new Set<() => void>();
  const store = (next: Seen) => {
    seen = next;
    void storage.set(KEY, JSON.stringify(next)).catch(() => {});
    listeners.forEach((listener) => listener());
  };
  const loaded = storage.get(KEY).catch(() => null).then((raw) => {
    const from = parse(raw) ?? { since: now(), at: {} };
    store({ since: from.since, at: { ...from.at, ...Object.fromEntries(early) }, marked: (from.marked ?? []).filter((id) => !early.has(id)) });
  });
  return {
    loaded,
    getSnapshot: () => seen,
    subscribe(listener: () => void) { listeners.add(listener); return () => { listeners.delete(listener); }; },
    isUnread: (chat: Chat): boolean => seen !== null && (Boolean(seen.marked?.includes(String(chat.id))) || activity(chat) > Math.max(seen.since, seen.at[chat.id] ?? 0) + SLACK_MS),
    /** As if nobody had looked at these. */
    markUnread(ids: readonly number[]): void {
      if (seen) store({ ...seen, marked: [...new Set([...(seen.marked ?? []), ...ids.map(String)])].slice(-KEPT) });
    },
    /** The chat is on screen; `chat` says what it held when it was read, should the phone's clock be behind. */
    markSeen(id: number, chat?: Omit<Chat, 'id'>): void {
      const at = Math.max(now(), chat ? activity(chat) : 0);
      if (!seen) { early.set(String(id), at); return; }
      const entries = Object.entries<number>({ ...seen.at, [id]: at });
      // The oldest marks go first; what they covered is read from then on.
      const kept = entries.sort(([, left], [, right]) => right - left);
      const dropped = kept.splice(KEPT);
      store({ since: Math.max(seen.since, ...dropped.map(([, when]) => when)), at: Object.fromEntries(kept), marked: (seen.marked ?? []).filter((entry) => entry !== String(id)) });
    },
  };
}
