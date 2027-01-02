import { fromWire, type WireItem } from '@amadeus/chat-core';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { ChatMessagesRepository, ServerResumesRepository } from '../domain/repositories.ts';
import type { ChatPersister } from './chat-persister.ts';
import type { ChatSession } from './chat-session.ts';
import { conversationIdFor } from './recover-server-resume.ts';

// A turn somebody started in this chat elsewhere (the desktop, another phone): shown here live. The one who started it
// stores it; the phone only looks on and reads the stored chat again once it is there.

const itemsOf = (wire: WireItem[]) => fromWire(wire.map((item, index) => ({ ...item, id: item.id ?? `history-${index}` })));
const ofTurn = (turnId: string) => (item: { id?: string | null }) => item.id?.startsWith(`turn:${turnId}:`) ?? false;

interface Chat {
  config: MobileConnectionConfig; sessionId: number;
  messages: Pick<ChatMessagesRepository, 'list'>;
  session: Pick<ChatSession, 'getState' | 'attach' | 'replaceItems' | 'hasRun'>;
  persister: Pick<ChatPersister, 'settled' | 'resync'>;
}

/** Nothing streams, waits or failed here, and the transcript is still the one seen when this was made. */
function untouched(session: Chat['session']): () => boolean {
  const version = session.getState().transcript;
  return () => { const now = session.getState(); return !now.streaming && !now.persistError && now.transcript === version; };
}

/** Follows the turn that runs in this chat, if one does; the id of the turn now followed. */
export async function watchTurn({ config, sessionId, messages, turns, session, persister }: Chat & { turns: Pick<ServerResumesRepository, 'turns'> }): Promise<string | null> {
  await persister.settled();
  const quiet = untouched(session);
  if (!quiet()) return null;
  // A turn the server sent by itself has its own way in (recover-server-resume.ts).
  const running = (await turns.turns(config)).find((turn) => turn.state === 'running' && !turn.autoResume
    && turn.conversationId === conversationIdFor(sessionId) && !session.hasRun(turn.turnId));
  if (!running || !quiet()) return null;
  const shown = (await messages.list(config, sessionId)).filter((item) => !ofTurn(running.turnId)(item));
  if (!quiet() || !session.replaceItems(itemsOf(shown))) return null;
  // The next save looks at the stored ids: the other side writes the same turn.
  void persister.resync(shown.length, true);
  return await session.attach(running.turnId, null, { watch: true }) ? running.turnId : null;
}

const REREAD_MS = [500, 1_000, 2_000, 4_000, 8_000, 15_000];

/** The watched turn is over: the chat is read again once the other side has stored it. False when that did not come. */
export async function reloadWatched({ config, sessionId, messages, session, persister }: Chat, turnId: string,
  sleep: (ms: number) => Promise<void> = (ms) => new Promise((resolve) => setTimeout(resolve, ms))): Promise<boolean> {
  const quiet = untouched(session);
  for (const wait of REREAD_MS) {
    await sleep(wait);
    if (!quiet()) return false;
    const wire = await messages.list(config, sessionId).catch(() => null);
    if (!wire?.some(ofTurn(turnId))) continue;
    if (!quiet() || !session.replaceItems(itemsOf(wire))) return false;
    void persister.resync(wire.length);
    return true;
  }
  return false;
}
