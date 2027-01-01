import { appFetch } from './app-fetch.ts';
import type { WireItem } from '@amadeus/chat-core';
import type { MobileConnectionConfig, TranscriptSnapshot } from '../domain/entities.ts';
import { TranscriptConflictError } from '../domain/errors.ts';
import type { ChatMessagesRepository } from '../domain/repositories.ts';
import { authorizedGet, authorizedPatch, HttpStatusError } from './http-client.ts';

// Backend ChatController: GET chat/sessions/:id/messages (+ /snapshot for the
// head) and the guarded PATCH append. Items use the wire shape the desktop
// client writes (chat-core toWire/fromWire).
export function createHttpChatMessagesRepository(fetcher: typeof fetch = appFetch): ChatMessagesRepository {
  return {
    list: (config: MobileConnectionConfig, sessionId: number, signal?: AbortSignal) =>
      authorizedGet<WireItem[]>(config, `/chat/sessions/${sessionId}/messages`, fetcher, signal),
    async snapshot(config, sessionId) {
      const body = await authorizedGet<{ count?: unknown; last_id?: unknown; items?: unknown }>(
        config, `/chat/sessions/${sessionId}/messages/snapshot`, fetcher);
      const { count, last_id: lastId, items } = body;
      if (typeof count !== 'number' || !Number.isSafeInteger(count) || count < 0
        || (lastId !== null && typeof lastId !== 'number') || (count === 0) !== (lastId === null)) {
        throw new Error('Sohbetin güncel kayıt başlığı okunamadı.');
      }
      const itemIds = Array.isArray(items)
        ? items.flatMap((item) => (typeof (item as { id?: unknown }).id === 'string' ? [(item as { id: string }).id] : []))
        : [];
      return { count, lastId, itemIds } satisfies TranscriptSnapshot;
    },
    async append(config, sessionId, expected, items) {
      try {
        await authorizedPatch(config, `/chat/sessions/${sessionId}/messages`, {
          from_seq: expected.count, expected_count: expected.count, expected_last_id: expected.lastId, items,
        }, fetcher);
      } catch (error) {
        if (error instanceof HttpStatusError && error.status === 409) throw new TranscriptConflictError(error.message);
        throw error;
      }
    },
  };
}
