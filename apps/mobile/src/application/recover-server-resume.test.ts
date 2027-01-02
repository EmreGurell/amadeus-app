import assert from 'node:assert/strict';
import test, { mock } from 'node:test';
import { SERVER_RESUME_PROMPT, toWire, type TranscriptItem } from '@amadeus/chat-core';
import { createChatPersister } from './chat-persister.ts';
import { ATTACH_FIRST_READ_TIMEOUT_MS, createChatSession } from './chat-session.ts';
import { recoverServerResume } from './recover-server-resume.ts';
import { createServerResumeCard, RECOVERY_RETRY_MS } from './server-resume-card.ts';
import { backend, config, FIRED, flush, intent, LIMIT, limitedChat, listed, SESSION, transport } from './server-resume-test-kit.ts';
import type { ListedTurn } from '../domain/repositories.ts';

let counter = 0;
const newId = () => `m${counter++}`;

function phone(options: { items?: TranscriptItem[]; turns?: ListedTurn[]; reply?: Parameters<typeof transport>[0]; turnsGate?: Promise<void> } = {}) {
  const items = options.items ?? limitedChat();
  const server = backend(items);
  const wire = transport(options.reply);
  const persister = createChatPersister({ library: server.library, messages: server.messages, getConfig: () => config },
    { sessionId: SESSION, savedCount: toWire(items).length, target: { agentId: 'a1', brand: 'claude' } });
  const session = createChatSession({ transport: wire.chat, getConfig: () => config, newId, initialItems: items,
    persist: (settled) => persister.save(settled) });
  const listings: number[] = [];
  const recover = (resume = intent()) => recoverServerResume({ config, sessionId: persister.sessionId, resume,
    messages: server.messages, resumes: { turns: async () => {
      listings.push(1);
      if (options.turnsGate) await options.turnsGate;
      return options.turns ?? [listed()];
    } }, session, persister });
  return { server, wire, persister, session, recover, listings };
}

const ids = (items: { id?: string | null }[]) => items.map((item) => item.id);

test('a fired resume comes in as [limit, "Otomatik devam" message, reply], stored once and acknowledged', async () => {
  const { server, wire, session, recover } = phone();
  assert.equal(await recover(), 'attached');
  await flush();
  // The session event adds no item; the two text deltas merge into the first one's id.
  assert.deepEqual(ids(session.getState().transcript.items),
    ['u1', `turn:${LIMIT}:2`, `turn:${LIMIT}:3`, `resume:${LIMIT}`, `turn:${FIRED}:2`, `turn:${FIRED}:4`]);
  assert.deepEqual(ids(server.stored), ids(session.getState().transcript.items));
  const opener = server.stored.find((item) => item.id === `resume:${LIMIT}`);
  assert.equal(opener?.kind, 'user');
  assert.equal(opener?.text, SERVER_RESUME_PROMPT);
  assert.deepEqual(opener?.input, { auto_resume: 'continue' });
  assert.equal(server.stored.findIndex((item) => item.id === `resume:${LIMIT}`), 3);
  assert.equal(server.stored.find((item) => item.id === `turn:${FIRED}:2`)?.text, 'Devam ediyorum');
  assert.deepEqual(wire.resumes, [{ turnId: FIRED, afterSeq: 0 }]);
  assert.deepEqual(wire.acks, [FIRED]);
  assert.deepEqual(wire.canceled, []);
  // A second try (the card read "fired" again, or the chat reopened): nothing written twice.
  const before = server.stored.length;
  assert.equal(await recover(), 'reloaded');
  await flush();
  assert.equal(server.stored.length, before);
  assert.equal(server.stored.filter((item) => item.id === `resume:${LIMIT}`).length, 1);
  assert.equal(wire.resumes.length, 1);
});

