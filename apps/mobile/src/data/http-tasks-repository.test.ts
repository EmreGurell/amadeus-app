import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpTasksRepository } from './http-tasks-repository.ts';

const config = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_device_secret', sessionId: 'session-1' };

const dto = {
  id: 1, prompt: 'test', status: 'running', mode: 'single',
  requested_agent_id: null, assigned_agent_id: 'hera', updated_at: '2026-09-08T00:00:00.000Z',
  output: null, error_message: null, completed_at: null,
};
const task = {
  id: 1, prompt: 'test', status: 'running', mode: 'single',
  requestedAgentId: null, assignedAgentId: 'hera', updatedAt: '2026-09-08T00:00:00.000Z',
  output: null, errorMessage: null, completedAt: null,
};

test('lists tasks and maps snake_case fields to the domain shape', async () => {
  const calls: string[] = [];
  const fetcher = (async (url: string | URL | Request) => {
    calls.push(String(url));
    return response([dto]);
  }) as typeof fetch;

  const tasks = await createHttpTasksRepository(fetcher).list(config);

  assert.equal(calls[0], 'https://amadeus.example.com/tasks');
  assert.deepEqual(tasks, [task]);
});

test('fetches a single task by id', async () => {
  const calls: string[] = [];
  const fetcher = (async (url: string | URL | Request) => {
    calls.push(String(url));
    return response(dto);
  }) as typeof fetch;

  const result = await createHttpTasksRepository(fetcher).get(config, 1);

  assert.equal(calls[0], 'https://amadeus.example.com/tasks/1');
  assert.deepEqual(result, task);
});

test('submits a review with snake_case body and maps the response back', async () => {
  const calls: Array<{ url: string; init: RequestInit }> = [];
  const fetcher = (async (url: string | URL | Request, init?: RequestInit) => {
    calls.push({ url: String(url), init: init! });
    return response({ ...dto, status: 'done', error_message: 'verification_accepted: looks good' });
  }) as typeof fetch;

  const result = await createHttpTasksRepository(fetcher).review(config, 1, {
    accepted: true, evidence: 'looks good', expectedUpdatedAt: '2026-09-08T00:00:00.000Z',
  });

  assert.equal(calls[0]?.url, 'https://amadeus.example.com/tasks/1/review');
  assert.equal(calls[0]?.init.method, 'POST');
  assert.deepEqual(JSON.parse(calls[0]?.init.body as string), {
    accepted: true, evidence: 'looks good', expected_updated_at: '2026-09-08T00:00:00.000Z',
  });
  assert.equal(result.status, 'done');
  assert.equal(result.errorMessage, 'verification_accepted: looks good');
});

function response(body: unknown): Response {
  return { ok: true, json: async () => body } as Response;
}
