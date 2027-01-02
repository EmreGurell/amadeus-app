import assert from 'node:assert/strict';
import test from 'node:test';
import type { WireItem } from '@amadeus/chat-core';
import type { ChatStreamEvent, ChatTransport } from '../domain/chat-transport.ts';
import type { ListedTurn } from '../domain/repositories.ts';
import type { ChatMessagesRepository } from '../domain/repositories.ts';
import { createChatPersister } from './chat-persister.ts';
import { createChatSession } from './chat-session.ts';
import { config, flush } from './server-resume-test-kit.ts';
import { reloadWatched, watchTurn } from './watch-turn.ts';

const TURN = 'turn-ap-00000000000000d4';
const wire = (id: string, kind: string, text: string | null = null) => ({ id, kind, text, tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null }) as WireItem;
const old = [wire('u1', 'user', 'eski soru'), wire('a1', 'text', 'eski yanıt')];

function setup(listed: Partial<ListedTurn> = {}) {
  const stored = [...old];
  const calls: string[] = [];
  const ended: string[] = [];
  let finish!: () => void;
  const gate = new Promise<void>((resolve) => { finish = resolve; });
  const messages = {
    list: async () => [...stored],
    snapshot: async () => ({ count: stored.length, lastId: null, itemIds: stored.map((item) => item.id!) }),
    append: async (_c: unknown, _id: number, _head: unknown, tail: WireItem[]) => { stored.push(...tail); },
  } as unknown as ChatMessagesRepository;
  const reply: ChatStreamEvent[] = [{ type: 'session', seq: 1, session_id: 'g', cli_session_id: 'cli' }, { type: 'text', seq: 2, delta: 'Canlı' }, { type: 'done', seq: 3 }];
  const transport: ChatTransport = {
    async start() { calls.push('start'); return { turnId: 'turn-ap-00000000000000e5', events: (async function* () { yield* reply; })() }; },
    async cancel() { calls.push('cancel'); }, async decideApproval() {}, async ack() { calls.push('ack'); },
    async resume(_c, turnId) { return { turnId, events: (async function* () { yield reply[0]!; yield reply[1]!; await gate; yield reply[2]!; })() }; },
  };
  const persister = createChatPersister({ library: {} as never, messages, getConfig: () => config }, { sessionId: 7, savedCount: 2, target: { agentId: null, brand: 'claude' } });
  const session = createChatSession({ transport, getConfig: () => config, persist: (settled) => persister.save(settled), onWatchedEnd: (id) => ended.push(id),
    initialItems: old.map((item) => ({ id: item.id!, kind: item.kind as never, text: item.text! })) });
  const chat = { config, sessionId: 7, messages, session, persister };
  const watch = () => watchTurn({ ...chat, turns: { turns: async () => [{ turnId: TURN, state: 'running', awaitingApproval: 0, conversationId: 'chat-7', ...listed }] } });
  const reload = (after?: () => void) => reloadWatched(chat, TURN, async () => { after?.(); });
  const shown = () => session.getState().transcript.items.map((item) => item.text ?? item.kind);
  return { stored, calls, ended, session, watch, reload, shown, finish };
}
const settle = async () => { for (let i = 0; i < 6; i += 1) await flush(); };

test('a turn started elsewhere is shown while it runs, and left to the other side to store', async () => {
  const chat = setup();
  assert.equal(await chat.watch(), TURN);
  await settle();
  assert.deepEqual(chat.shown(), ['eski soru', 'eski yanıt', 'Canlı']);
  assert.equal(chat.session.getState().watching, true);
  chat.finish();
  await settle();
  assert.equal(chat.session.getState().streaming, false);
  assert.equal(chat.session.getState().watching, false);
  assert.deepEqual(chat.ended, [TURN]);
  assert.deepEqual(chat.calls, []);
  assert.equal(chat.stored.length, 2);
  // Its question comes with the stored chat.
  const whole = [wire('u2', 'user', 'yeni soru'), wire(`turn:${TURN}:2`, 'text', 'Canlı'), wire(`turn:${TURN}:3`, 'done')];
  let tries = 0;
  assert.equal(await chat.reload(() => { if (++tries === 2) chat.stored.push(...whole); }), true);
  assert.deepEqual(chat.shown(), ['eski soru', 'eski yanıt', 'yeni soru', 'Canlı', 'done']);
  assert.equal(await chat.watch(), null, 'a turn seen to its end is not opened again');
});

test('leaving lets go of it without a trace, and it can be opened again', async () => {
  const chat = setup();
  await chat.watch();
  await settle();
  assert.equal(chat.session.detachWatched(), true);
  assert.deepEqual(chat.shown(), ['eski soru', 'eski yanıt']);
  assert.deepEqual(chat.calls, []);
  assert.equal(await chat.watch(), TURN);
});

test('only Durdur stops it, and this phone still stores nothing', async () => {
  const chat = setup();
  await chat.watch();
  await settle();
  chat.session.stop();
  await settle();
  assert.deepEqual(chat.calls, ['cancel']);
  assert.equal(chat.stored.length, 2);
  assert.deepEqual(chat.ended, [TURN]);
  assert.equal(await chat.watch(), null);
});

test('another chat\'s turn, a finished one and the server\'s own resume are not looked on at', async () => {
  for (const listed of [{ conversationId: 'chat-8' }, { state: 'finished' }, { autoResume: 'continue' }, { conversationId: undefined }]) {
    const chat = setup(listed);
    assert.equal(await chat.watch(), null);
    assert.equal(chat.session.getState().streaming, false);
  }
});

test('a message sent after it, before the other side stored it, writes nothing twice', async () => {
  const chat = setup();
  await chat.watch();
  chat.finish();
  await settle();
  chat.stored.push(wire('u2', 'user', 'yeni soru'), wire(`turn:${TURN}:2`, 'text', 'Canlı'), wire(`turn:${TURN}:3`, 'done'));
  chat.session.send('devam');
  await settle();
  assert.equal(chat.stored.filter((item) => item.id === `turn:${TURN}:2`).length, 1);
  assert.equal(chat.stored.filter((item) => item.text === 'devam').length, 1);
});