test('the desktop wrote it first: the phone only reloads the stored transcript', async () => {
  const { server, wire, session, recover } = phone();
  const desktop = toWire([{ id: `resume:${LIMIT}`, kind: 'user', text: SERVER_RESUME_PROMPT, input: { auto_resume: 'continue' } },
    { id: `turn:${FIRED}:2`, kind: 'text', text: 'Devam ediyorum' }, { id: `turn:${FIRED}:4`, kind: 'done' }]);
  server.stored.push(...desktop);
  assert.equal(await recover(), 'reloaded');
  assert.deepEqual(ids(session.getState().transcript.items), ids(server.stored));
  assert.equal(wire.resumes.length, 0);
  assert.equal(wire.acks.length, 0);
  // The next turn appends after the reloaded items, nothing in between skipped or repeated.
  session.send('sonraki');
  await flush();
  assert.equal(server.stored.length, 8);
  assert.equal(server.stored.at(-2)?.text, 'sonraki');
  assert.equal(new Set(ids(server.stored)).size, server.stored.length);
});

test('the desktop writes the same turn while the phone saves it: no second copy', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const { server, session, recover } = phone({ reply: { gate } });
  assert.equal(await recover(), 'attached');
  await flush();
  server.writeFirst(toWire([{ id: `resume:${LIMIT}`, kind: 'user', text: SERVER_RESUME_PROMPT, input: { auto_resume: 'continue' } },
    { id: `turn:${FIRED}:2`, kind: 'text', text: 'Devam' }]));
  release();
  await flush();
  assert.equal(session.getState().persistError, null);
  assert.equal(server.stored.filter((item) => item.id === `resume:${LIMIT}`).length, 1);
  assert.equal(server.stored.filter((item) => item.id === `turn:${FIRED}:2`).length, 1);
  assert.equal(new Set(ids(server.stored)).size, server.stored.length);
  assert.ok(server.stored.some((item) => item.id === `turn:${FIRED}:4`));
});

test('another chat (its conversation id) is never written', async () => {
  const { server, wire, recover } = phone();
  assert.equal(await recover(intent({ conversation_id: 'chat-8' })), 'unverified');
  assert.equal(server.stored.length, 3);
  assert.equal(wire.resumes.length, 0);
});

test('a chat whose stored transcript does not hold the limit turn is not written, nothing acknowledged', async () => {
  const items: TranscriptItem[] = [{ id: 'u1', kind: 'user', text: 'a' }, { id: 'turn:turn-ap-00000000000000ff:3', kind: 'error', text: 'limit', code: 'usage_limit' }];
  const { server, wire, recover, listings } = phone({ items });
  assert.equal(await recover(), 'unverified');
  await flush();
  assert.equal(server.stored.length, 2);
  assert.equal(wire.resumes.length + wire.acks.length + listings.length, 0);
});

test('a listed turn named for another chat is not written', async () => {
  const { server, wire, recover } = phone({ turns: [listed({ conversationId: 'chat-9' })] });
  assert.equal(await recover(), 'unverified');
  assert.equal(server.stored.length, 3);
  assert.equal(wire.resumes.length, 0);
});

test('a turn the gateway no longer lists: no journal read, the stored transcript is reloaded, the card is told', async () => {
  const { server, wire, session, recover } = phone({ turns: [] });
  session.replaceItems([]);
  assert.equal(await recover(), 'gone');
  assert.deepEqual(ids(session.getState().transcript.items), ids(server.stored));
  assert.equal(wire.resumes.length, 0);
});

test('busy while a turn streams; an intent without its own resume id is left alone', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const { session, recover } = phone({ reply: { gate } });
  assert.equal(await recover(), 'attached');
  await flush();
  assert.equal(session.getState().streaming, true);
  assert.equal(await recover(), 'busy');
  release();
  await flush();
  assert.equal(await recover(intent({ client_message_id: 'resume:turn-ap-00000000000000ff' })), 'invalid');
  assert.equal(await recover(intent({ status: 'armed' })), 'invalid');
});

test('a first read that fails leaves the chat as it was and stores nothing; a later try works', async () => {
  const { server, wire, session, recover } = phone({ reply: { failFirstRead: true } });
  // Not taken for done: the outcome is the first read's, and it may be tried again.
  assert.equal(await recover(), 'busy');
  await flush();
  assert.deepEqual(ids(session.getState().transcript.items), ids(limitedChat()));
  assert.equal(session.getState().streaming, false);
  assert.equal(server.stored.length, 3);
  assert.equal(await recover(), 'attached');
  await flush();
  assert.equal(server.stored.filter((item) => item.id === `resume:${LIMIT}`).length, 1);
  assert.deepEqual(wire.acks, [FIRED]);
});

