import assert from 'node:assert/strict';
import test from 'node:test';
import type { WireItem } from '@amadeus/chat-core';
import type { ChatStreamEvent, ChatTransport } from '../domain/chat-transport.ts';
import type { ChatMessagesRepository } from '../domain/repositories.ts';
import { createChatPersister } from './chat-persister.ts';
import { createChatSession } from './chat-session.ts';
import { recoverOpenTurn } from './recover-open-turn.ts';
import { config, flush } from './server-resume-test-kit.ts';

const TURN = 'turn-ap-00000000000000c3';
const wire = (id: string, kind: string, text: string | null = null) => ({ id, kind, text, tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null }) as WireItem;
const asked = wire('u1', 'user', 'yaz');
const whole: ChatStreamEvent[] = [
  { type: 'session', seq: 1, session_id: 'g', cli_session_id: 'cli' }, { type: 'text', seq: 2, delta: 'Mer' }, { type: 'text', seq: 3, delta: 'haba' }, { type: 'done', seq: 4 }];

function setup(stored: WireItem[], { listed = true, loaded = stored }: { listed?: boolean; loaded?: WireItem[] } = {}) {
  const acks: string[] = [];
  const reads: number[] = [];
  const messages = {
    list: async () => [...stored],
    snapshot: async () => ({ count: stored.length, lastId: null, itemIds: stored.map((item) => item.id!) }),
    append: async (_c: unknown, _id: number, _head: unknown, tail: WireItem[]) => { stored.push(...tail); },
  } as unknown as ChatMessagesRepository;
  const transport: ChatTransport = {
    async start() { throw new Error('no'); }, async cancel() {}, async decideApproval() {},
    async resume(_c, turnId, after) { reads.push(after); return { turnId, events: (async function* () { yield* whole; })() }; },
    async ack(_c, turnId) { acks.push(turnId); },
  };
  const persister = createChatPersister({ library: {} as never, messages, getConfig: () => config }, { sessionId: 7, savedCount: loaded.length, target: { agentId: null, brand: 'claude' } });
  const session = createChatSession({ transport, getConfig: () => config, persist: (settled) => persister.save(settled), cliSessionId: 'cli',
    initialItems: loaded.map((item) => ({ id: item.id!, kind: item.kind as never, text: item.text ?? undefined })) });
  const recover = () => recoverOpenTurn({ config, sessionId: 7, turnId: TURN, messages, session, persister,
    turns: { turns: async () => (listed ? [{ turnId: TURN, state: 'running', awaitingApproval: 0 }] : []) } });
  return { stored, acks, reads, session, recover };
}
const settle = async () => { for (let i = 0; i < 5; i += 1) await flush(); };

test('the turn is read from its beginning, stored after its question and acknowledged', async () => {
  const chat = setup([asked]);
  assert.equal(await chat.recover(), 'attached');
  await settle();
  assert.deepEqual(chat.reads, [0]);
  assert.deepEqual(chat.stored.map((item) => item.kind), ['user', 'text', 'done']);
  assert.equal(chat.stored[1]!.text, 'Merhaba');
  assert.deepEqual(chat.acks, [TURN]);
});

test('another client is writing the same turn: shown whole, nothing stored twice, left to it to acknowledge', async () => {
  const chat = setup([asked, wire(`turn:${TURN}:2`, 'text', 'Mer')]);
  assert.equal(await chat.recover(), 'attached');
  await settle();
  assert.deepEqual(chat.session.getState().transcript.items.map((item) => item.text ?? item.kind), ['yaz', 'Merhaba', 'done']);
  assert.equal(chat.stored.filter((item) => item.id === `turn:${TURN}:2`).length, 1);
  assert.deepEqual(chat.acks, []);
});

test('its end is stored already, or the gateway does not know it: the stored chat is shown', async () => {
  const end = [asked, wire(`turn:${TURN}:2`, 'text', 'Merhaba'), wire(`turn:${TURN}:4`, 'done')];
  for (const chat of [setup([...end], { loaded: [asked] }), setup([...end], { loaded: [asked], listed: false })]) {
    assert.equal(await chat.recover(), 'over');
    await settle();
    assert.equal(chat.session.getState().transcript.items.length, 3);
    assert.deepEqual(chat.reads, []);
    assert.equal(chat.stored.length, 3);
  }
});

test('leaving the chat or the app does not let go of it', async () => {
  const chat = setup([asked]);
  const taken = chat.recover();
  await flush();
  assert.equal(chat.session.detachWatched(), false);
  assert.equal(await taken, 'attached');
});
