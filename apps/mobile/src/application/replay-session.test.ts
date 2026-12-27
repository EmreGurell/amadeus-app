import assert from 'node:assert/strict';
import test from 'node:test';
import { ReplaySession } from './replay-session.ts';
import type { HarnessEventsRepository, ReplayCursorStore } from '../domain/repositories.ts';
import type { ConnectionState, ReplayPage } from '../domain/entities.ts';

const config = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_device_secret', sessionId: 'session-1' };

test('full replay pages advance the cursor and continue immediately', async () => {
  const calls: number[] = [];
  const saved: number[] = [];
  const received: number[] = [];
  const events: HarnessEventsRepository = {
    async replay(_config, afterSeq): Promise<ReplayPage> {
      calls.push(afterSeq);
      return calls.length === 1
        ? { events: [{ seq: 42, type: 'assistant.message' }], nextAfterSeq: 42, hasMore: true }
        : { events: [], nextAfterSeq: 42, hasMore: false };
    },
  };
  const cursors: ReplayCursorStore = {
    loadCursor: async () => 40,
    saveCursor: async (_session, cursor) => { saved.push(cursor); },
  };
  const session = new ReplaySession({
    events, cursors,
    onEvents: (incoming) => { received.push(...incoming.map((event) => event.seq)); },
    onState: () => undefined,
  });

  await session.connect(config);
  await waitUntil(() => calls.length === 2);
  session.stop();

  assert.deepEqual(calls, [40, 42]);
  assert.deepEqual(received, [42]);
  assert.deepEqual(saved, [42, 42]);
});

test('a failed event application never advances the durable cursor', async () => {
  const saved: number[] = [];
  const states: ConnectionState[] = [];
  const events: HarnessEventsRepository = {
    async replay(): Promise<ReplayPage> {
      return { events: [{ seq: 9, type: 'turn.completed' }], nextAfterSeq: 9, hasMore: false };
    },
  };
  const cursors: ReplayCursorStore = {
    loadCursor: async () => 8,
    saveCursor: async (_session, cursor) => { saved.push(cursor); },
  };
  const session = new ReplaySession({
    events, cursors,
    onEvents: () => { throw new Error('render failed'); },
    onState: (state) => { states.push(state); },
  });

  await session.connect(config);
  await waitUntil(() => states.includes('retrying'));
  session.stop();

  assert.deepEqual(saved, []);
});

async function waitUntil(predicate: () => boolean): Promise<void> {
  const deadline = Date.now() + 1_000;
  while (!predicate()) {
    if (Date.now() > deadline) throw new Error('condition timed out');
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
}
