import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpAgentsRepository } from './http-agents-repository.ts';

const config = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_device_secret', sessionId: 'session-1' };

test('lists agents with the device bearer token', async () => {
  const calls: { url: string; auth: string | null }[] = [];
  const fetcher = (async (url: string | URL | Request, init?: RequestInit) => {
    calls.push({ url: String(url), auth: (init?.headers as Record<string, string> | undefined)?.Authorization ?? null });
    return response([
      { id: 'hera', name: 'Hera', brand: 'ollama', task: 'general' },
      { id: 'zeus', name: 'Zeus', brand: 'claude', task: 'code', engine: 'cli', skill_ids: ['plugin'], avatar_rev: '0123456789abcdef', model: 'opus', approval_mode: 'auto_risky' },
      { id: 'iris', name: 'Iris', brand: 'deepseek', task: 'chat', engine: 'native', model: 'deepseek-reasoner', account_id: 'deepseek-1' },
    ]);
  }) as typeof fetch;

  const agents = await createHttpAgentsRepository(fetcher).list(config);

  assert.equal(calls[0]?.url, 'https://amadeus.example.com/agents');
  assert.equal(calls[0]?.auth, 'Bearer amd_device_secret');
  assert.deepEqual(agents, [
    { id: 'hera', name: 'Hera', brand: 'ollama', task: 'general', engine: null, skillIds: [], avatarRev: null, model: null, accountId: null, approvalMode: null },
    { id: 'zeus', name: 'Zeus', brand: 'claude', task: 'code', engine: 'cli', skillIds: ['plugin'], avatarRev: '0123456789abcdef', model: 'opus', accountId: null, approvalMode: 'auto_risky' },
    { id: 'iris', name: 'Iris', brand: 'deepseek', task: 'chat', engine: 'native', skillIds: [], avatarRev: null, model: 'deepseek-reasoner', accountId: 'deepseek-1', approvalMode: null },
  ]);
});

test('a non-ok response raises with the status code', async () => {
  const fetcher = (async () => ({ ok: false, status: 401, json: async () => ({}) })) as unknown as typeof fetch;
  await assert.rejects(() => createHttpAgentsRepository(fetcher).list(config), /401/);
});

function response(body: unknown): Response {
  return { ok: true, json: async () => body } as Response;
}
