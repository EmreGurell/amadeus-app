import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { isStreamEventAllowed } from '@amadeus/chat-core';
import { createReplayChatTransport, parseNdjsonText } from './replay-chat-transport.ts';

const config = { baseUrl: '', deviceToken: '', sessionId: '' };
const fixture = parseNdjsonText(readFileSync(new URL('../../fixtures/chat/basic-turn.ndjson', import.meta.url), 'utf8'));
async function collect(events: AsyncIterable<unknown>) {
  const result = [];
  for await (const event of events) result.push(event);
  return result;
}
test('synthetic fixture contains allowed events, increasing sequences and matched tool calls', () => {
  let previous = 0;
  for (const event of fixture) {
    assert.equal(isStreamEventAllowed(event.type), true, event.type);
    assert.ok(event.seq !== undefined && event.seq > previous);
    previous = event.seq;
  }
  assert.equal(fixture.find(event => event.type === 'tool_use')?.call_id,
    fixture.find(event => event.type === 'tool_result')?.call_id);
});
test('start replays the first fixture with injected delays between events', async () => {
  const delays: number[] = [];
  const replay = createReplayChatTransport({ fixtures: { first: fixture, second: [] }, delayMs: 5,
    sleep: async ms => { delays.push(ms); } });
  const stream = await replay.start(config, { prompt: '' });
  assert.equal(stream.turnId, 'first');
  assert.deepEqual(await collect(stream.events), fixture);
  assert.deepEqual(delays, Array(fixture.length - 1).fill(5));
});
test('resume replays only events after the cursor', async () => {
  const replay = createReplayChatTransport({ fixtures: { first: fixture } });
  assert.deepEqual(await collect((await replay.resume(config, 'first', 3)).events), fixture.filter(event => event.seq! > 3));
});
test('abort stops replay, including a pending delay', async () => {
  const controller = new AbortController();
  let entered!: () => void;
  const sleeping = new Promise<void>(resolve => { entered = resolve; });
  const replay = createReplayChatTransport({ fixtures: { first: fixture }, delayMs: 1,
    sleep: () => { entered(); return new Promise(() => {}); } });
  const stream = await replay.start(config, { prompt: '' }, controller.signal);
  const pending = collect(stream.events);
  await sleeping;
  controller.abort();
  await assert.rejects(pending, { name: 'AbortError' });
  await assert.rejects(replay.start(config, { prompt: '' }, controller.signal), { name: 'AbortError' });
});
