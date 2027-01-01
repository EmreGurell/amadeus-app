import assert from 'node:assert/strict';
import test from 'node:test';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import { createHttpRoomsRepository, mapRoom, mapRoomMessage } from './http-rooms-repository.ts';
import { createHttpSubagentsRepository } from './http-subagents-repository.ts';

const config: MobileConnectionConfig = { baseUrl: 'https://box.test', deviceToken: 'tok', sessionId: 'sess' };

function recordingFetch(body: unknown): { fetcher: typeof fetch; urls: string[]; headers: Array<HeadersInit | undefined> } {
  const urls: string[] = [];
  const headers: Array<HeadersInit | undefined> = [];
  const fetcher = (async (url: string, init?: RequestInit) => {
    urls.push(url);
    headers.push(init?.headers);
    return new Response(JSON.stringify(body), { status: 200 });
  }) as unknown as typeof fetch;
  return { fetcher, urls, headers };
}

test('subagents list goes through the gateway proxy with the CLI session and maps the wire shape', async () => {
  const { fetcher, urls, headers } = recordingFetch({
    room: { id: 'r1' }, root_agent_id: 'root', delivered_seq: 0, pending: [],
    subagents: [{ agent_id: 'rev', session_id: 's1', task: 'Gözden geçir', state: 'working', awaiting_approval: true, active_turn_id: 't', joined_at: 'j', turn_started_at: 'ts', last_message: 'm' },
      { agent_id: 'x', session_id: 's2', state: 'weird' }],
  });
  const snapshot = await createHttpSubagentsRepository(fetcher).list(config, 'cli id/1');
  assert.equal(urls[0], 'https://box.test/gateway/v1/chat/subagents?cli_session_id=cli%20id%2F1');
  assert.deepEqual(headers[0], { Authorization: 'Bearer tok' });
  assert.equal(snapshot.roomId, 'r1');
  assert.equal(snapshot.subagents[0]?.awaitingApproval, true);
  assert.equal(snapshot.subagents[0]?.activeTurnId, 't');
  assert.equal(snapshot.subagents[0]?.queuedTurnId, null);
  assert.equal(snapshot.subagents[1]?.state, 'done');
  assert.equal(snapshot.subagents[1]?.task, '');
});

test('the usage fields the gateway added (H6.1e) do not disturb the parsing', async () => {
  const usage = { turns: 3, input_tokens: 12400, output_tokens: 1800, cache_read_input_tokens: 0, cost_usd: null, cost_estimated: false };
  const { fetcher } = recordingFetch({
    room: { id: 'r1' }, root_agent_id: 'root', delivered_seq: 0, pending: [],
    subagents: [{ agent_id: 'rev', session_id: 's1', task: 'Görev', state: 'done', awaiting_approval: false, joined_at: 'j', last_message: 'm', usage }],
    subagents_usage_total: usage, usage_since: null,
  });
  const snapshot = await createHttpSubagentsRepository(fetcher).list(config, 'c');
  assert.equal(snapshot.roomId, 'r1');
  assert.equal(snapshot.subagents.length, 1);
  assert.equal(snapshot.subagents[0]?.agentId, 'rev');
  assert.equal(snapshot.subagents[0]?.state, 'done');
  assert.equal(snapshot.subagents[0]?.task, 'Görev');
});

test('the workspace field (H6.2b) does not disturb the parsing, present, null, absent or unknown', async () => {
  const base = { session_id: 's', task: 'T', state: 'done', awaiting_approval: false, joined_at: 'j', last_message: 'm' };
  const { fetcher } = recordingFetch({
    room: { id: 'r1' }, root_agent_id: 'root', delivered_seq: 0, pending: [],
    subagents: [
      { ...base, agent_id: 'a', workspace: { branch: 'amadeus/sub-a', state: 'finished', commits_ahead: 2, files_changed: 3, merged: false } },
      { ...base, agent_id: 'b', workspace: { branch: 'x', state: 'weird', commits_ahead: null, files_changed: null, merged: null, commit_error: 'e' } },
      { ...base, agent_id: 'c', workspace: null },
      { ...base, agent_id: 'd' },
    ],
  });
  const snapshot = await createHttpSubagentsRepository(fetcher).list(config, 'c');
  assert.deepEqual(snapshot.subagents.map((s) => [s.agentId, s.state, s.task]), [['a', 'done', 'T'], ['b', 'done', 'T'], ['c', 'done', 'T'], ['d', 'done', 'T']]);
});

test('an empty answer (no room yet) gives no sub-agents', async () => {
  const { fetcher } = recordingFetch({ room: null, subagents: null });
  assert.deepEqual(await createHttpSubagentsRepository(fetcher).list(config, 'c'), { roomId: null, subagents: [] });
});