test('a connection lost mid-turn stores nothing and never stops the server turn', async () => {
  const sleeps: number[] = [];
  const items = limitedChat();
  const server = backend(items);
  const wire = transport({ dropAfter: 2 });
  const persister = createChatPersister({ library: server.library, messages: server.messages, getConfig: () => config },
    { sessionId: SESSION, savedCount: 3, target: { agentId: 'a1', brand: 'claude' } });
  const session = createChatSession({ transport: wire.chat, getConfig: () => config, newId, initialItems: items,
    persist: (settled) => persister.save(settled), sleep: async (ms) => { sleeps.push(ms); } });
  assert.equal(await recoverServerResume({ config, sessionId: SESSION, resume: intent(), messages: server.messages,
    resumes: { turns: async () => [listed()] }, session, persister }), 'attached');
  await flush();
  assert.equal(session.getState().streaming, false);
  assert.equal(server.stored.length, 3);
  assert.deepEqual(wire.canceled, []);
  assert.deepEqual(wire.acks, []);
  assert.equal(sleeps.length, 3);
});

test('a turn sent and finished while the server is read is not wiped by the older stored transcript', async () => {
  let release!: () => void;
  const turnsGate = new Promise<void>((resolve) => { release = resolve; });
  const { server, wire, session, recover } = phone({ turnsGate });
  const pending = recover();
  await flush();
  // The person sends a message meanwhile; it finishes and is stored.
  session.send('yeni soru');
  await flush();
  const withNewTurn = ids(session.getState().transcript.items);
  assert.equal(withNewTurn.length, 5);
  release();
  assert.equal(await pending, 'busy');
  assert.deepEqual(ids(session.getState().transcript.items), withNewTurn);
  assert.deepEqual(wire.resumes, []);
  assert.deepEqual(ids(server.stored), withNewTurn);
  // The next try reads the chat as it is now and brings the turn in after it.
  assert.equal(await recover(), 'attached');
  await flush();
  assert.deepEqual(ids(session.getState().transcript.items).slice(0, 5), withNewTurn);
  assert.equal(server.stored.filter((item) => item.id === `resume:${LIMIT}`).length, 1);
});

test('card and session together: a failed first read is not settled, the card tries again and the turn comes in', async () => {
  mock.timers.enable({ apis: ['setTimeout'] });
  const { server, wire, session, recover } = phone({ reply: { failFirstRead: true } });
  const card = createServerResumeCard({
    limitTurnId: LIMIT, live: false, list: async () => [intent()],
    update: async () => ({ ok: false, status: 0, code: 'unreachable' }), turns: async () => [], recover, onChange: () => {},
  });
  try {
    card.start();
    await flush();
    assert.equal(card.state().recovery, 'busy');
    assert.equal(server.stored.length, 3);
    assert.deepEqual(wire.acks, []);
    mock.timers.tick(RECOVERY_RETRY_MS);
    await flush();
    assert.equal(card.state().recovery, 'attached');
    assert.equal(wire.resumes.length, 2);
    assert.equal(session.getState().streaming, false);
    assert.equal(server.stored.filter((item) => item.id === `resume:${LIMIT}`).length, 1);
    assert.deepEqual(wire.acks, [FIRED]);
  } finally {
    card.stop();
    mock.timers.reset();
  }
});

test('leaving the chat while the server turn streams lets it run: no cancel, nothing stored or acknowledged; the next recovery brings it in once', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const { server, wire, session, recover } = phone({ reply: { gate } });
  assert.equal(await recover(), 'attached');
  await flush();
  assert.ok(ids(session.getState().transcript.items).includes(`turn:${FIRED}:2`));
  session.detachWatched();
  // The half copy is taken off the screen; nothing of it was stored.
  assert.deepEqual(ids(session.getState().transcript.items), ids(limitedChat()));
  assert.equal(session.getState().streaming, false);
  release();
  await flush();
  assert.deepEqual(wire.canceled, []);
  assert.deepEqual(wire.acks, []);
  assert.equal(server.stored.length, 3);
  assert.deepEqual(ids(session.getState().transcript.items), ids(limitedChat()));
  // The chat is shown again: the turn comes in from its start, once, and is stored and acknowledged.
  assert.equal(await recover(), 'attached');
  await flush();
  assert.deepEqual(ids(session.getState().transcript.items),
    ['u1', `turn:${LIMIT}:2`, `turn:${LIMIT}:3`, `resume:${LIMIT}`, `turn:${FIRED}:2`, `turn:${FIRED}:4`]);
  assert.deepEqual(ids(server.stored), ids(session.getState().transcript.items));
  assert.deepEqual(wire.acks, [FIRED]);
  assert.deepEqual(wire.canceled, []);
});

