import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpHarnessEventsRepository } from './http-harness-events-repository.ts';

const config = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_device_secret', sessionId: 'session-1' };

test('replay sends the cursor/limit as query params and maps the page to camelCase', async () => {
  const calls: string[] = [];
  const fetcher = (async (url: string | URL | Request) => {
    calls.push(String(url));
    return response({
      events: [{ seq: 42, type: 'assistant.message', turn_id: 't1' }],
      next_after_seq: 42, has_more: true,
    });
  }) as typeof fetch;

  const page = await createHttpHarnessEventsRepository(fetcher).replay(config, 40, 200);

  assert.match(calls[0] ?? '', /session_id=session-1/);
  assert.match(calls[0] ?? '', /after_seq=40/);
  assert.match(calls[0] ?? '', /limit=200/);
  assert.deepEqual(page, {
    events: [{ seq: 42, type: 'assistant.message', turnId: 't1', payload: undefined }],
    nextAfterSeq: 42, hasMore: true,
  });
});

function response(body: unknown): Response {
  return { ok: true, json: async () => body } as Response;
}