test('sub-agent events use the backend harness route for that session', async () => {
  const { fetcher, urls } = recordingFetch({ events: [
    { seq: 2, type: 'assistant.message', turn_id: 't', item_id: 'i', payload: { content: 'a' } },
    { seq: 3, type: 'turn.completed', payload: 'bad' },
  ] });
  const events = await createHttpSubagentsRepository(fetcher).events(config, 'sub-1', 1, 200);
  assert.equal(urls[0], 'https://box.test/harness/events?session_id=sub-1&after_seq=1&limit=200');
  assert.deepEqual(events[0], { seq: 2, type: 'assistant.message', turnId: 't', itemId: 'i', payload: { content: 'a' } });
  assert.deepEqual(events[1]?.payload, {});
});

test('room mapping and routes', async () => {
  assert.deepEqual(mapRoom({ id: 'r', participants: [{ agent_id: 'a', running: true }, { agent_id: 'b', left_at: '2026-01-01T00:00:00Z' }], last_message: 'hi' }).participants,
    [{ agentId: 'a', running: true, left: false }, { agentId: 'b', running: false, left: true }]);
  assert.equal(mapRoom({ id: 'r' }).kind, 'group');
  assert.equal(mapRoom({ id: 'r', last_message: 'hi' }).lastMessage, 'hi');
  assert.deepEqual(mapRoomMessage({ seq: 1, agent_id: 'a' }), { seq: 1, agentId: 'a', type: 'message', content: '', mentions: [], createdAt: '' });
  const { fetcher, urls } = recordingFetch({ messages: [{ seq: 1, agent_id: 'a', content: 'x' }] });
  const repo = createHttpRoomsRepository(fetcher);
  assert.equal((await repo.messages(config, 'r 1')).length, 1);
  assert.equal(urls[0], 'https://box.test/gateway/v1/rooms/r%201/messages?limit=500');
});

test('a long room is read page by page to its newest message', async () => {
  const urls: string[] = [];
  const all = Array.from({ length: 501 }, (_, i) => ({ seq: i + 1, agent_id: 'a', content: `m${i + 1}` }));
  const fetcher = (async (url: string) => {
    urls.push(url);
    const after = Number(new URL(url).searchParams.get('after_seq') ?? 0);
    return new Response(JSON.stringify({ messages: all.slice(after, after + 500) }), { status: 200 });
  }) as unknown as typeof fetch;
  const messages = await createHttpRoomsRepository(fetcher).messages(config, 'r');
  assert.equal(messages.at(-1)?.content, 'm501');
  assert.equal(urls.length, 2);
});

test('stopping a sub-agent posts to the room-scoped interrupt route, not the general turn route', async () => {
  const calls: Array<{ url: string; method?: string }> = [];
  const make = (status: number) => (async (url: string, init?: RequestInit) => {
    calls.push({ url, method: init?.method });
    return new Response('{"interrupted":false,"status":"idle"}', { status });
  }) as unknown as typeof fetch;
  await createHttpSubagentsRepository(make(200)).stop(config, 'room/1', 'coder');
  assert.deepEqual(calls[0], { url: 'https://box.test/gateway/v1/rooms/room%2F1/agents/coder/interrupt', method: 'POST' });
  assert.ok(!calls[0].url.includes('/harness/turns/'));
  // Nothing was running: the answer is 200 and is not an error. A refusal or failure is.
  await assert.rejects(createHttpSubagentsRepository(make(404)).stop(config, 'room-1', 'ghost'));
  await assert.rejects(createHttpSubagentsRepository(make(500)).stop(config, 'room-1', 'coder'));
});

test('the chat task board is parsed tolerantly and left out when empty (H6.2d)', async () => {
  const body = { room: null, subagents: [], tasks: [{ id: '1', subject: 'Yaz', status: 'in_progress', activeForm: 'Yazıyor', owner: 'coder', blockedBy: [] },
    { id: '2', subject: 'x', status: 'weird' }, 7] };
  const snapshot = await createHttpSubagentsRepository(recordingFetch(body).fetcher).list(config, 'c');
  assert.equal(snapshot.roomId, null);
  assert.deepEqual(snapshot.tasks, [{ id: '1', subject: 'Yaz', status: 'in_progress', activeForm: 'Yazıyor', owner: 'coder', blockedBy: [] }]);
  for (const tasks of [undefined, [], 'x', null]) {
    const plain = await createHttpSubagentsRepository(recordingFetch({ room: null, subagents: [], tasks }).fetcher).list(config, 'c');
    assert.equal('tasks' in plain, false);
  }
});
