import assert from 'node:assert/strict';
import test from 'node:test';
import type { GatewayMeta } from '@amadeus/chat-core';
import { CAPABILITY_RETRY_MS, CAPABILITY_TTL_MS, createServerResumeCapability } from './server-resume-capability.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' };
const meta = (capabilities: string[]): GatewayMeta => ({ api_version: 1, gateway_version: 'x', capabilities } as unknown as GatewayMeta);

function harness() {
  let clock = 0;
  const answers: Array<GatewayMeta | null | Error> = [];
  let reads = 0;
  const capability = createServerResumeCapability({
    now: () => clock,
    fetchMeta: async () => { reads += 1; const next = answers.shift(); if (next instanceof Error) throw next; return next ?? null; },
  });
  return { capability, answers, reads: () => reads, tick: (ms: number) => { clock += ms; } };
}

test('unknown until asked; a valid yes and a valid no are taken', async () => {
  const h = harness();
  assert.equal(h.capability.known(config), false);
  h.answers.push(meta(['chat.stream']));
  assert.equal(await h.capability.ensure(config), false);
  assert.equal(h.capability.known(config), true);
  h.tick(CAPABILITY_TTL_MS);
  h.answers.push(meta(['chat.stream', 'chat.resume']));
  assert.equal(await h.capability.ensure(config), true);
  assert.equal(h.capability.owns(config), true);
});

test('a yes is kept through a failed or unreadable read, and asked again after 30 s', async () => {
  const h = harness();
  h.answers.push(meta(['chat.resume']));
  await h.capability.ensure(config);
  h.tick(CAPABILITY_TTL_MS);
  h.answers.push(new Error('offline'));
  assert.equal(await h.capability.ensure(config), true);
  h.tick(CAPABILITY_RETRY_MS - 1);
  await h.capability.ensure(config);
  assert.equal(h.reads(), 2);
  h.tick(1);
  h.answers.push(null);
  assert.equal(await h.capability.ensure(config), true);
  assert.equal(h.reads(), 3);
});

test('an unreadable first answer is a no; one request at a time; the compatibility check feeds it', async () => {
  const h = harness();
  h.answers.push(null);
  const [a, b] = await Promise.all([h.capability.ensure(config), h.capability.ensure(config)]);
  assert.deepEqual([a, b, h.reads()], [false, false, 1]);
  let changes = 0;
  h.capability.subscribe(() => { changes += 1; });
  h.capability.note(config, meta(['chat.resume']));
  assert.equal(h.capability.owns(config), true);
  assert.equal(changes, 1);
  assert.equal(await h.capability.ensure(config), true);
  assert.equal(h.reads(), 1);
});
