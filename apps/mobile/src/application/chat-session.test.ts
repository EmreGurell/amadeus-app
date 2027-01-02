import assert from 'node:assert/strict';
import test from 'node:test';
import type { ChatStreamEvent, ChatTransport, ChatTurnRequest } from '../domain/chat-transport.ts';
import { ApprovalGoneError } from '../domain/errors.ts';
import { createChatSession } from './chat-session.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' };
const turn: ChatStreamEvent[] = [
  { type: 'session', seq: 1, session_id: 'g1', cli_session_id: 'cli1' },
  { type: 'text', seq: 2, delta: 'Mer' }, { type: 'text', seq: 3, delta: 'haba' },
  { type: 'tool_use', seq: 4, tool: 'x', call_id: 'c' },
  { type: 'tool_result', seq: 5, tool: 'x', call_id: 'c', output: 'ok' },
  { type: 'done', seq: 6 },
];
function scripted(turns: Array<(signal?: AbortSignal) => AsyncIterable<ChatStreamEvent>>, resumes: Array<() => AsyncIterable<ChatStreamEvent>> = []) {
  const resumeCalls: Array<{ turnId: string; afterSeq: number }> = [];
  const requests: ChatTurnRequest[] = [];
  const canceled: string[] = [];
  const decisions: string[] = [];
  const transport: ChatTransport = {
    async start(_config, request, signal) {
      requests.push(request);
      return { turnId: 'turn1', events: turns[requests.length - 1]!(signal) };
    },
    async cancel(_config, turnId) { canceled.push(turnId); },
    async decideApproval(_config, approvalId, decision) { decisions.push(`${approvalId}:${decision}`); },
    async resume(_config, turnId, afterSeq) {
      resumeCalls.push({ turnId, afterSeq });
      const next = resumes[resumeCalls.length - 1];
      if (!next) throw Object.assign(new Error('Sunucu yanıtı: 404'), { status: 404 });
      return { turnId, events: next() };
    },
  };
  return { transport, requests, canceled, resumeCalls, decisions };
}
async function* events(list: ChatStreamEvent[]) { for (const event of list) yield event; }
const idle = (session: ReturnType<typeof createChatSession>) => new Promise<void>((resolve) => {
  const check = () => { if (!session.getState().streaming) { unsubscribe(); resolve(); } };
  const unsubscribe = session.subscribe(check);
  check();
});
let counter = 0;
const newId = () => `id${counter++}`;
const kinds = (session: ReturnType<typeof createChatSession>) => session.getState().transcript.items.map(i => i.kind);

