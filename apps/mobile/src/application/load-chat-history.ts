import { fromWire, type TranscriptItem } from '@amadeus/chat-core';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { ChatMessagesRepository } from '../domain/repositories.ts';

// chat-core's fromWire invents missing ids with crypto.randomUUID, which Hermes
// does not have; positional ids are stable across reloads, which list rows prefer anyway.
export function createLoadChatHistoryUseCase(messages: ChatMessagesRepository) {
  return async (config: MobileConnectionConfig, sessionId: number, signal?: AbortSignal): Promise<TranscriptItem[]> => {
    const wire = await messages.list(config, sessionId, signal);
    return fromWire(wire.map((item, index) => ({ ...item, id: item.id ?? `history-${index}` })));
  };
}
