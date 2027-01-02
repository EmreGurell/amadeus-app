import assert from 'node:assert/strict';
import test from 'node:test';
import { createLiveChats, type LiveChat } from './live-chats.ts';

const chat = (state: { streaming: boolean; persistError: string | null }, more: Partial<LiveChat<null>> = {}) =>
  ({ session: { getState: () => state }, persister: {}, host: null, watching: 0, saving: 0, savedAt: 0, ...more }) as unknown as LiveChat<null>;

test('a chat at work, being saved or not saved is found again; a finished one only for a moment', () => {
  let now = 1_000_000;
  const live = createLiveChats<null>(() => now);
  const state = { streaming: true, persistError: null as string | null };
  const entry = chat(state);
  live.keep(1, entry);
  assert.equal(live.find(1), entry);
  state.streaming = false;
  assert.equal(live.find(1), null);
  entry.saving = 1;
  assert.equal(live.find(1), entry);
  entry.saving = 0; entry.savedAt = now;
  now += 29_000;
  assert.equal(live.find(1), entry);
  now += 2_000;
  assert.equal(live.find(1), null);
  state.persistError = 'kaydedilemedi';
  assert.equal(live.find(1), entry);
  assert.equal(live.find(2), null);
});
