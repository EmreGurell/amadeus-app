import assert from 'node:assert/strict';
import test, { beforeEach } from 'node:test';
import {
  closePlanModeAfterApproval, movePlanModeToSession, newDraftScope, planModeAvailable, planModeForTurn, readPlanMode, resetPlanModeMemory, sessionScope,
  subscribePlanMode, unlinkPlanMode, writePlanMode, bindPlanModeStorage, loadPlanMode,
} from './chat-plan-mode.ts';
import type { KeyValueStore } from '../domain/repositories.ts';

beforeEach(resetPlanModeMemory);

test('plan mode is off until chosen, per chat', () => {
  const a = sessionScope(1);
  assert.equal(readPlanMode(a), false);
  writePlanMode(a, true);
  assert.equal(readPlanMode(a), true);
  assert.equal(readPlanMode(sessionScope(2)), false);
  writePlanMode(a, false);
  assert.equal(readPlanMode(a), false);
});

test('only a Claude target offers plan mode, and a turn carries it only when on', () => {
  assert.equal(planModeAvailable('claude'), true);
  for (const brand of ['codex', 'ollama', '']) assert.equal(planModeAvailable(brand), false);
  const scope = newDraftScope();
  assert.equal(planModeForTurn(scope, 'claude'), false);
  writePlanMode(scope, true);
  assert.equal(planModeForTurn(scope, 'claude'), true);
  // A choice made on Claude does not leak into a Codex turn after the target changed.
  assert.equal(planModeForTurn(scope, 'codex'), false);
});

// H3.6g: a native brand's agent (the gateway's native main chat) offers plan mode too; the same brand without an
// agent, and Codex / Ollama agents, do not.
test('a native brand agent offers plan mode, and its turn carries it when on', () => {
  for (const brand of ['openrouter', 'deepseek', 'moonshot', 'lmstudio', 'openai-compat']) {
    assert.equal(planModeAvailable(brand, true), true, brand);
    assert.equal(planModeAvailable(brand), false, brand);
  }
  for (const brand of ['codex', 'ollama', 'copilot', '']) assert.equal(planModeAvailable(brand, true), false, brand);
  assert.equal(planModeAvailable('claude', true), true);
  const scope = newDraftScope();
  writePlanMode(scope, true);
  assert.equal(planModeForTurn(scope, 'openrouter', true), true);
  assert.equal(planModeForTurn(scope, 'openrouter'), false);
  // The card's approval closes it as on Claude.
  closePlanModeAfterApproval(scope, null);
  assert.equal(planModeForTurn(scope, 'openrouter', true), false);
});

test("a draft's choice moves to the chat its first message creates; an off draft leaves the chat alone", () => {
  const draft = newDraftScope();
  writePlanMode(draft, true);
  movePlanModeToSession(draft, 7);
  assert.equal(readPlanMode(sessionScope(7)), true);
  assert.equal(readPlanMode(draft), true);
  const other = newDraftScope();
  movePlanModeToSession(other, 8);
  assert.equal(readPlanMode(sessionScope(8)), false);
});

test('drafts have distinct scopes, so one draft cannot switch another', () => {
  const [a, b] = [newDraftScope(), newDraftScope()];
  assert.notEqual(a, b);
  writePlanMode(a, true);
  assert.equal(readPlanMode(b), false);
});

test('listeners hear a real change only', () => {
  let calls = 0;
  const off = subscribePlanMode(() => { calls++; });
  writePlanMode('s', true); writePlanMode('s', true); writePlanMode('s', false);
  off(); writePlanMode('s', true);
  assert.equal(calls, 2);
});

test('an approved plan closes plan mode in the draft scope and the saved chat it moved to', () => {
  const draft = newDraftScope();
  writePlanMode(draft, true);
  movePlanModeToSession(draft, 7);
  writePlanMode(sessionScope(8), true);
  closePlanModeAfterApproval(draft, 7);
  assert.equal(readPlanMode(draft), false);
  assert.equal(readPlanMode(sessionScope(7)), false);
  assert.equal(readPlanMode(sessionScope(8)), true);
  closePlanModeAfterApproval(sessionScope(8), null);
  assert.equal(readPlanMode(sessionScope(8)), false);
});

// --- Kalıcılık (KeyValueStore portu, bellek içi sahte) ---
const memoryStore = (data = new Map<string, string>()): KeyValueStore & { data: Map<string, string> } => ({
  data,
  get: async (key) => data.get(key) ?? null,
  set: async (key, value) => { data.set(key, value); },
  remove: async (key) => { data.delete(key); },
});
const failingStore: KeyValueStore = {
  get: async () => { throw new Error('read'); }, set: async () => { throw new Error('write'); }, remove: async () => { throw new Error('write'); },
};
const settle = () => new Promise<void>((resolve) => setImmediate(resolve));
// Uygulama yeniden açıldı: bellek sıfırlanır, aynı depo yeniden bağlanır.
const restart = (store: KeyValueStore) => { resetPlanModeMemory(); bindPlanModeStorage(store); };

