import assert from 'node:assert/strict';
import test from 'node:test';
import type { ChatStreamEvent, ChatTransport, ChatTurnRequest } from '../domain/chat-transport.ts';
import { createChatSession } from './chat-session.ts';

// H3.1f-2: an agent whose provider has no CLI runs its main chat on the gateway's native loop. Its turns stream the
// events below (internal/httpapi/chat_native_turn.go); the mobile chat reads them with no code of its own.

const config = { baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' };
const CLI = '11111111-2222-4333-8444-555555555555';

function scripted(turns: Array<(signal?: AbortSignal) => AsyncIterable<ChatStreamEvent>>) {
  const requests: ChatTurnRequest[] = [];
  const canceled: string[] = [];
  const resumes: number[] = [];
  const transport: ChatTransport = {
    async start(_config, request, signal) {
      requests.push(request);
      return { turnId: `turn${requests.length}`, events: turns[requests.length - 1]!(signal) };
    },
    async cancel(_config, turnId) { canceled.push(turnId); },
    async decideApproval() {},
    async resume(_config, _turnId, afterSeq) { resumes.push(afterSeq); throw new Error('Sunucu yanıtı: 404'); },
  };
  return { transport, requests, canceled, resumes };
}
async function* events(list: ChatStreamEvent[]) { for (const event of list) yield event; }
const idle = (session: ReturnType<typeof createChatSession>) => new Promise<void>((resolve) => {
  const check = () => { if (!session.getState().streaming) { unsubscribe(); resolve(); } };
  const unsubscribe = session.subscribe(check);
  check();
});
let counter = 0;
const newId = () => `n${counter++}`;
const shown = (session: ReturnType<typeof createChatSession>) =>
  session.getState().transcript.items.map((item) => `${item.kind}${item.text ? `:${item.text}` : ''}`);

test('the session event names the chat: the next turn resumes it by that id', async () => {
  const { transport, requests } = scripted([
    () => events([{ type: 'session', seq: 1, session_id: 'chat-1', cli_session_id: CLI }, { type: 'text', seq: 2, delta: 'merhaba' },
      { type: 'done', seq: 3, cli_session_id: CLI }]),
    () => events([{ type: 'session', seq: 1, session_id: 'chat-1', cli_session_id: CLI }, { type: 'done', seq: 2, cli_session_id: CLI }]),
  ]);
  const session = createChatSession({ transport, getConfig: () => config, newId, request: { agent_id: 'router' } });
  session.send('selam');
  await idle(session);
  session.send('devam');
  await idle(session);
  assert.equal(requests[0]?.cli_session_id, undefined);
  assert.equal(requests[1]?.cli_session_id, CLI);
  assert.equal(requests[1]?.agent_id, 'router');
});

test('a request sent again (provider_retry) shows its answer once', async () => {
  const { transport } = scripted([() => events([
    { type: 'session', seq: 1, session_id: 'chat-1', cli_session_id: CLI },
    { type: 'thinking', seq: 2, delta: 'plan' }, { type: 'text', seq: 3, delta: '1, 2' },
    { type: 'provider_retry', seq: 4 },
    { type: 'text', seq: 5, delta: '1, 2, 3' }, { type: 'done', seq: 6, cli_session_id: CLI },
  ])]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('say');
  await idle(session);
  assert.deepEqual(shown(session), ['user:say', 'text:1, 2, 3', 'done']);
});

test('the turn limit (an error, then done) ends the turn once, and the queue goes on', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  async function* limited() {
    yield* events([{ type: 'session', seq: 1, session_id: 'chat-1', cli_session_id: CLI },
      { type: 'tool_use', seq: 2, tool: 'Bash', call_id: 'c1', input: { command: 'ls' } },
      { type: 'tool_result', seq: 3, tool: 'Bash', call_id: 'c1', output: 'a.txt' }]);
    await gate;
    yield* events([{ type: 'error', seq: 4, message: 'tur sınırına ulaşıldı (40) - görev tamamlanmadı' },
      { type: 'done', seq: 5, cli_session_id: CLI }]);
  }
  const { transport, requests, resumes } = scripted([limited, () => events([{ type: 'done', seq: 1, cli_session_id: CLI }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('git');
  session.send('sonra');
  await new Promise((resolve) => setTimeout(resolve, 10));
  release();
  await new Promise((resolve) => setTimeout(resolve, 10));
  await idle(session);
  assert.deepEqual(resumes, []);
  assert.equal(requests.length, 2);
  const kinds = session.getState().transcript.items.map((item) => item.kind);
  assert.deepEqual(kinds.slice(0, 5), ['user', 'tool', 'error', 'done', 'user']);
  assert.equal(kinds.filter((kind) => kind === 'error').length, 1);
});

test('the error that ends a native turn (terminal) ends it: no reconnect, no second error', async () => {
  const { transport, resumes, canceled } = scripted([() => events([
    { type: 'session', seq: 1, session_id: 'chat-1', cli_session_id: CLI },
    { type: 'error', seq: 2, terminal: true, message: 'openai-compat: HTTP 400: bozuk istek' },
  ])]);
  const session = createChatSession({ transport, getConfig: () => config, newId, sleep: async () => {} });
  session.send('selam');
  await idle(session);
  assert.deepEqual(resumes, []);
  assert.deepEqual(canceled, []);
  assert.deepEqual(shown(session), ['user:selam', 'error:openai-compat: HTTP 400: bozuk istek']);
});

test('a stop cancels the native turn and its late events change nothing', async () => {
  async function* running() {
    yield { type: 'session', seq: 1, session_id: 'chat-1', cli_session_id: CLI } as ChatStreamEvent;
    yield { type: 'text', seq: 2, delta: '1, 2' } as ChatStreamEvent;
    await new Promise(() => {});
  }
  const { transport, canceled } = scripted([running]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('say');
  await new Promise((resolve) => setTimeout(resolve, 10));
  session.stop();
  assert.deepEqual(canceled, ['turn1']);
  assert.equal(session.getState().streaming, false);
  assert.deepEqual(shown(session), ['user:say', 'text:1, 2', 'stopped:Durduruldu']);
});
