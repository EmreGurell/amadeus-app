import assert from 'node:assert/strict';
import test from 'node:test';
import { ApprovalGoneError } from '../domain/errors.ts';
import { ChatConflictError, ChatCursorExpiredError, createHttpChatTransport } from './http-chat-transport.ts';

const config = { baseUrl: 'https://example.com', deviceToken: 'synthetic-device', sessionId: 'synthetic-session' };
const request = { prompt: 'Örnek', agent_id: 'synthetic-agent', model: 'synthetic-model' };
async function collect(events: AsyncIterable<unknown>) {
  const result = [];
  for await (const event of events) result.push(event);
  return result;
}
function transport(response: Response) {
  return createHttpChatTransport({ fetcher: (async () => response) as typeof fetch });
}
test('start sends the request and reads ordered events and turn ID', async () => {
  const controller = new AbortController();
  const fetcher = (async (url: unknown, init?: RequestInit) => {
    assert.equal(url, 'https://example.com/gateway/v1/chat/stream');
    assert.equal(init?.method, 'POST');
    assert.equal(init?.signal, controller.signal);
    const headers = new Headers(init?.headers);
    assert.equal(headers.get('Authorization'), 'Bearer synthetic-device');
    assert.equal(headers.get('Accept'), 'application/x-ndjson');
    assert.equal(headers.get('Content-Type'), 'application/json');
    assert.deepEqual(JSON.parse(String(init?.body)), request);
    return new Response('{"type":"text","seq":1}\n{"type":"done","seq":2}\n', {
      headers: { 'X-Amadeus-Turn-Id': 'synthetic-turn' },
    });
  }) as typeof fetch;
  const stream = await createHttpChatTransport({ fetcher }).start(config, request, controller.signal);
  assert.equal(stream.turnId, 'synthetic-turn');
  assert.deepEqual(await collect(stream.events), [{ type: 'text', seq: 1 }, { type: 'done', seq: 2 }]);
});
test('resume encodes the turn ID and supports a custom prefix', async () => {
  const fetcher = (async (url: unknown, init?: RequestInit) => {
    assert.equal(url, 'https://example.com/custom/chat/turns/turn%2Fid/events?after=7');
    assert.equal(init?.method, 'GET');
    return new Response('');
  }) as typeof fetch;
  const stream = await createHttpChatTransport({ fetcher, basePath: '/custom/' }).resume(config, 'turn/id', 7);
  assert.equal(stream.turnId, undefined);
  assert.deepEqual(await collect(stream.events), []);
});
test('410 is distinguishable and HTTP errors surface message, error or status', async () => {
  await assert.rejects(transport(new Response('{}', { status: 410 })).resume(config, 'turn', 0), ChatCursorExpiredError);
  for (const [body, expected] of [['{"message":"örnek hata"}', /örnek hata/], ['{"error":"gateway hata"}', /gateway hata/], ['invalid', /Sunucu yanıtı: 500/]] as const) {
    await assert.rejects(transport(new Response(body, { status: 500 })).start(config, request), expected);
  }
  await assert.rejects(transport(new Response(null)).start(config, request), /akış gövdesi/);
});
test('abort stops a pending read and releases the stream', async () => {
  let cancelled = false;
  const body = new ReadableStream<Uint8Array>({ cancel() { cancelled = true; } });
  const controller = new AbortController();
  const stream = await transport(new Response(body)).start(config, request, controller.signal);
  const pending = collect(stream.events);
  controller.abort();
  await assert.rejects(pending, { name: 'AbortError' });
  assert.equal(cancelled, true);
  assert.equal(body.locked, false);
});
test('abort prevents buffered events from being emitted', async () => {
  const controller = new AbortController();
  const stream = await transport(new Response('{"type":"text"}\n{"type":"done"}\n')).start(config, request, controller.signal);
  const iterator = stream.events[Symbol.asyncIterator]();
  assert.equal((await iterator.next()).done, false);
  controller.abort();
  await assert.rejects(iterator.next(), { name: 'AbortError' });
});

test('an already-aborted stream cancels and unlocks before reading', async () => {
  let cancelled = false;
  const body = new ReadableStream<Uint8Array>({ cancel() { cancelled = true; } });
  const controller = new AbortController();
  const stream = await transport(new Response(body)).start(config, request, controller.signal);
  controller.abort();
  await assert.rejects(collect(stream.events), { name: 'AbortError' });
  assert.equal(cancelled, true);
  assert.equal(body.locked, false);
});

test('leaving the event loop cancels the underlying stream', async () => {
  let cancelled = false;
  const body = new ReadableStream<Uint8Array>({
    start(controller) { controller.enqueue(new TextEncoder().encode('{"type":"text"}\n')); },
    cancel() { cancelled = true; },
  });
  const stream = await transport(new Response(body)).start(config, request);
  for await (const _event of stream.events) break;
  assert.equal(cancelled, true);
  assert.equal(body.locked, false);
});

test('cancel posts to the turn cancel endpoint with the device token and tolerates 404', async () => {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  const status = [204, 404, 500];
  const transport = createHttpChatTransport({ fetcher: (async (url: string, init?: RequestInit) => {
    calls.push({ url, init });
    return new Response(null, { status: status[calls.length - 1] });
  }) as unknown as typeof fetch });
  const config = { baseUrl: 'https://example.test/', deviceToken: 'tok', sessionId: 's' };
  await transport.cancel(config, 'a/b');
  await transport.cancel(config, 'gone');
  await assert.rejects(transport.cancel(config, 'broken'), /500/);
  assert.equal(calls[0]?.url, 'https://example.test/gateway/v1/chat/turns/a%2Fb/cancel');
  assert.equal(calls[0]?.init?.method, 'POST');
  assert.equal((calls[0]?.init?.headers as Record<string, string>).Authorization, 'Bearer tok');
});

test('409 on start is a distinguishable conflict error', async () => {
  const conflict = transport(new Response(JSON.stringify({ error: 'busy' }), { status: 409 }));
  await assert.rejects(conflict.start(config, request), (error) => error instanceof ChatConflictError && error.message === 'busy');
});

test('decideApproval posts the decision with the device token and surfaces a failure message', async () => {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  let status = 200;
  const t = createHttpChatTransport({ fetcher: (async (url: string, init?: RequestInit) => {
    calls.push({ url, init });
    return status === 200 ? new Response(null, { status: 204 }) : Response.json({ error: 'devices may only answer once or deny' }, { status });
  }) as unknown as typeof fetch });
  await t.decideApproval(config, 'ap/1', 'once');
  assert.equal(calls[0]?.url, 'https://example.com/gateway/v1/harness/approvals/ap%2F1');
  assert.equal(calls[0]?.init?.method, 'POST');
  assert.deepEqual(JSON.parse(String(calls[0]?.init?.body)), { decision: 'once' });
  assert.equal((calls[0]?.init?.headers as Record<string, string>).Authorization, 'Bearer synthetic-device');
  status = 403;
  await assert.rejects(t.decideApproval(config, 'ap1', 'deny'), /devices may only answer/);
});

test('decideApproval reports a gone approval (404) as ApprovalGoneError', async () => {
  const t = createHttpChatTransport({ fetcher: (async () => new Response(null, { status: 404 })) as unknown as typeof fetch });
  await assert.rejects(t.decideApproval(config, 'ap1', 'once'), (error) => error instanceof ApprovalGoneError);
});
