import assert from 'node:assert/strict';
import test, { mock } from 'node:test';
import { findActiveUsageLimit, SERVER_RESUME_PROMPT } from '@amadeus/chat-core';
import type { ChatStreamEvent, ChatTransport, ChatTurnRequest, ChatTurnStream } from '../domain/chat-transport.ts';
import { ATTACH_FIRST_READ_TIMEOUT_MS, createChatSession, NEW_ROW_WAIT_MS, type ChatSession } from './chat-session.ts';
import { config, flush } from './server-resume-test-kit.ts';

const TURN = 'turn-ap-00000000000000c3';

function wire(events: ChatStreamEvent[] = [{ type: 'text', seq: 1, delta: 'x' }, { type: 'done', seq: 2 }], turnId = TURN) {
  const requests: ChatTurnRequest[] = [];
  const transport: ChatTransport = {
    async start(_c, request) { requests.push(request); return { turnId, events: (async function* () { yield* events; })() }; },
    async cancel() {}, async decideApproval() {}, async resume() { throw new Error('no'); },
  };
  return { transport, requests };
}
let n = 0;
const newId = () => `k${n++}-x`;
const ids = (session: ChatSession) => session.getState().transcript.items.map((item) => item.id);

test('with a stored chat the turn carries its conversation id and the user item id as client_message_id', async () => {
  const { transport, requests } = wire();
  let stored: number | null = null;
  const session = createChatSession({ transport, getConfig: () => config, newId,
    conversationId: () => (stored !== null ? `chat-${stored}` : undefined) });
  session.send('ilk');
  await flush();
  assert.equal(requests[0]?.conversation_id, undefined);
  assert.equal(requests[0]?.client_message_id, undefined);
  stored = 42;
  session.send('ikinci');
  await flush();
  const user = session.getState().transcript.items.filter((item) => item.kind === 'user').at(-1)!;
  assert.equal(requests[1]?.conversation_id, 'chat-42');
  assert.equal(requests[1]?.client_message_id, user.id);
  assert.match(requests[1]!.client_message_id!, /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/);
  assert.notEqual(requests[1]?.client_message_id, requests[0]?.session_id);
});

test('auto_resume only when the server owns automatic resume; a resume the person sends asks for none', async () => {
  const { transport, requests } = wire();
  let owns: boolean | undefined;
  const session = createChatSession({ transport, getConfig: () => config, newId, autoResume: () => owns });
  session.send('a');
  await flush();
  owns = true;
  session.send('b');
  await flush();
  session.send(SERVER_RESUME_PROMPT, [], [], { input: { auto_resume: 'continue' } });
  await flush();
  session.send('c', [], [], { input: { auto_resume: 'resend' } });
  await flush();
  assert.equal('auto_resume' in requests[0]!, false);
  assert.equal(requests[1]?.auto_resume, true);
  assert.equal(requests[2]?.auto_resume, false);
  assert.equal(requests[3]?.auto_resume, false);
  for (const request of requests) assert.equal(JSON.stringify(request).toLowerCase().includes('unattended'), false);
  // The person's resume message is marked, so it shows "Otomatik devam" and a limit on it does not chain.
  const resumed = session.getState().transcript.items.find((item) => item.text === SERVER_RESUME_PROMPT);
  assert.deepEqual(resumed?.input, { auto_resume: 'continue' });
});

test('items of a gateway turn are keyed turn:<turn>:<seq>, so a limit card finds its turn', async () => {
  const { transport } = wire([{ type: 'text', seq: 1, delta: 'yarım' },
    { type: 'error', seq: 2, message: 'limit', code: 'usage_limit', terminal: true }]);
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('yaz');
  await flush();
  const items = session.getState().transcript.items;
  assert.deepEqual(items.slice(1).map((item) => item.id), [`turn:${TURN}:1`, `turn:${TURN}:2`]);
  assert.equal(findActiveUsageLimit(items)?.id, `turn:${TURN}:2`);
});

test('a turn id that is not the gateway shape keeps local ids', async () => {
  const { transport } = wire(undefined, 'turn1');
  const session = createChatSession({ transport, getConfig: () => config, newId: () => 'local' });
  session.send('yaz');
  await flush();
  assert.ok(session.getState().transcript.items.every((item) => item.id === 'local'));
});

