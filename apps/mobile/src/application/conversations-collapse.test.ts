import assert from 'node:assert/strict';
import test from 'node:test';
import type { KeyValueStore } from '../domain/repositories.ts';
import { CONVERSATIONS_COLLAPSE_STORAGE_KEY, loadConversationsCollapsed, saveConversationsCollapsed } from './conversations-collapse.ts';

const memoryStore = (data = new Map<string, string>()): KeyValueStore & { data: Map<string, string> } => ({
  data,
  get: async (key) => data.get(key) ?? null,
  set: async (key, value) => { data.set(key, value); },
  remove: async (key) => { data.delete(key); },
});
const failing: KeyValueStore = {
  get: async () => { throw new Error('read'); }, set: async () => { throw new Error('write'); }, remove: async () => { throw new Error('write'); },
};

test('the section is open until a collapsed choice is stored', async () => {
  assert.equal(await loadConversationsCollapsed(memoryStore()), false);
});

test('a saved choice is read back by a new reader, with the desktop key and value', async () => {
  const store = memoryStore();
  await saveConversationsCollapsed(store, true);
  assert.equal(CONVERSATIONS_COLLAPSE_STORAGE_KEY, 'amadeus.v2.sidebar.collapsedConversations');
  assert.equal(store.data.get(CONVERSATIONS_COLLAPSE_STORAGE_KEY), 'true');
  assert.equal(await loadConversationsCollapsed(memoryStore(store.data)), true);
  await saveConversationsCollapsed(store, false);
  assert.equal(store.data.get(CONVERSATIONS_COLLAPSE_STORAGE_KEY), 'false');
  assert.equal(await loadConversationsCollapsed(memoryStore(store.data)), false);
});

test('read and write failures are swallowed', async () => {
  const warn = console.warn; let warned = 0; console.warn = () => { warned++; };
  try {
    assert.equal(await loadConversationsCollapsed(failing), false);
    await saveConversationsCollapsed(failing, true);
    assert.equal(warned, 1);
  } finally { console.warn = warn; }
});
