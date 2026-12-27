import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpPushTokenRepository } from './http-push-token-repository.ts';

const CONFIG = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_synthetic', sessionId: 'mobile-d1' };
const ok = (body: unknown) => ({ ok: true, status: 200, json: async () => body }) as Response;

test('PUT sends the token body with the device bearer', async () => {
  const seen: Array<{ url: string; init: RequestInit }> = [];
  const repo = createHttpPushTokenRepository((async (url: string, init: RequestInit) => { seen.push({ url, init }); return ok({ push_enabled: true }); }) as typeof fetch);
  await repo.put(CONFIG, { provider: 'apns', environment: 'sandbox', token: 'ab'.repeat(32) });
  assert.equal(seen[0]!.url, 'https://amadeus.example.com/devices/self/push-token');
  assert.equal(seen[0]!.init.method, 'PUT');
  assert.deepEqual(JSON.parse(String(seen[0]!.init.body)), { provider: 'apns', environment: 'sandbox', token: 'ab'.repeat(32) });
  assert.equal((seen[0]!.init.headers as Record<string, string>).Authorization, 'Bearer amd_synthetic');
});

test('DELETE removes it; a refusing server throws', async () => {
  const seen: RequestInit[] = [];
  await createHttpPushTokenRepository((async (_url: string, init: RequestInit) => { seen.push(init); return ok({ push_enabled: false }); }) as typeof fetch).remove(CONFIG);
  assert.equal(seen[0]!.method, 'DELETE');
  const refusing = createHttpPushTokenRepository((async () => ({ ok: false, status: 403, json: async () => ({ message: 'x' }) }) as Response) as typeof fetch);
  await assert.rejects(() => refusing.remove(CONFIG));
});
