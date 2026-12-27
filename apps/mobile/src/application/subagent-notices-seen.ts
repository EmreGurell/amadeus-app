import { seenSubagentNotices } from '@amadeus/chat-core';
import type { KeyValueStore } from '../domain/repositories.ts';

// Which of the sub-agents' notices the person has opened (H7.3e-1, desktop lib/subagent-notices.ts): ids only, kept over
// a restart. The store answers later: until then the marks of opened ones may show for a moment.
const STORAGE_KEY = 'amadeus.subagent-notices-seen';
let storage: KeyValueStore | null = null;

const seen = seenSubagentNotices((ids) => {
  void storage?.set(STORAGE_KEY, JSON.stringify(ids)).catch(() => console.warn('Görülen alt ajan haberleri kaydedilemedi.'));
});

// Connects the store the list is kept in (container.ts) and reads what it holds.
export async function bindSubagentNoticeStorage(store: KeyValueStore): Promise<void> {
  storage = store;
  try {
    seen.load(await store.get(STORAGE_KEY));
  } catch {
    console.warn('Görülen alt ajan haberleri okunamadı.');
  }
}

export const markSubagentNoticeSeen = (id: string): void => seen.add(id);
export const seenSubagentNoticeIds = seen.ids;
export const subscribeSeenSubagentNotices = seen.subscribe;