test('attach is refused while a turn streams and when the opener is already there', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const transport: ChatTransport = {
    async start() { return { turnId: TURN, events: (async function* () { await gate; yield { type: 'done', seq: 1 }; })() }; },
    async cancel() {}, async decideApproval() {},
    async resume(_c, turnId) { return { turnId, events: (async function* () { yield { type: 'done', seq: 1 }; })() }; },
  };
  const opener = { id: 'resume:turn-ap-00000000000000a1', text: SERVER_RESUME_PROMPT, input: { auto_resume: 'continue' } };
  const session = createChatSession({ transport, getConfig: () => config, newId });
  session.send('a');
  await flush();
  assert.equal(await session.attach('turn-ap-00000000000000b2', opener), false);
  assert.equal(session.replaceItems([]), false);
  release();
  await flush();
  assert.equal(await session.attach('turn-ap-00000000000000b2', opener), true);
  await flush();
  assert.equal(await session.attach('turn-ap-00000000000000b2', opener), false);
  assert.equal(session.getState().transcript.items.filter((item) => item.id === opener.id).length, 1);
});

// What a promise has come to after the pending work ran: its value, or 'pending'.
async function now<T>(promise: Promise<T>): Promise<T | 'pending'> {
  let value: T | 'pending' = 'pending';
  void promise.then((answer) => { value = answer; });
  await flush();
  return value;
}

// A server turn whose first read stays open until the test answers it (it ignores its abort signal too).
function openingTurn() {
  let answer!: (stream: ChatTurnStream) => void;
  const canceled: string[] = [];
  const acks: string[] = [];
  const signals: AbortSignal[] = [];
  const transport: ChatTransport = {
    async start() { throw new Error('no'); },
    async cancel(_c, turnId) { canceled.push(turnId); },
    async decideApproval() {},
    resume: (_c, _turnId, _after, signal) => new Promise<ChatTurnStream>((resolve) => {
      answer = resolve;
      if (signal) signals.push(signal);
    }),
    async ack(_c, turnId) { acks.push(turnId); },
  };
  const saved: string[][] = [];
  const session = createChatSession({ transport, getConfig: () => config, newId, initialItems: [{ id: 'u1', kind: 'user', text: 'a' }],
    persist: async (settled) => { saved.push(settled.items.map((item) => item.id)); } });
  const late = () => answer({ turnId: SERVER_TURN, events: (async function* () {
    yield { type: 'text', seq: 1, delta: 'geç' } as ChatStreamEvent;
    yield { type: 'done', seq: 2 } as ChatStreamEvent;
  })() });
  return { session, canceled, acks, saved, signals, late, respond: (stream: ChatTurnStream) => answer(stream) };
}

// A stream that records whether its reader closed it (an answer that came after its read was given up).
function closable() {
  const closed = { value: false };
  const events: AsyncIterable<ChatStreamEvent> = {
    [Symbol.asyncIterator]: () => ({
      next: async () => ({ done: true, value: undefined }),
      return: async () => { closed.value = true; return { done: true, value: undefined }; },
    }),
  };
  return { stream: { turnId: SERVER_TURN, events } as ChatTurnStream, closed };
}

// A clock that counts its pending timers (setTimeout / clearTimeout); `tick` runs the due ones.
function countingClock() {
  const realSet = globalThis.setTimeout;
  const realClear = globalThis.clearTimeout;
  const pending = new Map<number, { at: number; run: () => void }>();
  let now = 0;
  let next = 0;
  globalThis.setTimeout = ((run: () => void, ms = 0) => { const id = ++next; pending.set(id, { at: now + ms, run }); return id; }) as unknown as typeof setTimeout;
  globalThis.clearTimeout = ((id: number) => { pending.delete(id); }) as unknown as typeof clearTimeout;
  return {
    pending: () => pending.size,
    tick(ms: number) {
      now += ms;
      for (const [id, timer] of [...pending]) if (timer.at <= now && pending.has(id)) { pending.delete(id); timer.run(); }
    },
    restore() { globalThis.setTimeout = realSet; globalThis.clearTimeout = realClear; },
  };
}
const SERVER_TURN = 'turn-ap-00000000000000b2';
const OPENER = { id: 'resume:turn-ap-00000000000000a1', text: SERVER_RESUME_PROMPT, input: { auto_resume: 'continue' } };

