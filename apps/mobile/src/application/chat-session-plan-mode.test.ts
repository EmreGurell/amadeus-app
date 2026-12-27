import assert from 'node:assert/strict';
import test from 'node:test';
import type { ChatStreamEvent, ChatTransport, ChatTurnRequest } from '../domain/chat-transport.ts';
import { createChatSession } from './chat-session.ts';
import { requestForAgent } from './chat-request.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' };
async function* done(): AsyncGenerator<ChatStreamEvent> { yield { type: 'done', seq: 1 }; }
let counter = 0;
const newId = () => `pm${counter++}`;
const idle = (session: ReturnType<typeof createChatSession>) => new Promise<void>((resolve) => {
  const check = () => { if (!session.getState().streaming) { unsubscribe(); resolve(); } };
  const unsubscribe = session.subscribe(check);
  check();
});
function recording(sent: ChatTurnRequest[]): ChatTransport {
  return {
    async start(_config, request) { sent.push(request); return { turnId: 't', events: done() }; },
    async cancel() {}, async decideApproval() {}, async resume() { throw new Error('unused'); },
  };
}

test('plan mode on sends plan_mode: true; off leaves the field out', async () => {
  const sent: ChatTurnRequest[] = [];
  let on = true;
  const session = createChatSession({ transport: recording(sent), getConfig: () => config, newId, planMode: () => on,
    request: requestForAgent({ id: 'a1', name: 'A', brand: 'claude', task: '' }) });
  session.send('bir'); await idle(session);
  on = false;
  session.send('iki'); await idle(session);
  assert.equal(sent[0]!.plan_mode, true);
  assert.equal('plan_mode' in sent[1]!, false);
  assert.equal(sent[1]!.agent_id, 'a1');
});

test('without a plan mode source no turn carries the field', async () => {
  const sent: ChatTurnRequest[] = [];
  const session = createChatSession({ transport: recording(sent), getConfig: () => config, newId });
  session.send('merhaba'); await idle(session);
  assert.equal('plan_mode' in sent[0]!, false);
});
