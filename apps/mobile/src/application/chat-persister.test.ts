import assert from 'node:assert/strict';
import test from 'node:test';
import type { TranscriptItem, WireItem } from '@amadeus/chat-core';
import type { ChatSessionRecord, NewChatSessionInput, TranscriptHead } from '../domain/entities.ts';
import { TranscriptConflictError } from '../domain/errors.ts';
import { createChatPersister } from './chat-persister.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' };
const target = { agentId: 'a1', brand: 'claude' };
const item = (id: string, kind: TranscriptItem['kind'], text?: string): TranscriptItem => ({ id, kind, text });

function fakes(options: { conflicts?: number; headError?: boolean } = {}) {
  const created: NewChatSessionInput[] = [];
  const appended: { sessionId: number; expected: TranscriptHead; items: WireItem[] }[] = [];
  let conflicts = options.conflicts ?? 0;
  let serverCount = 0;
  const stored: string[] = [];
  const library = {
    sessions: async () => created.map((input) => ({ id: 77, cliSessionId: input.cliSessionId }) as ChatSessionRecord), projects: async () => [], repoPath: async () => null,
    createSession: async (_c: unknown, input: NewChatSessionInput) => { created.push(input); return { id: 77 } as ChatSessionRecord; },
  };
  const messages = {
    list: async () => [],
    snapshot: async () => ({ count: serverCount, lastId: serverCount === 0 ? null : 100 + serverCount, itemIds: [...stored] }),
    append: async (_c: unknown, sessionId: number, expected: TranscriptHead, items: WireItem[]) => {
      if (conflicts > 0) { conflicts -= 1; serverCount += 1; throw new TranscriptConflictError(); }
      appended.push({ sessionId, expected, items }); serverCount += items.length; stored.push(...items.map((i) => i.id!));
    },
  };
  return { created, appended, stored, deps: { library, messages, getConfig: () => config } };
}