test('the person\'s stop while the attached turn is still opening cancels it on the gateway, answering attach at once', async () => {
  const { session, canceled, acks, saved, signals, late } = openingTurn();
  const taken = session.attach(SERVER_TURN, OPENER);
  await flush();
  assert.equal(session.getState().streaming, true);
  session.stop();
  assert.deepEqual(canceled, [SERVER_TURN]);
  assert.equal(signals[0]?.aborted, true);
  // The first read never answers, yet attach is settled: the turn was taken over and stopped.
  assert.equal(await now(taken), true);
  assert.equal(session.getState().streaming, false);
  // Stored as stopped (opener + "stopped"), and acknowledged.
  assert.equal(saved.length, 1);
  assert.deepEqual(saved[0]!.slice(0, 2), ['u1', OPENER.id]);
  assert.deepEqual(acks, [SERVER_TURN]);
  late();
  await flush();
  assert.equal(session.getState().transcript.items.some((item) => item.kind === 'done' || item.text === 'geç'), false);
  assert.equal(canceled.length, 1);
  assert.equal(saved.length, 1);
});

test('leaving the chat (detach, reset) while the attached turn is still opening lets it run on the server', async () => {
  for (const leave of ['detach', 'reset'] as const) {
    const { session, canceled, acks, saved, signals, late } = openingTurn();
    const taken = session.attach(SERVER_TURN, OPENER);
    await flush();
    if (leave === 'detach') session.detachWatched(); else session.reset([{ id: 'u1', kind: 'user', text: 'a' }]);
    // Settled at once, as not taken: a later recovery brings the turn in.
    assert.equal(await now(taken), false);
    assert.equal(signals[0]?.aborted, true);
    assert.deepEqual(ids(session), ['u1']);
    assert.equal(session.getState().streaming, false);
    late();
    await flush();
    assert.deepEqual(ids(session), ['u1']);
    assert.deepEqual(canceled, []);
    assert.deepEqual(acks, []);
    assert.deepEqual(saved, []);
  }
});

test('leaving the chat leaves its own turn running: nothing cancelled, the answer arrives and is stored', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const canceled: string[] = [];
  const transport: ChatTransport = {
    async start() { return { turnId: TURN, events: (async function* () {
      yield { type: 'session', seq: 1, session_id: 'g', cli_session_id: 'cli' } as ChatStreamEvent;
      yield { type: 'text', seq: 2, delta: 'x' } as ChatStreamEvent; await gate; yield { type: 'done', seq: 3 } as ChatStreamEvent; })() }; },
    async cancel(_c, turnId) { canceled.push(turnId); }, async decideApproval() {}, async resume() { throw new Error('no'); },
  };
  const saved: Array<{ kinds: string[]; openTurn?: string }> = [];
  const session = createChatSession({ transport, getConfig: () => config, newId,
    persist: async ({ items, openTurn }) => { saved.push({ kinds: items.map((item) => item.kind), openTurn }); } });
  session.send('yaz');
  await flush();
  assert.equal(session.detachWatched(), false);
  // The question is stored as soon as the turn has its first content, without the unfinished answer.
  assert.deepEqual(saved, [{ kinds: ['user'], openTurn: TURN }]);
  release();
  await flush();
  assert.deepEqual(canceled, []);
  assert.deepEqual(saved.slice(1), [{ kinds: ['user', 'text', 'done'], openTurn: undefined }]);
});