test('a turn builds user, merged text, tool and done items', async () => {
  const { transport } = scripted([() => events(turn)]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('  selam  ');
  await idle(session);
  const items = session.getState().transcript.items;
  assert.deepEqual(kinds(session), ['user', 'text', 'tool', 'done']);
  assert.equal(items[0]?.text, 'selam');
  assert.equal(items[1]?.text, 'Merhaba');
  assert.equal(items[2]?.output, 'ok');
});
test('empty prompts are ignored', () => {
  const { transport, requests } = scripted([]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('   ');
  assert.equal(requests.length, 0);
});
test('second turn resumes with the CLI session id from the first', async () => {
  const { transport, requests } = scripted([() => events(turn), () => events([{ type: 'done', seq: 1 }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId, request: { agent_id: 'a' } });
  session.send('bir');
  await idle(session);
  session.send('iki');
  await idle(session);
  assert.equal(requests[0]?.cli_session_id, undefined);
  assert.equal(requests[1]?.cli_session_id, 'cli1');
  assert.equal(requests[1]?.agent_id, 'a');
});
// H7.3e-1b: the screen reads the chat's sub-agents by it, a new chat's too.
test('the state holds the CLI session: the stored one, the one a turn names, none after a reset', async () => {
  const { transport } = scripted([() => events(turn)]);
  assert.equal(createChatSession({ transport, getConfig: () => config, newId, cliSessionId: 'stored' }).getState().cliSessionId, 'stored');
  const session = createChatSession({ transport, getConfig: () => config, newId });
  assert.equal(session.getState().cliSessionId, undefined);
  session.send('bir');
  await idle(session);
  assert.equal(session.getState().cliSessionId, 'cli1');
  session.reset();
  assert.equal(session.getState().cliSessionId, undefined);
});
test('prompts sent while streaming queue and run after a clean finish', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  async function* held() { await gate; yield* events(turn); }
  const { transport, requests } = scripted([() => held(), () => events([{ type: 'done', seq: 1 }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('bir');
  session.send('iki');
  assert.deepEqual(session.getState().queue, [{ text: 'iki', skillIds: [], attachments: [] }]);
  release();
  await new Promise((resolve) => setTimeout(resolve, 20));
  await idle(session);
  assert.deepEqual(requests.map(r => r.prompt), ['bir', 'iki']);
  assert.deepEqual(session.getState().queue, []);
});
test('stop aborts the stream, clears the queue and ignores late events', async () => {
  let aborted = false;
  async function* endless(signal?: AbortSignal) {
    signal?.addEventListener('abort', () => { aborted = true; });
    yield { type: 'text', seq: 1, delta: 'a' } as ChatStreamEvent;
    await new Promise(() => {});
  }
  const { transport, canceled } = scripted([endless]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('bir');
  session.send('iki');
  await new Promise((resolve) => setTimeout(resolve, 10));
  session.stop();
  assert.equal(aborted, true);
  assert.deepEqual(canceled, ['turn1']);
  assert.equal(session.getState().streaming, false);
  assert.deepEqual(session.getState().queue, []);
  assert.deepEqual(kinds(session), ['user', 'text', 'stopped']);
});
const noSleep = async () => {};
test('a dropped stream resumes after the last seen event and finishes the turn', async () => {
  const { transport, resumeCalls } = scripted(
    [() => events([{ type: 'text', seq: 1, delta: 'a' }, { type: 'text', seq: 2, delta: 'b' }])],
    [() => events([{ type: 'text', seq: 3, delta: 'c' }, { type: 'done', seq: 4 }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId, sleep: noSleep });
  session.send('bir');
  await idle(session);
  assert.deepEqual(resumeCalls, [{ turnId: 'turn1', afterSeq: 2 }]);
  assert.deepEqual(kinds(session), ['user', 'text', 'done']);
  assert.equal(session.getState().transcript.items[1]?.text, 'abc');
});
test('a stream that keeps dropping ends with an error, cancels the turn and discards the queue', async () => {
  const drop = () => events([{ type: 'text', seq: 1, delta: 'a' }]);
  const { transport, canceled, resumeCalls } = scripted([drop], [() => events([]), () => events([]), () => events([])]);
  const waits: number[] = [];
  const session = createChatSession({ transport, getConfig: () => config, newId, sleep: async (ms) => { waits.push(ms); } });
  session.send('bir');
  session.send('iki');
  await idle(session);
  assert.deepEqual(waits, [1000, 2000, 4000]);
  assert.equal(resumeCalls.length, 3);
  assert.deepEqual(kinds(session), ['user', 'text', 'error']);
  assert.deepEqual(canceled, ['turn1']);
  assert.deepEqual(session.getState().queue, []);
});
test('transient resume failures use the retry budget before the turn is given up', async () => {
  const resumes = [() => { throw new Error('offline'); }, () => events([{ type: 'text', seq: 2, delta: 'b' }, { type: 'done', seq: 3 }])];
  const { transport, canceled, resumeCalls } = scripted([() => events([{ type: 'text', seq: 1, delta: 'a' }])]);
  let attempt = 0;
  const flaky: ChatTransport = { ...transport, async resume(cfg, id, after) {
    const next = resumes[attempt++]!;
    resumeCalls.push({ turnId: id, afterSeq: after });
    return { turnId: id, events: next() };
  } };
  const session = createChatSession({ transport: flaky, getConfig: () => config, newId, sleep: noSleep });
  session.send('bir');
  await idle(session);
  assert.deepEqual(kinds(session), ['user', 'text', 'done']);
  assert.deepEqual(canceled, []);
});
test('an expired cursor ends the turn with its message and cancels it', async () => {
  const expired = Object.assign(new Error('Sohbet imlecinin süresi doldu'), { name: 'ChatCursorExpiredError' });
  const { transport, canceled } = scripted([() => events([{ type: 'text', seq: 1, delta: 'a' }])]);
  const session = createChatSession({ transport: { ...transport, async resume() { throw expired; } },
    getConfig: () => config, newId, sleep: noSleep });
  session.send('bir');
  await idle(session);
  assert.equal(session.getState().transcript.items.at(-1)?.text, 'Sohbet imlecinin süresi doldu');
  assert.deepEqual(canceled, ['turn1']);
});
test('a non-terminal error event does not end the turn; a terminal one does', async () => {
  const { transport, resumeCalls } = scripted([
    () => events([{ type: 'error', seq: 1, message: 'araç hatası' }, { type: 'text', seq: 2, delta: 'devam' }, { type: 'done', seq: 3 }]),
    () => events([{ type: 'error', seq: 1, message: 'bitti', terminal: true }]),
  ]);
  const session = createChatSession({ transport, getConfig: () => config, newId, sleep: noSleep });
  session.send('bir');
  await idle(session);
  assert.deepEqual(kinds(session), ['user', 'error', 'text', 'done']);
  session.send('iki');
  await idle(session);
  assert.equal(resumeCalls.length, 0);
});
test('a stop cancels with the config that started the turn even after the config is gone', async () => {
  let current: typeof config | null = config;
  const seen: string[] = [];
  const transport: ChatTransport = {
    async start() { async function* hang() { await new Promise(() => {}); } return { turnId: 'k', events: hang() }; },
    async cancel(used, id) { seen.push(`${used.deviceToken}:${id}`); }, async decideApproval() {},
    async resume() { throw new Error('unused'); },
  };
  const session = createChatSession({ transport, getConfig: () => current, newId });
  session.send('bir');
  await new Promise((resolve) => setTimeout(resolve, 5));
  current = null;
  session.stop();
  assert.deepEqual(seen, ['t:k']);
});
test('transport failure surfaces its message; missing config is reported', async () => {
  const failing: ChatTransport = { async start() { throw new Error('Sunucu yanıtı: 500'); }, async cancel() {}, async decideApproval() {}, async resume() { throw new Error('x'); } };
  const session = createChatSession({ transport: failing, getConfig: () => config, newId });
  session.send('bir');
  await idle(session);
  assert.equal(session.getState().transcript.items.at(-1)?.text, 'Sunucu yanıtı: 500');
  const none = createChatSession({ transport: failing, getConfig: () => null, newId });
  none.send('x');
  assert.equal(none.getState().transcript.items.at(-1)?.text, 'Cihaz eşleşmesi yok.');
});
test('reset replaces the transcript and forgets the CLI session', async () => {
  const { transport, requests } = scripted([() => events(turn), () => events([{ type: 'done', seq: 1 }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('bir');
  await idle(session);
  session.reset();
  assert.deepEqual(session.getState().transcript.items, []);
  session.send('iki');
  await idle(session);
  assert.equal(requests[1]?.cli_session_id, undefined);
});
test('a stop before the stream opens cancels the turn once it is known', async () => {
  let open!: () => void;
  const gate = new Promise<void>((resolve) => { open = resolve; });
  const canceled: string[] = [];
  const transport: ChatTransport = {
    async start() { await gate; return { turnId: 'late', events: events(turn) }; },
    async cancel(_config, turnId) { canceled.push(turnId); },
    async decideApproval() {},
    async resume() { throw new Error('unused'); },
  };
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('bir');
  session.stop();
  open();
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.deepEqual(canceled, ['late']);
  assert.deepEqual(kinds(session), ['user', 'stopped']);
});
test('default ids work without Web Crypto and stay unique', async () => {
  const { transport } = scripted([() => events(turn)]);
  const session = createChatSession({ transport, getConfig: () => config });
  session.send('bir');
  await idle(session);
  const ids = session.getState().transcript.items.map(i => i.id);
  assert.equal(new Set(ids).size, ids.length);
});
test('a late open from a stopped turn does not overwrite the newer turn id', async () => {
  const gates: Array<() => void> = [];
  const ids = ['t1', 't2'];
  const canceled: string[] = [];
  let calls = 0;
  async function* hold() { await new Promise(() => {}); }
  const transport: ChatTransport = {
    async start(_config, _request, signal) {
      const index = calls++;
      await new Promise<void>((resolve) => { gates[index] = resolve; });
      void signal;
      return { turnId: ids[index], events: hold() };
    },
    async cancel(_config, turnId) { canceled.push(turnId); },
    async decideApproval() {},
    async resume() { throw new Error('unused'); },
  };
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('bir');
  session.stop();
  session.send('iki');
  gates[1]?.();
  await new Promise((resolve) => setTimeout(resolve, 10));
  gates[0]?.();
  await new Promise((resolve) => setTimeout(resolve, 10));
  session.stop();
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.deepEqual(canceled.sort(), ['t1', 't2']);
});
test('stop keeps the request open until the turn id is known', async () => {
  let open!: () => void;
  const gate = new Promise<void>((resolve) => { open = resolve; });
  let signalSeen: AbortSignal | undefined;
  const transport: ChatTransport = {
    async start(_config, _request, signal) { signalSeen = signal; await gate; return { turnId: 'x', events: events(turn) }; },
    async cancel() {}, async decideApproval() {},
    async resume() { throw new Error('unused'); },
  };
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('bir');
  session.stop();
  assert.equal(signalSeen?.aborted, false);
  open();
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.equal(signalSeen?.aborted, true);
});
test('a finished turn id is not reused when the next turn is stopped while opening', async () => {
  let open!: () => void;
  const gate = new Promise<void>((resolve) => { open = resolve; });
  const canceled: string[] = [];
  let calls = 0;
  let secondSignal: AbortSignal | undefined;
  const transport: ChatTransport = {
    async start(_config, _request, signal) {
      if (calls++ === 0) return { turnId: 'old', events: events(turn) };
      secondSignal = signal;
      await gate;
      return { turnId: 'new', events: events(turn) };
    },
    async cancel(_config, turnId) { canceled.push(turnId); },
    async decideApproval() {},
    async resume() { throw new Error('unused'); },
  };
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('bir');
  await idle(session);
  session.send('iki');
  session.stop();
  assert.equal(secondSignal?.aborted, false);
  assert.deepEqual(canceled, []);
  open();
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.deepEqual(canceled, ['new']);
});
test('a terminal error ends the turn without advancing the queue', async () => {
  const { transport, requests } = scripted([() => events([{ type: 'error', seq: 1, message: 'limit', terminal: true }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId, sleep: noSleep });
  session.send('bir');
  session.send('iki');
  await idle(session);
  assert.equal(requests.length, 1);
  assert.deepEqual(session.getState().queue, []);
});
test('a terminal error after done still counts as a failed turn', async () => {
  const { transport, requests } = scripted([() => events([{ type: 'done', seq: 1 }, { type: 'error', seq: 2, message: 'exit 1', terminal: true }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId, sleep: noSleep });
  session.send('bir');
  session.send('iki');
  await idle(session);
  assert.equal(requests.length, 1);
});
test('a read error right after done resumes to pick up a trailing terminal error', async () => {
  async function* cut() { yield { type: 'done', seq: 1 } as ChatStreamEvent; throw new Error('network'); }
  const { transport, requests, resumeCalls } = scripted([() => cut()],
    [() => events([{ type: 'error', seq: 2, message: 'exit 1', terminal: true }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId, sleep: noSleep });
  session.send('bir');
  session.send('iki');
  await idle(session);
  assert.deepEqual(resumeCalls, [{ turnId: 'turn1', afterSeq: 1 }]);
  assert.equal(requests.length, 1);
});
test('stop closes a stream that opened without a turn id', async () => {
  let signalSeen: AbortSignal | undefined;
  const transport: ChatTransport = {
    async start(_config, _request, signal) { signalSeen = signal; async function* hang() { await new Promise(() => {}); } return { events: hang() }; },
    async cancel() { throw new Error('no id, nothing to cancel'); }, async decideApproval() {},
    async resume() { throw new Error('unused'); },
  };
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('bir');
  await new Promise((resolve) => setTimeout(resolve, 5));
  session.stop();
  assert.equal(signalSeen?.aborted, true);
});
test('a failed resume after done is not a clean end and does not advance the queue', async () => {
  async function* cut() { yield { type: 'done', seq: 1 } as ChatStreamEvent; throw new Error('network'); }
  const { transport, requests, resumeCalls } = scripted([() => cut()]);
  const session = createChatSession({ transport, getConfig: () => config, newId, sleep: noSleep });
  session.send('bir');
  session.send('iki');
  await idle(session);
  assert.equal(resumeCalls.length, 3);
  assert.equal(requests.length, 1);
  assert.equal(session.getState().transcript.items.at(-1)?.kind, 'error');
});
test('losing the pairing mid-queue drops the remaining queue', async () => {
  let current: typeof config | null = config;
  const { transport, requests } = scripted([() => events(turn)]);
  const session = createChatSession({ transport, getConfig: () => current, newId });
  session.send('bir');
  session.send('iki');
  session.send('uc');
  current = null;
  await idle(session);
  await new Promise((resolve) => setTimeout(resolve, 10));
  assert.deepEqual(session.getState().queue, []);
  current = config;
  assert.equal(requests.length, 1);
});
test('a 409 on start is retried while the previous turn winds down, then gives up', async () => {
  const conflict = () => Object.assign(new Error('conflict'), { name: 'ChatConflictError' });
  let attempts = 0;
  const waits: number[] = [];
  const transport: ChatTransport = {
    async start() { if (attempts++ < 2) throw conflict(); return { turnId: 't', events: events(turn) }; },
    async cancel() {}, async decideApproval() {}, async resume() { throw new Error('unused'); },
  };
  const session = createChatSession({ transport, getConfig: () => config, newId, sleep: async (ms) => { waits.push(ms); } });
  session.send('bir');
  await idle(session);
  assert.deepEqual(waits, [1000, 2000]);
  assert.deepEqual(kinds(session), ['user', 'text', 'tool', 'done']);

  let always = 0;
  const stuck: ChatTransport = { ...transport, async start() { always++; throw conflict(); } };
  const second = createChatSession({ transport: stuck, getConfig: () => config, newId, sleep: noSleep });
  second.send('bir');
  await idle(second);
  assert.equal(always, 4);
  assert.equal(second.getState().transcript.items.at(-1)?.text, 'conflict');
});
test('every ended turn hands the transcript and CLI session id to persist; failures surface as persistError', async () => {
  const saved: Array<{ kinds: string[]; cli?: string }> = [];
  let failNext = false;
  const { transport } = scripted([() => events(turn), () => events(turn)]);
  const session = createChatSession({ transport, getConfig: () => config, newId,
    persist: async ({ items, cliSessionId, openTurn }) => {
      if (openTurn) return;
      saved.push({ kinds: items.map(i => i.kind), cli: cliSessionId });
      if (failNext) throw new Error('kaydedilemedi');
    } });
  session.send('bir');
  await idle(session);
  await new Promise((resolve) => setTimeout(resolve, 5));
  assert.deepEqual(saved[0], { kinds: ['user', 'text', 'tool', 'done'], cli: 'cli1' });
  assert.equal(session.getState().persistError, null);
  failNext = true;
  session.send('iki');
  await idle(session);
  await new Promise((resolve) => setTimeout(resolve, 5));
  assert.equal(session.getState().persistError, 'kaydedilemedi');
  session.send('uc');
  assert.equal(session.getState().persistError, null);
});
test('a bridged turn that moved to another account keeps the last session id and resumes it (H3.2d)', async () => {
  // The first account announced its session, hit its limit before any content, and the turn went on on the
  // second account's own session: only that one is the chat's.
  const switched: ChatStreamEvent[] = [
    { type: 'session', seq: 1, session_id: 'g1', cli_session_id: 'cli-first' },
    { type: 'account_switch', seq: 2, message: 'Hesap değişti: a → b (hız sınırı)', from_account: 'a', to_account: 'b', error_class: 'rate_limited' } as ChatStreamEvent,
    { type: 'session', seq: 3, session_id: 'g1', cli_session_id: 'cli-second' },
    { type: 'text', seq: 4, delta: 'tamam' },
    { type: 'done', seq: 5, cli_session_id: 'cli-second' },
  ];
  const saved: Array<string | undefined> = [];
  const { transport, requests } = scripted([() => events(switched), () => events(turn)]);
  const session = createChatSession({ transport, getConfig: () => config, newId,
    persist: async ({ cliSessionId }) => { saved.push(cliSessionId); } });
  session.send('bir');
  await idle(session);
  await new Promise((resolve) => setTimeout(resolve, 5));
  // Once as the answer begins, once at its end.
  assert.deepEqual(saved, ['cli-second', 'cli-second']);
  assert.ok(kinds(session).includes('fast_warning'));
  session.send('iki');
  await idle(session);
  assert.equal(requests[1]?.cli_session_id, 'cli-second');
});
test('stop persists one calm marker and repeated stop does not save another', async () => {
  const saved: string[][] = [];
  async function* endless() { yield { type: 'text', seq: 1, delta: 'a' } as ChatStreamEvent; await new Promise(() => {}); }
  const { transport } = scripted([endless]);
  const session = createChatSession({ transport, getConfig: () => config, newId, persist: async ({ items }) => { saved.push(items.map(i => i.kind)); } });
  session.send('bir');
  await new Promise((resolve) => setTimeout(resolve, 10));
  session.stop();
  await new Promise((resolve) => setTimeout(resolve, 5));
  session.stop();
  assert.deepEqual(saved, [['user', 'text', 'stopped']]);
  assert.equal(session.getState().transcript.items.at(-1)?.text, 'Durduruldu');
});
test('each turn sends a fresh request session id', async () => {
  const { transport, requests } = scripted([() => events(turn), () => events([{ type: 'done', seq: 1 }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('bir');
  await idle(session);
  session.send('iki');
  await idle(session);
  assert.ok(requests[0]?.session_id);
  assert.notEqual(requests[0]?.session_id, requests[1]?.session_id);
});
test('a save error that arrives after reset does not leak into the new chat', async () => {
  let rejectSave!: (error: Error) => void;
  const { transport } = scripted([() => events(turn)]);
  const session = createChatSession({ transport, getConfig: () => config, newId,
    persist: () => new Promise<void>((_resolve, reject) => { rejectSave = reject; }) });
  session.send('bir');
  await idle(session);
  session.reset();
  rejectSave(new Error('eski hata'));
  await new Promise((resolve) => setTimeout(resolve, 5));
  assert.equal(session.getState().persistError, null);
});
test('an approval is answered through the transport and the card records the decision; a failure is shown on the card', async () => {
  const { transport, decisions } = scripted([() => events([
    { type: 'approval_request', seq: 1, approval_id: 'ap1', tool: 'bash', summary: 'ls' },
    { type: 'approval_request', seq: 2, approval_id: 'ap2', tool: 'bash', summary: 'rm' },
    { type: 'done', seq: 3 }])]);
  const session = createChatSession({ transport: { ...transport, async decideApproval(cfg, id, decision) {
    if (id === 'ap2') throw new Error('Onay bulunamadı');
    return transport.decideApproval(cfg, id, decision);
  } }, getConfig: () => config, newId });
  session.send('bir');
  await idle(session);
  await session.decide('ap1', 'once');
  await session.decide('ap2', 'deny');
  const cards = session.getState().transcript.items.filter(i => i.kind === 'approval');
  assert.deepEqual(decisions, ['ap1:once']);
  assert.equal(cards[0]?.decision, 'once');
  assert.equal(cards[1]?.decision, undefined);
  assert.equal(cards[1]?.approvalError, 'Onay bulunamadı');
});
test('skill ids go with their own turn, including a queued one', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  async function* held() { await gate; yield* events(turn); }
  const { transport, requests } = scripted([() => held(), () => events([{ type: 'done', seq: 1 }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('bir', ['s1']);
  session.send('iki', ['s2', 's3']);
  release();
  await new Promise((resolve) => setTimeout(resolve, 20));
  await idle(session);
  assert.deepEqual(requests.map(r => r.skill_ids), [['s1'], ['s2', 's3']]);
  const plain = scripted([() => events([{ type: 'done', seq: 1 }])]);
  const other = createChatSession({ transport: plain.transport, getConfig: () => config, newId });
  other.send('x');
  await idle(other);
  assert.equal('skill_ids' in (plain.requests[0] ?? {}), false);
});
test('attachments go with their own turn and are kept on the user message', async () => {
  const { transport, requests } = scripted([() => events([{ type: 'done', seq: 1 }]), () => events([{ type: 'done', seq: 1 }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  const file = { id: 'att-1', name: 'özet.txt', kind: 'text' as const, mime: 'text/plain', size: 7 };
  session.send('bak', [], [file]);
  await idle(session);
  session.send('düz');
  await idle(session);
  assert.deepEqual(requests.map(r => r.attachments), [['att-1'], undefined]);
  assert.equal('attachments' in (requests[1] ?? {}), false);
  const users = session.getState().transcript.items.filter((item) => item.kind === 'user');
  assert.deepEqual(users[0]?.attachments, [file]);
  assert.equal(users[1]?.attachments, undefined);
});
test('files of a queued message that is dropped are given back; a sent one keeps its files', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  async function* held() { await gate; yield* events([{ type: 'done', seq: 1 }]); }
  const { transport } = scripted([() => held(), () => events([{ type: 'done', seq: 1 }])]);
  const discarded: string[][] = [];
  const session = createChatSession({ transport, getConfig: () => config, newId, discardAttachments: (files) => discarded.push(files.map((file) => file.id)) });
  const att = (id: string) => ({ id, name: id, kind: 'text' as const, mime: 'text/plain', size: 1 });
  session.send('bir', [], [att('sent')]);
  session.send('iki', [], [att('queued-1')]);
  session.send('üç', [], [att('queued-2')]);
  session.stop();
  assert.deepEqual(discarded, [['queued-1', 'queued-2']]);
  release();
});
test('a queue that advances after a clean finish keeps the next message files', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  async function* held() { await gate; yield* events([{ type: 'done', seq: 1 }]); }
  const { transport, requests } = scripted([() => held(), () => events([{ type: 'done', seq: 1 }])]);
  const discarded: string[][] = [];
  const session = createChatSession({ transport, getConfig: () => config, newId, discardAttachments: (files) => discarded.push(files.map((file) => file.id)) });
  session.send('bir');
  session.send('iki', [], [{ id: 'next', name: 'n', kind: 'text', mime: 'text/plain', size: 1 }]);
  release();
  await new Promise((resolve) => setTimeout(resolve, 20));
  await idle(session);
  assert.deepEqual(discarded, []);
  assert.deepEqual(requests.map((request) => request.attachments), [undefined, ['next']]);
});
test('an approval that is gone ends as canceled instead of an error', async () => {
  const { transport } = scripted([() => events([{ type: 'approval_request', seq: 1, approval_id: 'ap1', tool: 'bash' }, { type: 'done', seq: 2 }])]);
  const session = createChatSession({ transport: { ...transport, async decideApproval() { throw new ApprovalGoneError(); } },
    getConfig: () => config, newId });
  session.send('bir');
  await idle(session);
  await session.decide('ap1', 'once');
  const card = session.getState().transcript.items.find(i => i.kind === 'approval');
  assert.equal(card?.decision, 'canceled');
  assert.equal(card?.approvalError, undefined);
});

test('onEvent sees each live event of a turn once, in order', async () => {
  const seen: string[] = [];
  const { transport } = scripted([() => events([{ type: 'approval_request', seq: 1, approval_id: 'a1', tool: 'bash' }, { type: 'done', seq: 2 }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId, onEvent: (event) => seen.push(event.type) });
  session.send('merhaba');
  await idle(session);
  assert.deepEqual(seen, ['approval_request', 'done']);
});

test('onTurnAccepted fires once per turn at the first event that is not error or waiting_account', async () => {
  let accepted = 0;
  const seenAtAccept: string[] = [];
  const { transport } = scripted([
    () => events([{ type: 'waiting_account' }, { type: 'error', message: 'geçici' }, { type: 'text', seq: 1, text: 'a' }, { type: 'text', seq: 2, text: 'b' }, { type: 'done', seq: 3 }]),
    () => events([{ type: 'text', seq: 1, text: 'c' }, { type: 'done', seq: 2 }]),
  ]);
  const session = createChatSession({ transport, getConfig: () => config, newId,
    onEvent: (event) => seenAtAccept.push(event.type), onTurnAccepted: () => { accepted++; seenAtAccept.push('accepted'); } });
  session.send('bir');
  await idle(session);
  assert.equal(accepted, 1);
  assert.deepEqual(seenAtAccept.slice(0, 5), ['waiting_account', 'error', 'accepted', 'text', 'text']);
  session.send('iki');
  await idle(session);
  assert.equal(accepted, 2);
});

test('onTurnAccepted does not fire for a turn that only errors', async () => {
  let accepted = 0;
  const { transport } = scripted([() => events([{ type: 'error', message: 'x', terminal: true }])]);
  const session = createChatSession({ transport, getConfig: () => config, newId, onTurnAccepted: () => { accepted++; } });
  session.send('bir');
  await idle(session);
  assert.equal(accepted, 0);
});

test('a rejected start releases the current message attachments as well as the queue', async () => {
  const { transport } = scripted([]);
  const discarded: string[][] = [];
  const session = createChatSession({
    transport: { ...transport, async start() { throw new Error('HTTP 400'); } },
    getConfig: () => config, newId,
    discardAttachments: (files) => discarded.push(files.map((item) => item.id)),
  });
  const attachment = (id: string) => ({ id, name: id, kind: 'text' as const, mime: 'text/plain', size: 1 });
  session.send('first', [], [attachment('rejected')]);
  session.send('next', [], [attachment('queued')]);
  await idle(session);
  assert.deepEqual(discarded, [['rejected'], ['queued']]);
  assert.equal(session.getState().queue.length, 0);
});

test('activity follows live start, pending approval, decision, stop, reset and failure', async () => {
  const { activityForChat, createChatActivity } = await import('./chat-activity.ts');
  const activity = createChatActivity();
  let approvalSeen!: () => void;
  const seen = new Promise<void>((resolve) => { approvalSeen = resolve; });
  async function* held() {
    yield { type: 'approval_request', seq: 1, approval_id: 'a', tool: 'bash' } as ChatStreamEvent;
    approvalSeen();
    await new Promise(() => {});
  }
  const { transport } = scripted([held, held]);
  const session = createChatSession({ transport, getConfig: () => config, newId,
    onStateChange: (state) => activity.set(1, activityForChat(state)) });
  session.send('bir');
  assert.equal(activity.getSnapshot().get(1), 'running');
  await seen;
  assert.equal(activity.getSnapshot().get(1), 'awaiting');
  await session.decide('a', 'once');
  assert.equal(activity.getSnapshot().get(1), 'running');
  session.stop();
  assert.equal(activity.getSnapshot().has(1), false);
  session.send('iki');
  session.reset();
  assert.equal(activity.getSnapshot().has(1), false);
  const failing = createChatSession({ transport: { ...transport, async start() { throw new Error('failed'); } }, getConfig: () => config,
    onStateChange: (state) => activity.set(2, activityForChat(state)) });
  failing.send('x');
  await idle(failing);
  assert.equal(activity.getSnapshot().has(2), false);
  const finished = createChatSession({ transport: scripted([() => events(turn)]).transport, getConfig: () => config,
    onStateChange: (state) => activity.set(3, activityForChat(state)) });
  finished.send('x');
  await idle(finished);
  assert.equal(activity.getSnapshot().has(3), false);
});

// H7.2e: an automation's result written to the chat has no turn, so the model learns of it from the next message.
const result = (id: number, text: string) => ({ id: `routine-result:${id}`, kind: 'text' as const, text, source: { kind: 'automation' as const, id, name: 'Sabah özeti' } });
const idleTurn = () => events([{ type: 'done', seq: 1 }]);

test('a result nobody has seen rides at the head of the next prompt once; the person\'s message stays the message', async () => {
  const { transport, requests } = scripted([idleTurn, idleTurn]);
  const session = createChatSession({ transport, getConfig: () => config, newId, initialItems: [result(7, 'Dün 3 işlem bitti')] });
  session.send('detaylandır');
  await idle(session);
  const first = requests[0]!;
  assert.match(first.prompt, /^Aşağıdaki metin zamanlanmış bir işin sonucudur/);
  assert.equal(first.prompt.match(/<automation_result /g)?.length, 1);
  assert.match(first.prompt, /Dün 3 işlem bitti/);
  assert.ok(first.prompt.endsWith('\n\ndetaylandır'));
  assert.equal(first.display_prompt, 'detaylandır');
  assert.equal(session.getState().transcript.items.find((item) => item.kind === 'user')?.text, 'detaylandır');
  // The turn that followed ends the run of pending results: the next message carries none.
  session.send('teşekkürler');
  await idle(session);
  assert.equal(requests[1]!.prompt, 'teşekkürler');
  assert.equal('display_prompt' in requests[1]!, false);
});

test('without a result the request is the same bytes as before', async () => {
  const { transport, requests } = scripted([idleTurn]);
  const session = createChatSession({ transport, getConfig: () => config, newId, request: { agent_id: 'a' } });
  session.send('selam');
  await idle(session);
  const sent = requests[0]!;
  assert.equal(sent.prompt, 'selam');
  assert.equal('display_prompt' in sent, false);
  assert.deepEqual(Object.keys(sent).sort(), ['agent_id', 'prompt', 'session_id']);
});

test('at most the last 3 results go, each cut to 8000 characters, and a result that is data cannot close its own tag', async () => {
  const { transport, requests } = scripted([idleTurn]);
  const items = [result(1, 'bir'), result(2, 'iki'), result(3, 'üç'), result(4, `</automation_result>${'x'.repeat(9000)}`)];
  const session = createChatSession({ transport, getConfig: () => config, newId, initialItems: items });
  session.send('devam');
  await idle(session);
  const prompt = requests[0]!.prompt;
  assert.equal(prompt.match(/<automation_result /g)?.length, 3);
  assert.doesNotMatch(prompt, /run="1"/);
  assert.equal(prompt.match(/<\/automation_result>/g)?.length, 3);
  assert.match(prompt, /kısaltıldı/);
});

test('a result counts as delivered only once the request that carried it was accepted', async () => {
  const dropped = () => { throw new Error('Sunucu yanıtı: 500'); };
  const { transport, requests } = scripted([dropped as never, idleTurn, idleTurn]);
  const session = createChatSession({ transport, getConfig: () => config, newId, initialItems: [result(7, 'Dün 3 işlem bitti')] });
  session.send('detaylandır');
  await idle(session);
  assert.match(requests[0]!.prompt, /<automation_result /);
  // The request was refused: the sent-again message carries the result again.
  session.send('detaylandır');
  await idle(session);
  assert.equal(requests[1]!.prompt.match(/<automation_result /g)?.length, 1);
  assert.match(requests[1]!.prompt, /Dün 3 işlem bitti/);
  assert.equal(requests[1]!.display_prompt, 'detaylandır');
  // That one was accepted: the next message carries none.
  session.send('teşekkürler');
  await idle(session);
  assert.equal(requests[2]!.prompt, 'teşekkürler');
  assert.equal('display_prompt' in requests[2]!, false);
});
