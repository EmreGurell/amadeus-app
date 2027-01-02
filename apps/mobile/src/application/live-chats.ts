import type { ChatPersister } from './chat-persister.ts';
import type { ChatSession } from './chat-session.ts';

/** A conversation that outlives its screen: what it asks the screen for is read from `host`, the last one that showed it. */
export interface LiveChat<Host> {
  session: ChatSession;
  persister: ChatPersister;
  host: Host;
  // Screens showing it now.
  watching: number;
  // Saves under way.
  saving: number;
  // When its last save ended.
  savedAt: number;
}

// A screen that was loading the stored chat while the last turn ended has an older copy than this one.
const HANDOVER_MS = 30_000;

/** The chats at work in this app, by their id in it: opening one again shows the running conversation, not a copy. */
export function createLiveChats<Host>(now: () => number = Date.now) {
  const chats = new Map<number, LiveChat<Host>>();
  const atWork = (chat: LiveChat<Host>) => { const state = chat.session.getState(); return state.streaming || chat.saving > 0 || state.persistError !== null; };
  return {
    keep(id: number, chat: LiveChat<Host>): void {
      for (const [other, entry] of chats) if (!atWork(entry) && now() - entry.savedAt > HANDOVER_MS) chats.delete(other);
      chats.set(id, chat);
    },
    find(id: number): LiveChat<Host> | null {
      const chat = chats.get(id);
      return chat && (atWork(chat) || now() - chat.savedAt <= HANDOVER_MS) ? chat : null;
    },
    forget(id: number): void { chats.delete(id); },
  };
}
