import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpChatLibraryRepository } from './http-chat-library-repository.ts';

const config = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_device_secret', sessionId: 'session-1' };

function recordingFetcher(body: unknown) {
  const calls: { url: string; auth: string | null }[] = [];
  const fetcher = (async (url: string | URL | Request, init?: RequestInit) => {
    calls.push({ url: String(url), auth: (init?.headers as Record<string, string> | undefined)?.Authorization ?? null });
    return { ok: true, json: async () => body } as Response;
  }) as typeof fetch;
  return { calls, fetcher };
}

test('lists chat sessions with the device bearer token and maps the wire fields', async () => {
  const { calls, fetcher } = recordingFetcher([
    { id: 7, title: 'Plan', created_at: '2026-10-24T10:00:00Z', chat_project_id: 3, parent_session_id: null, brand: 'codex', model: 'x' },
    { id: 8, title: 'Dal', created_at: '2026-10-24T11:00:00Z', parent_session_id: 7 },
  ]);

  const sessions = await createHttpChatLibraryRepository(fetcher).sessions(config);

  assert.equal(calls[0]?.url, 'https://amadeus.example.com/chat/sessions');
  assert.equal(calls[0]?.auth, 'Bearer amd_device_secret');
  const defaults = { lastActivityAt: null, agentId: null, brand: '', accountId: null, effort: null, fast: false, cliSessionId: '', projectId: null, adhocWorkdir: null, archivedAt: null, approvalMode: null };
  assert.deepEqual(sessions, [
    { id: 7, title: 'Plan', createdAt: '2026-10-24T10:00:00Z', chatProjectId: 3, parentSessionId: null, ...defaults, brand: 'codex', model: 'x' },
    { id: 8, title: 'Dal', createdAt: '2026-10-24T11:00:00Z', chatProjectId: null, parentSessionId: 7, ...defaults, model: null },
  ]);
});

test('lists chat projects', async () => {
  const { calls, fetcher } = recordingFetcher([{ id: 3, name: 'Amadeus', icon: 'code', color: 'blue', instructions: '' }]);

  const projects = await createHttpChatLibraryRepository(fetcher).projects(config);

  assert.equal(calls[0]?.url, 'https://amadeus.example.com/chat-projects');
  assert.deepEqual(projects, [{ id: 3, name: 'Amadeus' }]);
});

test('a non-ok response raises with the status code', async () => {
  const fetcher = (async () => ({ ok: false, status: 403, json: async () => ({}) })) as unknown as typeof fetch;
  await assert.rejects(() => createHttpChatLibraryRepository(fetcher).sessions(config), /403/);
});

test('createSession posts an agent-targeted row and maps the stored row back', async () => {
  const seen: { url: string; method?: string; body?: unknown }[] = [];
  const fetcher = (async (url: string, init?: RequestInit) => {
    seen.push({ url, method: init?.method, body: JSON.parse(String(init?.body)) });
    return { ok: true, json: async () => ({ id: 9, title: 'Selam', created_at: '2026-10-26T10:00:00Z', parent_session_id: null,
      agent_id: 'a1', brand: 'claude', cli_session_id: 'cli-1', fast: null }) } as Response;
  }) as unknown as typeof fetch;
  const record = await createHttpChatLibraryRepository(fetcher).createSession(config,
    { agentId: 'a1', brand: 'claude', cliSessionId: 'cli-1', title: 'Selam' });
  assert.equal(seen[0]?.url, 'https://amadeus.example.com/chat/sessions');
  assert.equal(seen[0]?.method, 'POST');
  assert.deepEqual(seen[0]?.body, { agent_id: 'a1', brand: 'claude', cli_session_id: 'cli-1', title: 'Selam',
    project_id: null, adhoc_workdir: null, parent_session_id: null });
  assert.equal(record.id, 9);
  assert.equal(record.agentId, 'a1');
  assert.equal(record.cliSessionId, 'cli-1');
  assert.equal(record.fast, false);
});

test('repoPath resolves a repository project to its checkout folder', async () => {
  const { calls, fetcher } = recordingFetcher([{ id: 4, repo_path: '/work/a' }, { id: 5, repo_path: null }]);
  const repo = createHttpChatLibraryRepository(fetcher);
  assert.equal(await repo.repoPath(config, 4), '/work/a');
  assert.equal(await repo.repoPath(config, 5), null);
  assert.equal(await repo.repoPath(config, 9), null);
  assert.equal(calls[0]?.url, 'https://amadeus.example.com/projects');
});

test('createSession sends chat_project_id only for a chat started inside a project', async () => {
  const bodies: unknown[] = [];
  const fetcher = (async (_url: string, init?: RequestInit) => {
    bodies.push(JSON.parse(String(init?.body)));
    return { ok: true, json: async () => ({ id: 9, title: 'x', created_at: '', parent_session_id: null, brand: 'claude', cli_session_id: 'c', chat_project_id: 4 }) } as Response;
  }) as unknown as typeof fetch;
  const repo = createHttpChatLibraryRepository(fetcher);
  const record = await repo.createSession(config, { agentId: 'a1', brand: 'claude', cliSessionId: 'c', title: 'x', chatProjectId: 4 });
  await repo.createSession(config, { agentId: 'a1', brand: 'claude', cliSessionId: 'c', title: 'x' });
  assert.equal((bodies[0] as { chat_project_id?: number }).chat_project_id, 4);
  assert.equal('chat_project_id' in (bodies[1] as object), false);
  assert.equal(record.chatProjectId, 4);
});

test('a change sends only what changed; deleting names the chat', async () => {
  const seen: unknown[] = [];
  const fetcher = (async (url: string, init?: RequestInit) => {
    seen.push([init?.method, url.replace(config.baseUrl, ''), init?.body ? JSON.parse(String(init.body)) : null]);
    return { ok: true, json: async () => ({}) } as Response;
  }) as unknown as typeof fetch;
  const repo = createHttpChatLibraryRepository(fetcher);
  await repo.updateSession(config, 4, { archived: false });
  await repo.updateSession(config, 4, { chatProjectId: null });
  await repo.updateSession(config, 4, { approvalMode: 'full_auto' });
  await repo.removeSession(config, 4);
  assert.deepEqual(seen, [['PATCH', '/chat/sessions/4', { archived: false }], ['PATCH', '/chat/sessions/4', { chat_project_id: null }],
    ['PATCH', '/chat/sessions/4', { approval_mode: 'full_auto' }], ['DELETE', '/chat/sessions/4', null]]);
});
