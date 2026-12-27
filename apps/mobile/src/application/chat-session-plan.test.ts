import assert from 'node:assert/strict';
import test from 'node:test';
import type { ChatStreamEvent, ChatTransport } from '../domain/chat-transport.ts';
import { ApprovalGoneError } from '../domain/errors.ts';
import { createChatSession } from './chat-session.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' };
const planTurn: ChatStreamEvent[] = [
  { type: 'approval_request', seq: 1, approval_id: 'p1', tool: 'ExitPlanMode', input: { plan: 'Adımlar' } },
  { type: 'approval_request', seq: 2, approval_id: 'p2', tool: 'ExitPlanMode', input: { plan: 'Adımlar' } },
  { type: 'done', seq: 3 },
];
async function* events(list: ChatStreamEvent[]) { for (const event of list) yield event; }
let counter = 0;
const newId = () => `plan${counter++}`;
const idle = (session: ReturnType<typeof createChatSession>) => new Promise<void>((resolve) => {
  const check = () => { if (!session.getState().streaming) { unsubscribe(); resolve(); } };
  const unsubscribe = session.subscribe(check);
  check();
});
function transportWith(decideApproval: ChatTransport['decideApproval']): ChatTransport {
  return {
    async start() { return { turnId: 'turn1', events: events(planTurn) }; },
    async cancel() {}, decideApproval,
    async resume() { throw new Error('unused'); },
  };
}

test('a plan approval sends its mode and the card records decision and mode; a rejection sends its note', async () => {
  const sent: unknown[] = [];
  const session = createChatSession({ transport: transportWith(async (_cfg, id, decision, answer) => { sent.push([id, decision, answer]); }),
    getConfig: () => config, newId });
  session.send('plan');
  await idle(session);
  await session.decide('p1', 'once', { mode: 'acceptEdits' });
  await session.decide('p2', 'deny', { message: 'Önce testi yaz' });
  const cards = session.getState().transcript.items.filter(i => i.kind === 'approval');
  assert.deepEqual(sent, [['p1', 'once', { mode: 'acceptEdits' }], ['p2', 'deny', { message: 'Önce testi yaz' }]]);
  assert.equal(cards[0]?.decision, 'once');
  assert.equal(cards[0]?.mode, 'acceptEdits');
  assert.equal(cards[1]?.decision, 'deny');
  assert.equal(cards[1]?.mode, undefined);
});

test('a plan answered elsewhere (404) ends as canceled with no mode', async () => {
  const session = createChatSession({ transport: transportWith(async () => { throw new ApprovalGoneError(); }), getConfig: () => config, newId });
  session.send('plan');
  await idle(session);
  await session.decide('p1', 'once', { mode: 'default' });
  const card = session.getState().transcript.items.find(i => i.kind === 'approval');
  assert.equal(card?.decision, 'canceled');
  assert.equal(card?.mode, undefined);
});

test('a failed plan send keeps the card open with the error, so it can be answered again', async () => {
  let fail = true;
  const session = createChatSession({ transport: transportWith(async () => { if (fail) throw new Error('Bağlantı koptu'); }),
    getConfig: () => config, newId });
  session.send('plan');
  await idle(session);
  await session.decide('p1', 'once', { mode: 'default' });
  assert.equal(session.getState().transcript.items.find(i => i.kind === 'approval')?.decision, undefined);
  assert.equal(session.getState().transcript.items.find(i => i.kind === 'approval')?.approvalError, 'Bağlantı koptu');
  fail = false;
  await session.decide('p1', 'once', { mode: 'default' });
  assert.equal(session.getState().transcript.items.find(i => i.kind === 'approval')?.decision, 'once');
});

test('onDecisionSent fires only after a successful send: once and deny yes, gone and failure no', async () => {
  const calls: unknown[] = [];
  let failure: Error | null = new Error('x');
  const session = createChatSession({
    transport: transportWith(async () => { if (failure) throw failure; }),
    getConfig: () => config, newId, onDecisionSent: (sent) => calls.push(sent),
  });
  session.send('plan');
  await idle(session);
  await session.decide('p1', 'once', { mode: 'default' });
  failure = new ApprovalGoneError();
  await session.decide('p1', 'once', { mode: 'default' });
  assert.deepEqual(calls, []);
  failure = null;
  await session.decide('p2', 'once', { mode: 'default' });
  assert.deepEqual(calls, [{ tool: 'ExitPlanMode', decision: 'once' }]);
});
