import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpVaultSearchRepository } from './http-vault-search-repository.ts';

const config = { baseUrl: 'https://example.test/', deviceToken: 'tok', sessionId: 's' };
function recorder(reply: () => Response) {
  const calls: Array<{ url: string; init: RequestInit }> = [];
  const fetcher = (async (url: string, init: RequestInit) => { calls.push({ url, init }); return reply(); }) as unknown as typeof fetch;
  return { calls, fetcher };
}

test('search posts the query with the device token and maps the hits', async () => {
  const { calls, fetcher } = recorder(() => Response.json({ mode: 'hybrid', results: [
    { path: 'Projects/Amadeus.md', title: 'Amadeus', snippet: 'Durum notu', score: 0.9 },
    { path: 'Daily/2026-10-26.md', snippet: 5 },
    { title: 'yolsuz' },
  ] }));
  const result = await createHttpVaultSearchRepository(fetcher).search(config, 'amadeus durum');
  assert.equal(calls[0]?.url, 'https://example.test/gateway/v1/vault/search');
  assert.equal(calls[0]?.init.method, 'POST');
  assert.deepEqual(JSON.parse(String(calls[0]?.init.body)), { q: 'amadeus durum', limit: 10 });
  assert.equal((calls[0]?.init.headers as Record<string, string>).Authorization, 'Bearer tok');
  assert.deepEqual(result, { mode: 'hybrid', hits: [
    { path: 'Projects/Amadeus.md', title: 'Amadeus', snippet: 'Durum notu' },
    { path: 'Daily/2026-10-26.md', title: '2026-10-26', snippet: '' },
  ] });
});

test('keyword mode is kept; any other mode value reads as keyword', async () => {
  const { fetcher } = recorder(() => Response.json({ mode: 'keyword', results: [] }));
  assert.deepEqual(await createHttpVaultSearchRepository(fetcher).search(config, 'x'), { mode: 'keyword', hits: [] });
});

test('a server without the route is asked once, then skipped for the run', async () => {
  const { calls, fetcher } = recorder(() => new Response(null, { status: 404 }));
  const repo = createHttpVaultSearchRepository(fetcher);
  assert.equal(await repo.search(config, 'a'), null);
  assert.equal(await repo.search(config, 'ab'), null);
  assert.equal(calls.length, 1);
});

test('a forbidden device is skipped the same way, but 503 (index not ready) is asked again', async () => {
  const forbidden = recorder(() => new Response(null, { status: 403 }));
  const repo = createHttpVaultSearchRepository(forbidden.fetcher);
  await repo.search(config, 'a');
  await repo.search(config, 'b');
  assert.equal(forbidden.calls.length, 1);
  const notReady = recorder(() => Response.json({ error: 'vault_search_unavailable' }, { status: 503 }));
  const retry = createHttpVaultSearchRepository(notReady.fetcher);
  assert.equal(await retry.search(config, 'a'), null);
  assert.equal(await retry.search(config, 'b'), null);
  assert.equal(notReady.calls.length, 2);
});

test('another failure is an error, and a body without results reads as unavailable', async () => {
  const broken = recorder(() => new Response(null, { status: 500 }));
  await assert.rejects(createHttpVaultSearchRepository(broken.fetcher).search(config, 'a'), /500/);
  const odd = recorder(() => Response.json({ mode: 'keyword' }));
  assert.equal(await createHttpVaultSearchRepository(odd.fetcher).search(config, 'a'), null);
});