test('the person\'s stop while the server turn streams cancels it on the gateway, stores it as stopped and acknowledges it', async () => {
  const gate = new Promise<void>(() => {});
  const { server, wire, session, recover } = phone({ reply: { gate } });
  assert.equal(await recover(), 'attached');
  await flush();
  session.stop();
  await flush();
  assert.deepEqual(wire.canceled, [FIRED]);
  assert.equal(server.stored.filter((item) => item.id === `resume:${LIMIT}`).length, 1);
  assert.equal(server.stored.at(-1)?.kind, 'stopped');
  assert.deepEqual(wire.acks, [FIRED]);
});

test('card and session together: a first read with no answer times out as busy, the card tries again and the turn comes in', async () => {
  mock.timers.enable({ apis: ['setTimeout'] });
  const { server, wire, session, recover } = phone({ reply: { hangFirstRead: true } });
  const card = createServerResumeCard({
    limitTurnId: LIMIT, live: false, list: async () => [intent()],
    update: async () => ({ ok: false, status: 0, code: 'unreachable' }), turns: async () => [], recover, onChange: () => {},
  });
  try {
    card.start();
    await flush();
    assert.equal(card.state().recovery, undefined);
    assert.equal(session.getState().streaming, true);
    mock.timers.tick(ATTACH_FIRST_READ_TIMEOUT_MS);
    await flush();
    assert.equal(card.state().recovery, 'busy');
    assert.equal(wire.signals[0]?.aborted, true);
    assert.deepEqual(ids(session.getState().transcript.items), ids(limitedChat()));
    assert.deepEqual(wire.canceled, []);
    mock.timers.tick(RECOVERY_RETRY_MS);
    await flush();
    assert.equal(card.state().recovery, 'attached');
    assert.equal(wire.resumes.length, 2);
    assert.equal(server.stored.filter((item) => item.id === `resume:${LIMIT}`).length, 1);
    assert.deepEqual(wire.acks, [FIRED]);
  } finally {
    card.stop();
    mock.timers.reset();
  }
});

test('the app goes to the background while the server turn streams: let go locally; the card\'s read on coming back brings it in once', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const { server, wire, session, recover } = phone({ reply: { gate } });
  // The card as the screen runs it: started while in the foreground, stopped in the background.
  const card = () => createServerResumeCard({
    limitTurnId: LIMIT, live: false, list: async () => [intent()],
    update: async () => ({ ok: false, status: 0, code: 'unreachable' }), turns: async () => [], recover, onChange: () => {},
  });
  const first = card();
  first.start();
  await flush();
  assert.equal(first.state().recovery, 'attached');
  assert.ok(ids(session.getState().transcript.items).includes(`turn:${FIRED}:2`));
  // Background: the card stops reading and the watched turn is let go.
  first.stop();
  assert.equal(session.detachWatched(), true);
  assert.deepEqual(ids(session.getState().transcript.items), ids(limitedChat()));
  release();
  await flush();
  assert.deepEqual(wire.canceled, []);
  assert.deepEqual(wire.acks, []);
  assert.equal(server.stored.length, 3);
  // Foreground: the card's read starts again and brings the turn in from its start, once.
  const second = card();
  try {
    second.start();
    await flush();
    assert.equal(second.state().recovery, 'attached');
    assert.deepEqual(ids(session.getState().transcript.items),
      ['u1', `turn:${LIMIT}:2`, `turn:${LIMIT}:3`, `resume:${LIMIT}`, `turn:${FIRED}:2`, `turn:${FIRED}:4`]);
    assert.deepEqual(ids(server.stored), ids(session.getState().transcript.items));
    assert.deepEqual(wire.acks, [FIRED]);
    assert.deepEqual(wire.canceled, []);
  } finally {
    second.stop();
  }
});
