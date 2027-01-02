import assert from 'node:assert/strict';
import test from 'node:test';
import { NotAllowedError } from '../domain/errors.ts';
import { createHttpChatTransport } from './http-chat-transport.ts';

const config = { baseUrl: 'https://example.com', deviceToken: 'synthetic-device', sessionId: 's' };
// Answers in order; remembers what was asked.
function server(...answers: [number, unknown][]) {
  const seen: { url: string; method?: string; body?: unknown }[] = [];
  const fetcher = (async (url: unknown, init?: RequestInit) => {
    seen.push({ url: String(url), method: init?.method, ...(init?.body ? { body: JSON.parse(String(init.body)) } : {}) });
    const [status, body] = answers.shift()!;
    return new Response(JSON.stringify(body), { status });
  }) as typeof fetch;
  return { seen, transport: createHttpChatTransport({ fetcher }) };
}

test('a turn an older Amadeus refuses for its mode starts again asking every time', async () => {
  const { seen, transport } = server([403, { message: 'no' }], [200, {}]);
  await transport.start(config, { prompt: 'x', approval_mode: 'full_auto' });
  assert.deepEqual(seen.map((call) => call.body), [{ prompt: 'x', approval_mode: 'full_auto' }, { prompt: 'x', approval_mode: 'ask' }]);
});

test('a refusal that is not about the mode stays one', async () => {
  const asking = server([403, { message: 'başka bir neden' }]);
  await assert.rejects(asking.transport.start(config, { prompt: 'x', approval_mode: 'ask' }), /başka bir neden/);
  assert.equal(asking.seen.length, 1);
  const failing = server([500, { message: 'bozuk' }]);
  await assert.rejects(failing.transport.start(config, { prompt: 'x', approval_mode: 'full_auto' }), /bozuk/);
  assert.equal(failing.seen.length, 1);
});

test('a lasting yes carries nothing else; an older Amadeus is named as the reason it cannot be given', async () => {
  const { seen, transport } = server([200, {}], [403, { message: 'devices may only answer once or deny' }]);
  await transport.decideApproval(config, 'ap', 'always', { mode: 'default', message: 'x' });
  assert.deepEqual(seen[0]!.body, { decision: 'always' });
  await assert.rejects(transport.decideApproval(config, 'ap', 'always'), /eski sürüm/);
});

test('the mode of a running chat is set under the id the gateway knows it by', async () => {
  const { seen, transport } = server([200, { session_id: 'chat-stream:1' }], [200, { applied: true }]);
  await transport.setApprovalMode!(config, 'cli/1', 'auto_risky');
  assert.deepEqual(seen, [
    { url: 'https://example.com/gateway/v1/chat/approval-mode?cli_session_id=cli%2F1', method: 'GET' },
    { url: 'https://example.com/gateway/v1/chat/approval-mode', method: 'POST', body: { session_id: 'chat-stream:1', mode: 'auto_risky' } },
  ]);
});

test('a chat the gateway does not know has nothing to change; a refusal throws', async () => {
  const unknown = server([200, { session_id: '' }]);
  await unknown.transport.setApprovalMode!(config, 'c', 'ask');
  assert.equal(unknown.seen.length, 1);
  await assert.rejects(server([403, {}]).transport.setApprovalMode!(config, 'c', 'ask'), NotAllowedError);
});
