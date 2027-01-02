import assert from 'node:assert/strict';
import test from 'node:test';
import { createOpenTurns } from './open-turns.ts';

function memory(first: Record<string, string> = {}) {
  const data = new Map(Object.entries(first));
  return { data, get: async (key: string) => data.get(key) ?? null, set: async (key: string, value: string) => { data.set(key, value); }, remove: async (key: string) => { data.delete(key); } };
}

test('an open turn is found again by the next start of the app, until it is stored', async () => {
  const store = memory();
  await createOpenTurns(store, () => 1000).put(7, 'turn-a');
  const next = createOpenTurns(store, () => 2000);
  assert.equal(await next.get(7), 'turn-a');
  await next.remove(7, 'turn-b');
  assert.equal(await next.get(7), 'turn-a');
  await next.remove(7);
  assert.equal(await createOpenTurns(store, () => 2000).get(7), null);
});

test('a turn older than a day and an unreadable store are left out', async () => {
  const store = memory();
  await createOpenTurns(store, () => 0).put(7, 'turn-a');
  assert.equal(await createOpenTurns(store, () => 25 * 3_600_000).get(7), null);
  for (const raw of ['x', 'null', '[1]', '{"7":null}']) assert.equal(await createOpenTurns(memory({ 'amadeus.open-turns': raw })).get(7), null);
});
