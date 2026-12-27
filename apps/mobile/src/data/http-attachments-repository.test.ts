import assert from 'node:assert/strict';
import test from 'node:test';
import { contentDisposition, createHttpAttachmentsRepository } from './http-attachments-repository.ts';

const config = { baseUrl: 'https://example.test/', deviceToken: 'tok', sessionId: 's' };
interface Call { url: string; init: RequestInit }
function recorder(reply: (call: Call) => Response) {
  const calls: Call[] = [];
  const fetcher = (async (url: string, init: RequestInit) => { const call = { url, init }; calls.push(call); return reply(call); }) as unknown as typeof fetch;
  return { calls, fetcher };
}
const header = (call: Call, name: string) => (call.init.headers as Record<string, string>)[name];

test('capabilities asks by agent, or by brand with model and account', async () => {
  const { calls, fetcher } = recorder(() => Response.json({ image: true, pdf: false, text: true, reason: 'PDF yok' }));
  const repo = createHttpAttachmentsRepository(fetcher);
  assert.deepEqual(await repo.capabilities(config, { agentId: 'a 1' }), { image: true, pdf: false, text: true, reason: 'PDF yok' });
  await repo.capabilities(config, { brand: 'codex', model: 'm1', accountId: 'codex-1' });
  await repo.capabilities(config, { brand: 'claude', accountId: 'ignored-without-model' });
  assert.equal(calls[0]?.url, 'https://example.test/gateway/v1/chat/attachment-capabilities?agent_id=a+1');
  assert.equal(calls[1]?.url, 'https://example.test/gateway/v1/chat/attachment-capabilities?brand=codex&model=m1&account_id=codex-1');
  assert.equal(calls[2]?.url, 'https://example.test/gateway/v1/chat/attachment-capabilities?brand=claude');
  assert.equal(header(calls[0]!, 'Authorization'), 'Bearer tok');
  // H3.6b: an agent's model keys the answer but is not sent (the gateway resolves it; a CLI agent stays agent_id alone).
  await repo.capabilities(config, { agentId: 'a1', agentModel: 'vendor/goren' });
  assert.equal(calls[3]?.url, 'https://example.test/gateway/v1/chat/attachment-capabilities?agent_id=a1');
});

test('upload sends the raw bytes with the mime type and an ASCII filename header', async () => {
  const body = new Blob(['merhaba']);
  const { calls, fetcher } = recorder(() => Response.json({ id: 'att-1', name: 'özet.txt', kind: 'text', mime: 'text/plain', size: 7 }, { status: 201 }));
  const repo = createHttpAttachmentsRepository(fetcher, async (uri) => { assert.equal(uri, 'file:///özet.txt'); return body; });
  const meta = await repo.upload(config, { uri: 'file:///özet.txt', name: 'özet.txt', mimeType: 'text/plain', size: 7 });
  assert.deepEqual(meta, { id: 'att-1', name: 'özet.txt', kind: 'text', mime: 'text/plain', size: 7 });
  assert.equal(calls[0]?.url, 'https://example.test/gateway/v1/attachments');
  assert.equal(calls[0]?.init.method, 'POST');
  assert.equal(calls[0]?.init.body, body);
  assert.equal(header(calls[0]!, 'Content-Type'), 'text/plain');
  assert.equal(header(calls[0]!, 'Content-Disposition'), "attachment; filename*=UTF-8''%C3%B6zet.txt");
});

test('upload surfaces the gateway error text and the status', async () => {
  const { fetcher } = recorder(() => Response.json({ error: 'attachment exceeds the 20 MB limit' }, { status: 413 }));
  const repo = createHttpAttachmentsRepository(fetcher, async () => new Blob(['x']));
  await assert.rejects(repo.upload(config, { uri: 'file:///a', name: 'a', mimeType: '', size: 1 }),
    (error: Error & { status?: number }) => error.status === 413 && /20 MB/.test(error.message));
});

test('discard deletes each file, skips an empty list and tolerates 404 and 409', async () => {
  const statuses = [404, 409];
  const { calls, fetcher } = recorder(() => new Response(null, { status: statuses.shift() ?? 204 }));
  const repo = createHttpAttachmentsRepository(fetcher);
  await repo.discard(config, []);
  assert.equal(calls.length, 0);
  await repo.discard(config, ['a', 'b/c', 'd']);
  assert.deepEqual(calls.map((call) => [call.init.method, call.url]), [
    ['DELETE', 'https://example.test/gateway/v1/attachments/a'],
    ['DELETE', 'https://example.test/gateway/v1/attachments/b%2Fc'],
    ['DELETE', 'https://example.test/gateway/v1/attachments/d'],
  ]);
  const failing = recorder(() => new Response(null, { status: 500 }));
  await assert.rejects(createHttpAttachmentsRepository(failing.fetcher).discard(config, ['a']));
});

test('contentDisposition keeps the header ASCII', () => {
  assert.equal(contentDisposition('Rapor özet.pdf'), "attachment; filename*=UTF-8''Rapor%20%C3%B6zet.pdf");
  assert.equal(contentDisposition("a'(b)*.txt"), "attachment; filename*=UTF-8''a%27%28b%29%2A.txt");
});
