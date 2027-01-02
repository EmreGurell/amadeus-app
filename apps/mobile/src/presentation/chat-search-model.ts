import type { ChatSearchHit, ChatSessionSummary } from '../domain/entities.ts';

/** Chats whose title has the words come first and at once (they are on the phone); then what the other side found in
 *  titles and messages, each chat once. */
export function mergeHits(chats: readonly ChatSessionSummary[], query: string, found: readonly ChatSearchHit[]): ChatSearchHit[] {
  const needle = query.trim().toLocaleLowerCase('tr-TR');
  if (needle === '') return [];
  const byTitle = chats.filter((chat) => chat.title.toLocaleLowerCase('tr-TR').includes(needle)).map((chat): ChatSearchHit => ({
    id: chat.id, title: chat.title, brand: chat.brand ?? '', createdAt: chat.createdAt, match: { kind: 'title', role: null, snippet: chat.title, matchStart: 0, matchLength: 0 },
  }));
  const known = new Set(byTitle.map((hit) => hit.id));
  return [...byTitle, ...found.filter((hit) => !known.has(hit.id) && known.add(hit.id))];
}