test('a phone without a connection keeps trying and never cancels its turn; a refusal ends it', async () => {
  let tries = 0;
  const canceled: string[] = [];
  const waits: number[] = [];
  const transport = (last: () => Promise<ChatTurnStream>): ChatTransport => ({
    async start() { return { turnId: TURN, events: (async function* () { yield { type: 'text', seq: 1, delta: 'x' } as ChatStreamEvent; throw new Error('kesildi'); })() }; },
    async cancel(_c, turnId) { canceled.push(turnId); }, async decideApproval() {},
    async resume() { tries += 1; if (tries < 12) throw new Error('offline'); return last(); },
  });
  const run = async (last: () => Promise<ChatTurnStream>) => {
    tries = 0;
    const session = createChatSession({ transport: transport(last), getConfig: () => config, newId, sleep: async (ms) => { waits.push(ms); } });
    session.send('yaz');
    for (let i = 0; i < 20; i += 1) await flush();
    return session;
  };
  const back = await run(async () => ({ turnId: TURN, events: (async function* () { yield { type: 'done', seq: 2 } as ChatStreamEvent; })() }));
  assert.deepEqual(back.getState().transcript.items.map((item) => item.kind), ['user', 'text', 'done']);
  assert.deepEqual(canceled, []);
  assert.equal(Math.max(...waits), 30_000);
  const gone = await run(async () => { throw Object.assign(new Error('Sunucu yanıtı: 404'), { status: 404 }); });
  assert.equal(gone.getState().streaming, false);
  assert.equal(gone.getState().transcript.items.at(-1)?.kind, 'error');
});

test('a first read with no answer is given up after ATTACH_FIRST_READ_TIMEOUT_MS; the turn is not cancelled', async () => {
  mock.timers.enable({ apis: ['setTimeout'] });
  try {
    const { session, canceled, acks, saved, signals, late } = openingTurn();
    const taken = session.attach(SERVER_TURN, OPENER);
    await flush();
    mock.timers.tick(ATTACH_FIRST_READ_TIMEOUT_MS - 1);
    assert.equal(await now(taken), 'pending');
    assert.equal(session.getState().streaming, true);
    mock.timers.tick(1);
    assert.equal(await now(taken), false);
    assert.equal(signals[0]?.aborted, true);
    assert.deepEqual(ids(session), ['u1']);
    assert.equal(session.getState().streaming, false);
    late();
    await flush();
    assert.deepEqual(ids(session), ['u1']);
    assert.deepEqual(canceled, []);
    assert.deepEqual(acks, []);
    assert.deepEqual(saved, []);
  } finally {
    mock.timers.reset();
  }
});

test('attach resolves false when the first read fails, and the chat is as it was', async () => {
  const transport: ChatTransport = {
    async start() { throw new Error('no'); }, async cancel() {}, async decideApproval() {},
    async resume() { throw new Error('Sunucu yanıtı: 502'); },
  };
  const session = createChatSession({ transport, getConfig: () => config, newId, initialItems: [{ id: 'u1', kind: 'user', text: 'a' }] });
  const opener = { id: 'resume:turn-ap-00000000000000a1', text: SERVER_RESUME_PROMPT, input: { auto_resume: 'continue' } };
  assert.equal(await session.attach('turn-ap-00000000000000b2', opener), false);
  assert.deepEqual(session.getState().transcript.items.map((item) => item.id), ['u1']);
  assert.equal(session.getState().streaming, false);
  // No turn is held any more: a stop now has nothing to cancel.
  session.stop();
});

function newChat(options: { createFails?: boolean } = {}) {
  const requests: ChatTurnRequest[] = [];
  let release!: () => void;
  const firstGate = new Promise<void>((resolve) => { release = resolve; });
  let creating!: () => void;
  const createGate = new Promise<void>((resolve) => { creating = resolve; });
  let turns = 0;
  const transport: ChatTransport = {
    async start(_c, request) {
      requests.push(request);
      const mine = turns++;
      return { turnId: `turn-ap-000000000000000${mine}`, events: (async function* () {
        yield { type: 'session', seq: 1, cli_session_id: 'cli1' } as ChatStreamEvent;
        if (mine === 0) await firstGate;
        yield { type: 'done', seq: 2 } as ChatStreamEvent;
      })() };
    },
    async cancel() {}, async decideApproval() {}, async resume() { throw new Error('no'); },
  };
  let row: number | null = null;
  const session = createChatSession({ transport, getConfig: () => config, newId,
    conversationId: () => (row !== null ? `chat-${row}` : undefined),
    // The new chat's row is created by the first turn's save (the backend answers when the test says).
    persist: async () => {
      if (row !== null) return;
      await createGate;
      if (options.createFails) throw new Error('Sunucu yanıtı: 500');
      row = 42;
    } });
  return { session, requests, finishFirst: release, created: creating };
}

