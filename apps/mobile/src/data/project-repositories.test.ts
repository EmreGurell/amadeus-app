import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpChatProjectsRepository } from './http-chat-projects-repository.ts';
import { createHttpChatSearchRepository } from './http-chat-search-repository.ts';
import { createHttpProjectSourcesRepository } from './http-project-sources-repository.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };
type Call = { url: string; method?: string; body?: unknown; auth?: string };
function recorder(reply: (call: Call) => unknown) {
  const calls: Call[] = [];
  const fetcher = (async (url: string, init?: RequestInit) => {
    const call: Call = { url, method: init?.method, body: init?.body ? JSON.parse(String(init.body)) : undefined,
      auth: (init?.headers as Record<string, string> | undefined)?.Authorization };
    calls.push(call);
    return Response.json(reply(call));
  }) as unknown as typeof fetch;
  return { calls, fetcher };
}
const projectDto = { id: 3, name: 'Amadeus', icon: 'code', color: 'blue', instructions: 'Kısa yaz', repo: { name: 'amadeus', repo_path: '/work/amadeus' },
  created_at: '2026-10-26T10:00:00Z', updated_at: '2026-10-26T11:00:00Z' };

test('projects: list maps fields, create sends the plain folder look, update and remove hit the project route', async () => {
  const { calls, fetcher } = recorder(() => [projectDto]);
  const repo = createHttpChatProjectsRepository(fetcher);
  assert.deepEqual(await repo.list(config), [{ id: 3, name: 'Amadeus', icon: 'code', color: 'blue', instructions: 'Kısa yaz',
    repoName: 'amadeus', repoPath: '/work/amadeus', createdAt: '2026-10-26T10:00:00Z', updatedAt: '2026-10-26T11:00:00Z' }]);
  assert.equal(calls[0]?.auth, 'Bearer tok');
  const one = recorder(() => ({ ...projectDto, instructions: null, repo: null }));
  const created = await createHttpChatProjectsRepository(one.fetcher).create(config, { name: 'Yeni', instructions: 'Talimat' });
  assert.deepEqual(one.calls[0]?.body, { name: 'Yeni', icon: 'folder', color: 'gray', instructions: 'Talimat' });
  assert.equal(created.instructions, '');
  assert.equal(created.repoName, null);
  assert.equal(created.repoPath, null);
  await createHttpChatProjectsRepository(one.fetcher).update(config, 3, { instructions: 'Yeni talimat' });
  assert.equal(one.calls[1]?.url, 'https://example.test/chat-projects/3');
  assert.equal(one.calls[1]?.method, 'PATCH');
  assert.deepEqual(one.calls[1]?.body, { instructions: 'Yeni talimat' });
  const gone = recorder(() => ({ status: 'deleted' }));
  await createHttpChatProjectsRepository(gone.fetcher).remove(config, 3);
  assert.equal(gone.calls[0]?.method, 'DELETE');
});
test('recording activity posts to the project activity route with the device token', async () => {
  const { calls, fetcher } = recorder(() => ({ status: 'ok' }));
  await createHttpChatProjectsRepository(fetcher).recordActivity(config, 3);
  assert.equal(calls[0]?.url, 'https://example.test/chat-projects/3/activity');
  assert.equal(calls[0]?.method, 'POST');
  assert.equal(calls[0]?.auth, 'Bearer tok');
});
test('project sessions carry the stored target and the last message preview', async () => {
  const { calls, fetcher } = recorder(() => [{ id: 9, title: 'Plan', created_at: 'x', parent_session_id: null, chat_project_id: 3,
    agent_id: 'a1', brand: 'claude', cli_session_id: 'cli', last_message_preview: 'Son mesaj' }]);
  const sessions = await createHttpChatProjectsRepository(fetcher).sessions(config, 3);
  assert.equal(calls[0]?.url, 'https://example.test/chat-projects/3/sessions');
  assert.equal(sessions[0]?.lastMessagePreview, 'Son mesaj');
  assert.equal(sessions[0]?.cliSessionId, 'cli');
  assert.equal(sessions[0]?.chatProjectId, 3);
});
test('sources: list, read, add text and link, refresh, remove', async () => {
  const dto = { id: 7, project_id: 3, kind: 'url', title: 'Doc', url: 'https://example.com/a', vault_ref: null, size_bytes: 120,
    status: 'ready', error: null, summary: null, created_at: 'c', content: 'gövde' };
  const { calls, fetcher } = recorder(() => dto);
  const repo = createHttpProjectSourcesRepository(fetcher);
  const added = await repo.addUrl(config, 3, 'https://example.com/a');
  assert.equal(calls[0]?.url, 'https://example.test/chat-projects/3/sources/url');
  assert.deepEqual(calls[0]?.body, { url: 'https://example.com/a' });
  assert.equal(added.content, 'gövde');
  assert.equal(added.summary, '');
  await repo.addText(config, 3, { title: 'Not', text: 'metin' });
  assert.deepEqual(calls[1]?.body, { title: 'Not', text: 'metin' });
  assert.equal((await repo.get(config, 3, 7)).url, 'https://example.com/a');
  await repo.refresh(config, 3, 7);
  assert.equal(calls[3]?.url, 'https://example.test/chat-projects/3/sources/7/refresh');
  assert.equal(calls[3]?.method, 'POST');
  const list = recorder(() => [dto]);
  const [first] = await createHttpProjectSourcesRepository(list.fetcher).list(config, 3);
  assert.equal(first?.status, 'ready');
  assert.equal('content' in (first ?? {}), false);
  const gone = recorder(() => ({ status: 'deleted' }));
  await createHttpProjectSourcesRepository(gone.fetcher).remove(config, 3, 7);
  assert.equal(gone.calls[0]?.method, 'DELETE');
  assert.equal(gone.calls[0]?.url, 'https://example.test/chat-projects/3/sources/7');
});
test('search encodes the query and maps the match', async () => {
  const { calls, fetcher } = recorder(() => [{ id: 4, title: 'Başlık', brand: 'claude', created_at: 'c', agent_id: null, project_id: null,
    last_message_at: 'c', match: { kind: 'message', seq: 2, role: 'assistant', snippet: '…özel öğe…', match_start: 1, match_length: 5 } }]);
  const hits = await createHttpChatSearchRepository(fetcher).search(config, 'özel öğe');
  assert.equal(calls[0]?.url, 'https://example.test/chat/sessions/search?q=%C3%B6zel%20%C3%B6%C4%9Fe&limit=30');
  assert.deepEqual(hits[0], { id: 4, title: 'Başlık', brand: 'claude', createdAt: 'c',
    match: { kind: 'message', role: 'assistant', snippet: '…özel öğe…', matchStart: 1, matchLength: 5 } });
});
