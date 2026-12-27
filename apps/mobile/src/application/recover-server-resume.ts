import { fromWire, itemsHoldTurn, serverResumeOpenerItem, type ServerResume, type TranscriptItem, type WireItem } from '@amadeus/chat-core';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { ChatMessagesRepository, ServerResumesRepository } from '../domain/repositories.ts';
import type { ChatPersister } from './chat-persister.ts';
import type { ChatSession } from './chat-session.ts';

// Bringing a turn the server sent by itself (an automatic resume, status "fired") into this chat on the phone, with
// the desktop's rules (chat-turn-recovery.ts): written only to a chat whose stored transcript holds the limit turn
// the resume names; at most one copy, keyed by the gateway's own ids (the opener resume:<limit turn>, the turn's items
// turn:<turn>:<seq>). The phone never reads the journal (a device has no route to it): a turn the gateway no longer
// lists (24 hours, a restart) comes in when the desktop app catches it up.
//
//  attached    the turn is being followed now (its first read was answered); stored (and acknowledged) when it ends
//  reloaded    the opener is already stored (the desktop, or this phone, wrote it): the stored transcript is shown
//  gone        the gateway no longer lists the turn: the stored transcript is shown, the card says so
//  unverified  the chat's stored transcript does not hold the limit turn (or names another chat): nothing written
//  busy        a turn streams, a save failed or waits, the chat changed while the server was read, or the turn's
//              first read failed: tried again later
//  invalid     the intent does not name a sent turn and its own resume message
export type RecoveryOutcome = 'attached' | 'reloaded' | 'gone' | 'unverified' | 'busy' | 'invalid';

export const conversationIdFor = (sessionId: number) => `chat-${sessionId}`;

// Positional ids for an item stored without one, as load-chat-history does.
const itemsOf = (wire: WireItem[]): TranscriptItem[] =>
  fromWire(wire.map((item, index) => ({ ...item, id: item.id ?? `history-${index}` })));

export async function recoverServerResume(input: {
  config: MobileConnectionConfig;
  sessionId: number | null;
  resume: ServerResume;
  messages: Pick<ChatMessagesRepository, 'list'>;
  resumes: Pick<ServerResumesRepository, 'turns'>;
  session: Pick<ChatSession, 'getState' | 'attach' | 'replaceItems'>;
  persister: Pick<ChatPersister, 'settled' | 'resync'>;
}): Promise<RecoveryOutcome> {
  const { config, sessionId, resume, session, persister } = input;
  const turnId = resume.firedTurnId;
  const opener = serverResumeOpenerItem(resume.clientMessageId);
  if (resume.status !== 'fired' || !turnId || sessionId === null || !opener
    || resume.clientMessageId !== `resume:${resume.limitTurnId}`) return 'invalid';
  const conversation = conversationIdFor(sessionId);
  if (resume.conversationId && resume.conversationId !== conversation) return 'unverified';
  // Saves already asked for go first: the stored transcript read below then holds everything on screen.
  await persister.settled();
  const idle = () => !session.getState().streaming && !session.getState().persistError;
  if (!idle()) return 'busy';
  // The transcript as it is before the server is read (the state is immutable, so this is its version): a turn sent
  // and finished meanwhile changes it, and the stored transcript read below would then put an older chat on screen.
  const version = session.getState().transcript;
  const wire = await input.messages.list(config, sessionId);
  if (!itemsHoldTurn(wire, resume.limitTurnId)) return 'unverified';
  const reload = (): boolean => {
    if (!idle() || session.getState().transcript !== version || !session.replaceItems(itemsOf(wire))) return false;
    void persister.resync(wire.length);
    return true;
  };
  if (wire.some((item) => item.id === opener.id)) return reload() ? 'reloaded' : 'busy';
  const listed = (await input.resumes.turns(config)).find((entry) => entry.turnId === turnId);
  if (!listed) return reload() ? 'gone' : 'busy';
  if (listed.conversationId && listed.conversationId !== conversation) return 'unverified';
  if (!reload()) return 'busy';
  // Attached only once the turn's first read was answered: a failed one leaves the chat as it was, to be tried again.
  return await session.attach(turnId, { id: opener.id, text: opener.text, input: opener.input }) ? 'attached' : 'busy';
}
