import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpServerResumesRepository } from './http-server-resumes-repository.ts';

const config = { baseUrl: 'https://example.test/', deviceToken: 'tok', sessionId: 's' };
const LIMIT = 'turn-ap-00000000000000a1';
const intent = { chat_id: 'c', limit_turn_id: LIMIT, status: 'armed', fire_at: '2026-12-02T11:00:00Z', revision: 2,
  client_message_id: `resume:${LIMIT}`, unattended: false, asks_approval: true };

function recorder(answer: (url: string, init: RequestInit) => Response | Promise<Response>) {
  const calls: { url: string; init: RequestInit }[] = [];
  const fetcher = (async (url: string, init: RequestInit) => { calls.push({ url, init }); return answer(url, init); }) as unknown as typeof fetch;
  return { calls, repo: createHttpServerResumesRepository({ fetcher }) };
}
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });

test('list goes through the proxy with the device token and drops malformed entries', async () => {
  const { calls, repo } = recorder(() => json([intent, { nope: 1 }]));
  const list = await repo.list(config);
  assert.equal(calls[0]?.url, 'https://example.test/gateway/v1/chat/resumes');
  assert.equal((calls[0]?.init.headers as Record<string, string>).Authorization, 'Bearer tok');
  assert.deepEqual(list.map((entry) => entry.limitTurnId), [LIMIT]);
  await assert.rejects(recorder(() => json({}, 503)).repo.list(config));
});

test('a change sends exactly enabled and revision; a refusal keeps its code and the intent', async () => {
  const { calls, repo } = recorder(() => json({ error: 'x', code: 'revision_mismatch', resume: { ...intent, revision: 5 } }, 409));
  const sneaky = { enabled: true, revision: 2, unattended: true } as { enabled: boolean; revision: number };
  const answer = await repo.update(config, LIMIT, sneaky);
  assert.equal(calls[0]?.init.method, 'PUT');
  assert.equal(calls[0]?.url, `https://example.test/gateway/v1/chat/resumes/${LIMIT}`);
  assert.equal(calls[0]?.init.body, '{"enabled":true,"revision":2}');
  assert.deepEqual(answer.ok ? null : [answer.status, answer.code, answer.resume?.revision], [409, 'revision_mismatch', 5]);
});

test('cancel is a bodyless DELETE; an unreachable server is status 0', async () => {
  const { calls, repo } = recorder(() => json(intent));
  const answer = await repo.cancel(config, LIMIT);
  assert.equal(calls[0]?.init.method, 'DELETE');
  assert.equal(calls[0]?.init.body, undefined);
  assert.equal(answer.ok, true);
  const offline = recorder(() => { throw new TypeError('Network request failed'); });
  assert.deepEqual(await offline.repo.update(config, LIMIT, { enabled: false, revision: 1 }), { ok: false, status: 0, code: 'unreachable' });
});

test('the turn listing keeps the resume fields and the approval count', async () => {
  const { repo } = recorder(() => json([
    { turn_id: 'turn-ap-00000000000000b2', state: 'running', conversation_id: 'chat-7', auto_resume: 'continue',
      client_message_id: `resume:${LIMIT}`, awaiting_approval: { count: 1, kinds: ['Bash'] } },
    { turn_id: 'turn-ap-1', state: 'done', awaiting_approval: { count: 0, kinds: [] } },
    { state: 'running' },
  ]));
  assert.deepEqual(await repo.turns(config), [
    { turnId: 'turn-ap-00000000000000b2', state: 'running', awaitingApproval: 1, conversationId: 'chat-7', autoResume: 'continue',
      clientMessageId: `resume:${LIMIT}` },
    { turnId: 'turn-ap-1', state: 'done', awaitingApproval: 0 },
  ]);
});