test('a new chat: the queued turn waits for the row the first turn creates, then carries its ids', async () => {
  const { session, requests, finishFirst, created } = newChat();
  session.send('ilk');
  await flush();
  session.send('ikinci');
  finishFirst();
  await flush();
  // The first turn is over, its save is creating the row: the second waits, the chat still counts as busy.
  assert.equal(requests.length, 1);
  assert.equal(session.getState().streaming, true);
  session.send('üçüncü');
  assert.deepEqual(session.getState().queue.map((entry) => entry.text), ['ikinci', 'üçüncü']);
  created();
  await flush();
  assert.equal(requests.length, 3);
  assert.deepEqual(requests.map((request) => request.prompt), ['ilk', 'ikinci', 'üçüncü']);
  assert.equal(requests[0]?.conversation_id, undefined);
  const users = session.getState().transcript.items.filter((item) => item.kind === 'user');
  assert.equal(requests[1]?.conversation_id, 'chat-42');
  assert.equal(requests[1]?.client_message_id, users[1]?.id);
  assert.equal(requests[2]?.conversation_id, 'chat-42');
  assert.equal(requests[2]?.client_message_id, users[2]?.id);
  assert.equal(session.getState().streaming, false);
});

test('a new chat whose row cannot be created still sends the queued turn, without the ids', async () => {
  const { session, requests, finishFirst, created } = newChat({ createFails: true });
  session.send('ilk');
  await flush();
  session.send('ikinci');
  finishFirst();
  await flush();
  created();
  await flush();
  assert.equal(requests.length, 2);
  assert.equal(requests[1]?.prompt, 'ikinci');
  assert.equal(requests[1]?.conversation_id, undefined);
  assert.equal(requests[1]?.client_message_id, undefined);
  assert.equal(session.getState().streaming, false);
});

test('a stop while the queued turn waits for the new row drops the queue, and nothing is sent later', async () => {
  const { session, requests, finishFirst, created } = newChat();
  session.send('ilk');
  await flush();
  session.send('ikinci');
  finishFirst();
  await flush();
  const before = session.getState().transcript.items.length;
  session.stop();
  assert.equal(session.getState().streaming, false);
  assert.deepEqual(session.getState().queue, []);
  // No turn was running: no "stopped" marker is added.
  assert.equal(session.getState().transcript.items.length, before);
  created();
  await flush();
  assert.equal(requests.length, 1);
});

test('a new chat whose row save never answers sends the queued turns after NEW_ROW_WAIT_MS, without the ids, none lost', async () => {
  mock.timers.enable({ apis: ['setTimeout'] });
  try {
    const { session, requests, finishFirst, created } = newChat();
    session.send('ilk');
    await flush();
    session.send('ikinci');
    finishFirst();
    await flush();
    session.send('üçüncü');
    mock.timers.tick(NEW_ROW_WAIT_MS - 1);
    await flush();
    assert.equal(requests.length, 1);
    assert.equal(session.getState().streaming, true);
    mock.timers.tick(1);
    await flush();
    assert.deepEqual(requests.map((request) => request.prompt), ['ilk', 'ikinci']);
    assert.deepEqual(session.getState().queue.map((entry) => entry.text), ['üçüncü']);
    // The second turn's save is still waiting for the row too: the third waits as long, then goes the same way.
    mock.timers.tick(NEW_ROW_WAIT_MS);
    await flush();
    assert.deepEqual(requests.map((request) => request.prompt), ['ilk', 'ikinci', 'üçüncü']);
    assert.equal(requests[1]?.conversation_id, undefined);
    assert.equal(requests[2]?.conversation_id, undefined);
    assert.equal(requests[1]?.client_message_id, undefined);
    assert.deepEqual(session.getState().queue, []);
    assert.equal(session.getState().streaming, false);
    // The save answering late sends nothing again.
    created();
    await flush();
    assert.equal(requests.length, 3);
  } finally {
    mock.timers.reset();
  }
});

