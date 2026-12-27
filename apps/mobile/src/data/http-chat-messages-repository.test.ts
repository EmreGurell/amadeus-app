import assert from 'node:assert/strict';
import test from 'node:test';
import { TranscriptConflictError } from '../domain/errors.ts';
import { createHttpChatMessagesRepository } from './http-chat-messages-repository.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };
test('list reads the session transcript with the device token', async () => {
  const wire = [{ id: 'a', kind: 'user', text: 'selam', tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null }];
  const repo = createHttpChatMessagesRepository((async (url: string, init?: RequestInit) => {
    assert.equal(url, 'https://example.test/chat/sessions/12/messages');
    assert.equal((init?.headers as Record<string, string>).Authorization, 'Bearer tok');
    return Response.json(wire);
  }) as unknown as typeof fetch);
  assert.deepEqual(await repo.list(config, 12), wire);
});
test('list surfaces the backend error message', async () => {
  const repo = createHttpChatMessagesRepository((async () => Response.json({ message: 'Sohbet bulunamadı' }, { status: 404 })) as unknown as typeof fetch);
  await assert.rejects(repo.list(config, 1), /Sohbet bulunamadı/);
});

test('snapshot reads count, last id and item ids together and rejects an inconsistent head', async () => {
  const urls: string[] = [];
  const ok = createHttpChatMessagesRepository((async (url: string) => { urls.push(url); return Response.json({ items: [{ id: 'a' }, { id: 'b' }, {}], count: 3, last_id: 41 }); }) as unknown as typeof fetch);
  assert.deepEqual(await ok.snapshot(config, 5), { count: 3, lastId: 41, itemIds: ['a', 'b'] });
  assert.equal(urls[0], 'https://example.test/chat/sessions/5/messages/snapshot');
  const empty = createHttpChatMessagesRepository((async () => Response.json({ count: 0, last_id: null })) as unknown as typeof fetch);
  assert.deepEqual(await empty.snapshot(config, 5), { count: 0, lastId: null, itemIds: [] });
  const bad = createHttpChatMessagesRepository((async () => Response.json({ count: 2, last_id: null })) as unknown as typeof fetch);
  await assert.rejects(bad.snapshot(config, 5), /başlığı okunamadı/);
});
test('append sends a guarded PATCH and maps 409 to a transcript conflict', async () => {
  const sent: { url: string; method?: string; body: unknown }[] = [];
  let status = 200;
  const repo = createHttpChatMessagesRepository((async (url: string, init?: RequestInit) => {
    sent.push({ url, method: init?.method, body: JSON.parse(String(init?.body)) });
    return Response.json(status === 200 ? { status: 'ok', count: 4, last_id: 50 } : { message: 'değişti' }, { status });
  }) as unknown as typeof fetch);
  const item = { kind: 'user', text: 'x', tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null };
  await repo.append(config, 5, { count: 3, lastId: 41 }, [item]);
  assert.equal(sent[0]?.url, 'https://example.test/chat/sessions/5/messages');
  assert.equal(sent[0]?.method, 'PATCH');
  assert.deepEqual(sent[0]?.body, { from_seq: 3, expected_count: 3, expected_last_id: 41, items: [item] });
  status = 409;
  await assert.rejects(repo.append(config, 5, { count: 3, lastId: 41 }, [item]), (error) => error instanceof TranscriptConflictError);
  status = 500;
  await assert.rejects(repo.append(config, 5, { count: 3, lastId: 41 }, [item]), (error) => !(error instanceof TranscriptConflictError));
});
