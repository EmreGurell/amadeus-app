import assert from 'node:assert/strict';
import test from 'node:test';
import { createUnread } from './unread.ts';

const T0 = Date.parse('2027-01-02T10:00:00Z');
const chat = (id: number, at: number) => ({ id, createdAt: new Date(T0 - 1e6).toISOString(), lastActivityAt: new Date(at).toISOString() });
function store(first: string | null = null) {
  let value = first;
  return { get: async () => value, set: async (_key: string, next: string) => { value = next; }, remove: async () => { value = null; }, read: () => value };
}

test('chats from before the first look are read; a later message makes one unread until it is seen', async () => {
  let now = T0;
  const unread = createUnread(store(), () => now);
  assert.equal(unread.isUnread(chat(1, T0 + 60_000)), false, 'nothing is marked before the store was read');
  await unread.loaded;
  assert.equal(unread.isUnread(chat(1, T0 - 5_000)), false);
  assert.equal(unread.isUnread(chat(1, T0 + 60_000)), true);
  now = T0 + 90_000;
  unread.markSeen(1);
  assert.equal(unread.isUnread(chat(1, T0 + 60_000)), false);
  assert.equal(unread.isUnread(chat(2, T0 + 60_000)), true);
  assert.equal(unread.isUnread(chat(1, T0 + 100_000)), true);
});

test('a phone whose clock is behind still counts what it showed as seen', async () => {
  const unread = createUnread(store(), () => T0);
  await unread.loaded;
  unread.markSeen(1, chat(1, T0 + 60_000));
  assert.equal(unread.isUnread(chat(1, T0 + 60_000)), false);
});

test('what was seen outlives a restart, also when marked before the store was read', async () => {
  const kept = store();
  const first = createUnread(kept, () => T0);
  await first.loaded;
  const second = createUnread(kept, () => T0 + 50_000);
  second.markSeen(3);
  await second.loaded;
  const third = createUnread(kept, () => T0 + 99_000);
  await third.loaded;
  assert.equal(third.isUnread(chat(3, T0 + 40_000)), false);
  assert.equal(third.isUnread(chat(4, T0 + 40_000)), true);
});

test('an unreadable store starts over; only the newest marks are kept', async () => {
  let now = T0;
  const kept = store('{broken');
  const unread = createUnread(kept, () => now);
  await unread.loaded;
  for (let id = 1; id <= 503; id += 1) { now += 10_000; unread.markSeen(id); }
  assert.equal(Object.keys(JSON.parse(kept.read()!).at).length, 500);
  // The three that were dropped are still read.
  assert.equal(unread.isUnread(chat(1, T0 + 10_000)), false);
});

test('a chat set back to unread stays so, also after a restart, until it is opened', async () => {
  const kept = store();
  const first = createUnread(kept, () => T0);
  await first.loaded;
  first.markUnread([1, 2]);
  const second = createUnread(kept, () => T0);
  await second.loaded;
  assert.equal(second.isUnread(chat(1, T0 - 60_000)), true);
  second.markSeen(1);
  assert.equal(second.isUnread(chat(1, T0 - 60_000)), false);
  assert.equal(second.isUnread(chat(2, T0 - 60_000)), true);
});
