import { fromWire, type WireItem } from '@amadeus/chat-core';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { ChatMessagesRepository, ServerResumesRepository } from '../domain/repositories.ts';
import type { ChatPersister } from './chat-persister.ts';
import type { ChatSession } from './chat-session.ts';

// Bringing back a turn this phone started, after the app was closed while it ran (open-turns.ts). Its items have the ids
// turn:<turn>:<seq> wherever they are written, so a turn another client stored meanwhile is never written twice.
//
//  attached  the turn is followed from its beginning; stored when it ends
//  over      its end is stored already, or the gateway no longer knows it: the stored transcript is shown
//  busy      a turn streams, a save failed, the chat changed meanwhile or the first read failed: tried again later
export type OpenTurnOutcome = 'attached' | 'over' | 'busy';

const itemsOf = (wire: WireItem[]) => fromWire(wire.map((item, index) => ({ ...item, id: item.id ?? `history-${index}` })));

export async function recoverOpenTurn({ config, sessionId, turnId, messages, turns, session, persister }: {
  config: MobileConnectionConfig; sessionId: number; turnId: string;
  messages: Pick<ChatMessagesRepository, 'list'>;
  turns: Pick<ServerResumesRepository, 'turns'>;
  session: Pick<ChatSession, 'getState' | 'attach' | 'replaceItems'>;
  persister: Pick<ChatPersister, 'settled' | 'resync'>;
}): Promise<OpenTurnOutcome> {
  await persister.settled();
  const version = session.getState().transcript;
  const untouched = () => { const now = session.getState(); return !now.streaming && !now.persistError && now.transcript === version; };
  if (!untouched()) return 'busy';
  // The list first: a turn another client stored and released in between is then in the transcript read after it.
  const listed = (await turns.turns(config)).some((entry) => entry.turnId === turnId);
  const wire = await messages.list(config, sessionId);
  const ofTurn = (item: WireItem) => item.id?.startsWith(`turn:${turnId}:`) ?? false;
  const over = !listed || wire.some((item) => item.kind === 'done' && ofTurn(item));
  // What another client stored of it so far is read again from the beginning with the rest.
  const shown = over ? wire : wire.filter((item) => !ofTurn(item));
  if (!untouched() || !session.replaceItems(itemsOf(shown))) return 'busy';
  void persister.resync(shown.length, !over);
  if (over) return 'over';
  return await session.attach(turnId, null, { ack: shown.length === wire.length }) ? 'attached' : 'busy';
}
