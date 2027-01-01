import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpAutomationsRepository } from './http-automations-repository.ts';

const config = { baseUrl: 'https://box.test', deviceToken: 'tok', sessionId: 's' };
function recording(body: unknown) {
  const calls: Array<{ url: string; init: RequestInit }> = [];
  const fetcher = (async (url: string, init: RequestInit) => { calls.push({ url, init }); return new Response(JSON.stringify(body)); }) as unknown as typeof fetch;
  return { calls, repo: createHttpAutomationsRepository(fetcher) };
}

test('a rule becomes an automation', async () => {
  const { repo } = recording([{ id: 3, name: 'Özet', enabled: true, prompt: 'p', trigger_config: { type: 'weekly', days: ['fri'], at: '17:00' },
    target_agent_id: null, requested_agent_id: 'yazar', target_brand: null, next_run_at: 'n', last_run_at: null }]);
  assert.deepEqual(await repo.list(config), [{ id: 3, name: 'Özet', enabled: true, expired: false, prompt: 'p',
    trigger: { type: 'weekly', days: ['fri'], at: '17:00' }, agentId: 'yazar', brand: null, nextRunAt: 'n', lastRunAt: null }]);
});

test('the switch sends only the switch, a run its key', async () => {
  const { repo, calls } = recording({});
  await repo.setEnabled(config, 3, false);
  await repo.runNow(config, 3, 'k1');
  assert.equal(calls[0]!.init.method, 'PUT');
  assert.equal(calls[0]!.url, 'https://box.test/rules/3/enabled');
  assert.equal(calls[0]!.init.body, '{"enabled":false}');
  assert.equal(calls[1]!.url, 'https://box.test/rules/3/run');
  assert.equal((calls[1]!.init.headers as Record<string, string>)['Idempotency-Key'], 'k1');
});