test('first save creates the session from the first user message and appends everything', async () => {
  const { created, appended, deps } = fakes();
  const persister = createChatPersister(deps, { sessionId: null, savedCount: 0, target });
  await persister.save({ items: [item('1', 'user', '  Selam dünya  '), item('2', 'text', 'Merhaba')], cliSessionId: 'cli-1' });
  assert.deepEqual(created, [{ agentId: 'a1', brand: 'claude', cliSessionId: 'cli-1', title: 'Selam dünya' }]);
  assert.equal(persister.sessionId, 77);
  assert.equal(appended[0]?.sessionId, 77);
  assert.deepEqual(appended[0]?.expected, { count: 0, lastId: null });
  assert.deepEqual(appended[0]?.items.map(i => i.kind), ['user', 'text']);
});
test('later saves append only the new tail and skip approval cards', async () => {
  const { created, appended, deps } = fakes();
  const persister = createChatPersister(deps, { sessionId: null, savedCount: 0, target });
  const first = [item('1', 'user', 'a'), item('2', 'text', 'b')];
  await persister.save({ items: first, cliSessionId: 'cli-1' });
  await persister.save({ items: [...first, item('x', 'approval'), item('3', 'user', 'c')], cliSessionId: 'cli-1' });
  await persister.save({ items: [...first, item('x', 'approval'), item('3', 'user', 'c')], cliSessionId: 'cli-1' });
  assert.equal(created.length, 1);
  assert.equal(appended.length, 2);
  assert.deepEqual(appended[1]?.items.map(i => i.id), ['3']);
  assert.deepEqual(appended[1]?.expected, { count: 2, lastId: 102 });
});
test('a stored chat appends after its loaded history without creating a row', async () => {
  const { created, appended, deps } = fakes();
  const persister = createChatPersister(deps, { sessionId: 5, savedCount: 2, target });
  await persister.save({ items: [item('1', 'user', 'a'), item('2', 'text', 'b'), item('3', 'user', 'c')] });
  assert.equal(created.length, 0);
  assert.deepEqual(appended[0]?.items.map(i => i.id), ['3']);
});
test('without a CLI session id a new chat is not stored yet and the next save sends it all', async () => {
  const { created, appended, deps } = fakes();
  const persister = createChatPersister(deps, { sessionId: null, savedCount: 0, target });
  await persister.save({ items: [item('1', 'user', 'a'), item('e', 'error', 'ağ')] });
  assert.equal(created.length, 0);
  assert.equal(persister.sessionId, null);
  await persister.save({ items: [item('1', 'user', 'a'), item('e', 'error', 'ağ'), item('2', 'user', 'b')], cliSessionId: 'cli-9' });
  assert.equal(appended[0]?.items.length, 3);
});
test('a conflict re-reads the head and retries; persistent conflicts give up', async () => {
  const retry = fakes({ conflicts: 2 });
  const persister = createChatPersister(retry.deps, { sessionId: 5, savedCount: 0, target });
  await persister.save({ items: [item('1', 'user', 'a')] });
  assert.equal(retry.appended.length, 1);
  assert.deepEqual(retry.appended[0]?.expected, { count: 2, lastId: 102 });
  const stuck = fakes({ conflicts: 9 });
  await assert.rejects(createChatPersister(stuck.deps, { sessionId: 5, savedCount: 0, target })
    .save({ items: [item('1', 'user', 'a')] }), /kaydedilemedi/);
});
test('a failed append keeps the created row so the next save does not create a second one', async () => {
  const { created, deps } = fakes();
  let fail = true;
  const flaky = { ...deps, messages: { ...deps.messages, append: async (...args: Parameters<typeof deps.messages.append>) => {
    if (fail) { fail = false; throw new Error('ağ'); }
    return deps.messages.append(...args);
  } } };
  const persister = createChatPersister(flaky, { sessionId: null, savedCount: 0, target });
  await assert.rejects(persister.save({ items: [item('1', 'user', 'a')], cliSessionId: 'cli-1' }), /ağ/);
  await persister.save({ items: [item('1', 'user', 'a')], cliSessionId: 'cli-1' });
  assert.equal(created.length, 1);
});
test('saves are serialized', async () => {
  const { appended, deps } = fakes();
  const persister = createChatPersister(deps, { sessionId: 5, savedCount: 0, target });
  const a = [item('1', 'user', 'a')];
  await Promise.all([persister.save({ items: a }), persister.save({ items: [...a, item('2', 'text', 'b')] })]);
  assert.deepEqual(appended.map(x => x.items.map(i => i.id)), [['1'], ['2']]);
});
test('after a lost append response the retry skips items the server already stored', async () => {
  const { appended, stored, deps } = fakes();
  let lose = true;
  const lossy = { ...deps, messages: { ...deps.messages, append: async (...args: Parameters<typeof deps.messages.append>) => {
    await deps.messages.append(...args);
    if (lose) { lose = false; throw new Error('yanıt kayboldu'); }
  } } };
  const persister = createChatPersister(lossy, { sessionId: 5, savedCount: 0, target });
  const items = [item('1', 'user', 'a'), item('2', 'text', 'b')];
  await assert.rejects(persister.save({ items }), /yanıt kayboldu/);
  await persister.save({ items: [...items, item('3', 'user', 'c')] });
  assert.deepEqual(stored, ['1', '2', '3']);
  assert.equal(appended.length, 2);
});
test('after a lost session-create response the retry adopts the row instead of creating another', async () => {
  const { created, deps } = fakes();
  let lose = true;
  const lossy = { ...deps, library: { ...deps.library, createSession: async (...args: Parameters<typeof deps.library.createSession>) => {
    const record = await deps.library.createSession(...args);
    if (lose) { lose = false; throw new Error('yanıt kayboldu'); }
    return record;
  } } };
  const persister = createChatPersister(lossy, { sessionId: null, savedCount: 0, target });
  await assert.rejects(persister.save({ items: [item('1', 'user', 'a')], cliSessionId: 'cli-1' }), /yanıt kayboldu/);
  await persister.save({ items: [item('1', 'user', 'a')], cliSessionId: 'cli-1' });
  assert.equal(created.length, 1);
  assert.equal(persister.sessionId, 77);
});

test('a chat started inside a project is created with that project', async () => {
  const { created, deps } = fakes();
  const persister = createChatPersister(deps, { sessionId: null, savedCount: 0, target: { ...target, chatProjectId: 4 } });
  await persister.save({ items: [item('1', 'user', 'a')], cliSessionId: 'cli-1' });
  assert.equal(created[0]?.chatProjectId, 4);
});

test('after a conflict, items the server already has (same id) are not appended again', async () => {
  const { appended, stored, deps } = fakes();
  const persister = createChatPersister(deps, { sessionId: 5, savedCount: 0, target });
  // Another client wrote 'r' between this client's head read and its append.
  let first = true;
  const append = deps.messages.append;
  deps.messages.append = async (c, id, expected, items) => {
    if (first) { first = false; stored.push('r'); throw new TranscriptConflictError(); }
    return append(c, id, expected, items);
  };
  await persister.save({ items: [item('r', 'user', 'devam'), item('t', 'text', 'yanıt')] });
  assert.deepEqual(appended.map((entry) => entry.items.map((i) => i.id)), [['t']]);
});

test('resync: a reloaded transcript counts as saved, the next save appends only what follows', async () => {
  const { appended, deps } = fakes();
  const persister = createChatPersister(deps, { sessionId: 5, savedCount: 1, target });
  await persister.resync(3);
  await persister.save({ items: [item('1', 'user', 'a'), item('2', 'text', 'b'), item('3', 'done'), item('4', 'user', 'c')] });
  assert.deepEqual(appended.map((entry) => entry.items.map((i) => i.id)), [['4']]);
  await persister.settled();
});