test('a first read that never answers, not even to its abort: every way out settles attach and closes a late answer unread', async () => {
  for (const leave of ['timeout', 'stop', 'detach', 'reset'] as const) {
    const clock = countingClock();
    try {
      const { session, respond } = openingTurn();
      const taken = session.attach(SERVER_TURN, OPENER);
      await flush();
      assert.equal(clock.pending(), 1);
      if (leave === 'timeout') clock.tick(ATTACH_FIRST_READ_TIMEOUT_MS);
      else if (leave === 'stop') session.stop();
      else if (leave === 'detach') session.detachWatched();
      else session.reset([{ id: 'u1', kind: 'user', text: 'a' }]);
      // attach() is its worker's own answer: settled means the worker is no longer waiting on the read.
      assert.equal(await now(taken), leave === 'stop', leave);
      assert.equal(clock.pending(), 0, leave);
      const late = closable();
      respond(late.stream);
      await flush();
      assert.equal(late.closed.value, true, leave);
      assert.equal(session.getState().streaming, false);
      assert.equal(session.getState().transcript.items.some((item) => item.text === 'geç'), false);
    } finally {
      clock.restore();
    }
  }
});

test('a first read that answers clears its timeout', async () => {
  const clock = countingClock();
  try {
    const { session, late } = openingTurn();
    const taken = session.attach(SERVER_TURN, OPENER);
    await flush();
    assert.equal(clock.pending(), 1);
    late();
    assert.equal(await now(taken), true);
    assert.equal(clock.pending(), 0);
    assert.equal(session.getState().streaming, false);
  } finally {
    clock.restore();
  }
});

test('the new chat\'s wait for its row leaves no timer after a stop, a reset or the save answering', async () => {
  for (const way of ['stop', 'reset', 'saved'] as const) {
    const clock = countingClock();
    try {
      const { session, requests, finishFirst, created } = newChat();
      session.send('ilk');
      await flush();
      session.send('ikinci');
      finishFirst();
      await flush();
      assert.equal(clock.pending(), 1, way);
      if (way === 'stop') session.stop();
      else if (way === 'reset') session.reset();
      else { created(); await flush(); }
      assert.equal(clock.pending(), 0, way);
      created();
      await flush();
      assert.equal(requests.length, way === 'saved' ? 2 : 1, way);
      assert.equal(clock.pending(), 0, way);
    } finally {
      clock.restore();
    }
  }
});

test('the app going to the background lets a watched server turn go; the chat\'s own turn is left running', async () => {
  // A watched server turn, streaming.
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const canceled: string[] = [];
  const acks: string[] = [];
  const saved: number[] = [];
  const transport: ChatTransport = {
    async start() { return { turnId: TURN, events: (async function* () { yield { type: 'text', seq: 1, delta: 'x' } as ChatStreamEvent; await gate; yield { type: 'done', seq: 2 } as ChatStreamEvent; })() }; },
    async cancel(_c, turnId) { canceled.push(turnId); }, async decideApproval() {},
    async resume(_c, turnId) { return { turnId, events: (async function* () { yield { type: 'text', seq: 1, delta: 'y' } as ChatStreamEvent; await gate; yield { type: 'done', seq: 2 } as ChatStreamEvent; })() }; },
    async ack(_c, turnId) { acks.push(turnId); },
  };
  const watching = createChatSession({ transport, getConfig: () => config, newId, initialItems: [{ id: 'u1', kind: 'user', text: 'a' }],
    persist: async () => { saved.push(1); } });
  assert.equal(await watching.attach(SERVER_TURN, OPENER), true);
  await flush();
  assert.equal(watching.getState().streaming, true);
  assert.equal(watching.detachWatched(), true);
  assert.deepEqual(ids(watching), ['u1']);
  assert.equal(watching.getState().streaming, false);
  // The chat's own turn: nothing happens to it.
  const own = createChatSession({ transport, getConfig: () => config, newId, persist: async () => { saved.push(2); } });
  own.send('yaz');
  await flush();
  assert.equal(own.detachWatched(), false);
  assert.equal(own.getState().streaming, true);
  release();
  await flush();
  assert.deepEqual(canceled, []);
  assert.deepEqual(acks, []);
  // Only the own turn was stored, when it finished.
  assert.deepEqual(saved, [2]);
  assert.deepEqual(ids(watching), ['u1']);
  assert.equal(own.getState().transcript.items.at(-1)?.kind, 'done');
});