test("a saved chat's choice survives a restart; off removes the stored key", async () => {
  const store = memoryStore();
  bindPlanModeStorage(store);
  writePlanMode(sessionScope(3), true);
  await settle();
  assert.equal(store.data.get('amadeus.plan-mode.session:3'), '1');
  restart(store);
  assert.equal(readPlanMode(sessionScope(3)), false); // yüklenene kadar kapalı
  let heard = 0; const off = subscribePlanMode(() => { heard++; });
  await loadPlanMode(sessionScope(3));
  off();
  assert.equal(readPlanMode(sessionScope(3)), true);
  assert.equal(heard, 1);
  writePlanMode(sessionScope(3), false);
  await settle();
  assert.equal(store.data.has('amadeus.plan-mode.session:3'), false);
  restart(store);
  await loadPlanMode(sessionScope(3));
  assert.equal(readPlanMode(sessionScope(3)), false);
});

test('a choice made while the stored value is loading wins over it', async () => {
  const store = memoryStore(new Map([['amadeus.plan-mode.session:4', '1']]));
  bindPlanModeStorage(store);
  const loaded = loadPlanMode(sessionScope(4));
  writePlanMode(sessionScope(4), false);
  await loaded; await settle();
  assert.equal(readPlanMode(sessionScope(4)), false);
  assert.equal(store.data.has('amadeus.plan-mode.session:4'), false);
});

test('drafts are never stored; moving to the saved chat writes it', async () => {
  const store = memoryStore();
  bindPlanModeStorage(store);
  const draft = newDraftScope();
  writePlanMode(draft, true);
  await loadPlanMode(draft);
  await settle();
  assert.equal(store.data.size, 0);
  movePlanModeToSession(draft, 9);
  await settle();
  assert.deepEqual([...store.data], [['amadeus.plan-mode.session:9', '1']]);
  restart(store);
  await loadPlanMode(sessionScope(9));
  assert.equal(readPlanMode(sessionScope(9)), true);
  assert.equal(readPlanMode(draft), false);
});

test('switching plan mode off in a new chat after its first turn keeps it off when the saved chat is reopened', async () => {
  const store = memoryStore();
  bindPlanModeStorage(store);
  const draft = newDraftScope();
  writePlanMode(draft, true);
  // First turn sent with plan mode on and saved as chat 10 (use-chat-conversation persist).
  movePlanModeToSession(draft, 10);
  await settle();
  assert.equal(store.data.get('amadeus.plan-mode.session:10'), '1');
  // Still on the new chat screen (draft scope), the person switches plan mode off without approving a plan.
  writePlanMode(draft, false);
  await settle();
  assert.equal(readPlanMode(sessionScope(10)), false);
  assert.equal(store.data.has('amadeus.plan-mode.session:10'), false);
  // Reopened later from the chat list.
  restart(store);
  await loadPlanMode(sessionScope(10));
  assert.equal(readPlanMode(sessionScope(10)), false);
});

test('a later save carries the current value, off included', () => {
  const draft = newDraftScope();
  writePlanMode(draft, true);
  movePlanModeToSession(draft, 11);
  writePlanMode(draft, false);
  writePlanMode(sessionScope(11), true); // drifted some other way
  movePlanModeToSession(draft, 11);
  assert.equal(readPlanMode(sessionScope(11)), false);
  // Toggling the draft back on reaches the saved chat as well.
  writePlanMode(draft, true);
  assert.equal(readPlanMode(sessionScope(11)), true);
});

test('an unlinked draft (its conversation remounted for a new target) no longer writes into the earlier saved chat', () => {
  const draft = newDraftScope();
  writePlanMode(draft, true);
  movePlanModeToSession(draft, 12);
  unlinkPlanMode(draft);
  writePlanMode(draft, false);
  assert.equal(readPlanMode(sessionScope(12)), true);
  // The next conversation's own first save links the draft to its own chat.
  movePlanModeToSession(draft, 13);
  writePlanMode(draft, true);
  assert.equal(readPlanMode(sessionScope(13)), true);
  assert.equal(readPlanMode(sessionScope(12)), true);
});

test('storage failures are swallowed: the choice then lasts in memory', async () => {
  const warn = console.warn; let warned = 0; console.warn = () => { warned++; };
  try {
    bindPlanModeStorage(failingStore);
    await loadPlanMode(sessionScope(5));
    assert.equal(readPlanMode(sessionScope(5)), false);
    writePlanMode(sessionScope(5), true);
    await settle();
    assert.equal(readPlanMode(sessionScope(5)), true);
    assert.equal(warned, 2);
  } finally { console.warn = warn; }
});
