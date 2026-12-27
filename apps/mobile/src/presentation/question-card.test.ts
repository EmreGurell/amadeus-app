import assert from 'node:assert/strict';
import test from 'node:test';
import type { TranscriptItem } from '@amadeus/chat-core';
import type { ChatStreamEvent, ChatTransport, QuestionReplyBody } from '../domain/chat-transport.ts';
import { ApprovalGoneError } from '../domain/errors.ts';
import { createChatSession } from '../application/chat-session.ts';
import { isPendingApproval } from '../application/chat-activity.ts';
import { createHttpChatTransport } from '../data/http-chat-transport.ts';
import { toChatRows } from './chat-view-model.ts';
import { questionCardModel } from './question-card-model.ts';

// H2.9b: the model's question on the phone.

const input = {
  questions: [
    { question: 'Hangi veritabanı?', header: 'Veritabanı', multiSelect: false,
      options: [{ label: 'SQLite (Önerilen)', description: 'Tek dosya' }, { label: 'Postgres', description: '' }] },
    { question: 'Hangi testler?', header: 'Testler', multiSelect: true,
      options: [{ label: 'Birim', description: '' }, { label: 'Uçtan uca', description: '' }] },
  ],
};
const call = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: 't1', kind: 'tool', tool: 'mcp__amadeus__AskUserQuestion', callId: 'toolu_q', input, ...extra,
});
const card = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: 'a1', kind: 'approval', approvalId: 'ap-q', tool: 'AskUserQuestion', callId: 'toolu_q', input, ...extra,
});

test('a pending question is one card row in place of its tool call, and counts as waiting', () => {
  const rows = toChatRows([{ id: 'u', kind: 'user', text: 'sor' }, call(), card()], true);
  assert.deepEqual(rows.map((row) => row.kind), ['user', 'question']);
  const row = rows[1]!;
  assert.equal(row.kind === 'question' && row.card.decision, null);
  assert.equal(row.kind === 'question' && row.card.approvalId, 'ap-q');
  assert.equal(isPendingApproval(card()), true);
});

test('answered, dismissed and withdrawn cards are summaries', () => {
  const answered = questionCardModel(card({ decision: 'answered', answers: { 'Hangi veritabanı?': 'Postgres', 'Hangi testler?': ['Birim', 'Kendi'] } }))!;
  assert.equal(answered.outcomeText, 'Yanıtlandı');
  assert.deepEqual(answered.answers, ['Postgres', 'Birim, Kendi']);
  assert.equal(questionCardModel(card({ decision: 'dismissed' }))?.outcomeText, 'Yanıtlanmadan kapatıldı');
  const gone = questionCardModel(card({ decision: 'canceled' }))!;
  assert.equal(gone.outcomeText, 'Soru iptal edildi');
  assert.equal(gone.decision, 'canceled');
});

test('a saved question reads back from its tool call; a failed one stays a tool row', () => {
  const saved = toChatRows([call({ completed: true, output: JSON.stringify({ answers: { 'Hangi veritabanı?': 'Postgres', 'Hangi testler?': ['Birim'] } }) })], false);
  assert.equal(saved.length, 1);
  const row = saved[0]!;
  assert.equal(row.kind, 'question');
  if (row.kind === 'question') {
    assert.equal(row.card.approvalId, null);
    assert.notEqual(row.card.decision, null, 'a saved question is never waiting');
    assert.deepEqual(row.card.answers, ['Postgres', 'Birim']);
  }
  const failed = toChatRows([call({ completed: true, isError: true, output: 'MCP tool timed out' })], false);
  assert.equal(failed[0]!.kind, 'tool');
});

test('the answer goes to the answer endpoint; 404 is gone', async () => {
  const config = { baseUrl: 'https://example.com', deviceToken: 'synthetic-device', sessionId: 'synthetic-session' };
  const calls: { url: string; body: unknown }[] = [];
  let status = 204;
  const t = createHttpChatTransport({ fetcher: (async (url: string, init?: RequestInit) => {
    calls.push({ url, body: JSON.parse(String(init?.body)) });
    return new Response(null, { status });
  }) as unknown as typeof fetch });
  await t.answerQuestion!(config, 'ap/q', { answers: { 'Hangi veritabanı?': 'Postgres' } });
  await t.answerQuestion!(config, 'ap/q', { dismissed: true });
  assert.deepEqual(calls, [
    { url: 'https://example.com/gateway/v1/harness/approvals/ap%2Fq/answer', body: { answers: { 'Hangi veritabanı?': 'Postgres' } } },
    { url: 'https://example.com/gateway/v1/harness/approvals/ap%2Fq/answer', body: { dismissed: true } },
  ]);
  status = 404;
  await assert.rejects(t.answerQuestion!(config, 'ap/q', { dismissed: true }), ApprovalGoneError);
});

async function* events(list: ChatStreamEvent[]) { for (const event of list) yield event; }

function sessionWith(answerQuestion: ChatTransport['answerQuestion']) {
  let release!: () => void;
  const hold = new Promise<void>((resolve) => { release = resolve; });
  const transport: ChatTransport = {
    async start() {
      return { turnId: 'turn1', events: (async function* () {
        yield* events([{ type: 'approval_request', seq: 1, approval_id: 'ap-q', tool: 'AskUserQuestion', kind: 'question', call_id: 'toolu_q', input }]);
        await hold;
        yield { type: 'done', seq: 2 };
      })() };
    },
    async cancel() {}, async decideApproval() {}, async resume() { throw new Error('unused'); },
    ...(answerQuestion ? { answerQuestion } : {}),
  };
  let n = 0;
  const session = createChatSession({ transport, getConfig: () => ({ baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' }),
    newId: () => `q${n++}` });
  return { session, release };
}

const questionItem = (session: ReturnType<typeof createChatSession>) =>
  session.getState().transcript.items.find((item) => item.kind === 'approval' && item.approvalId === 'ap-q');

async function waitForCard(session: ReturnType<typeof createChatSession>) {
  for (let i = 0; i < 100 && !questionItem(session); i += 1) await new Promise((resolve) => setTimeout(resolve, 1));
  assert.ok(questionItem(session), 'the question card arrived');
}

test('answering a question records the answers on the card; gone and errors behave as for approvals', async () => {
  const sent: QuestionReplyBody[] = [];
  const ok = sessionWith(async (_config, _id, body) => { sent.push(body); });
  ok.session.send('sor');
  await waitForCard(ok.session);
  await ok.session.answer('ap-q', { answers: { 'Hangi veritabanı?': 'Postgres', 'Hangi testler?': ['Birim'] } });
  assert.deepEqual(sent, [{ answers: { 'Hangi veritabanı?': 'Postgres', 'Hangi testler?': ['Birim'] } }]);
  assert.equal(questionItem(ok.session)?.decision, 'answered');
  assert.deepEqual(questionItem(ok.session)?.answers, { 'Hangi veritabanı?': 'Postgres', 'Hangi testler?': ['Birim'] });
  ok.release();

  const gone = sessionWith(async () => { throw new ApprovalGoneError(); });
  gone.session.send('sor');
  await waitForCard(gone.session);
  await gone.session.answer('ap-q', { dismissed: true });
  assert.equal(questionItem(gone.session)?.decision, 'canceled');
  gone.release();

  const failing = sessionWith(async () => { throw new Error('ağ hatası'); });
  failing.session.send('sor');
  await waitForCard(failing.session);
  await failing.session.answer('ap-q', { dismissed: true });
  assert.equal(questionItem(failing.session)?.decision, undefined);
  assert.equal(questionItem(failing.session)?.approvalError, 'ağ hatası');
  failing.release();

  const replay = sessionWith(undefined);
  replay.session.send('sor');
  await waitForCard(replay.session);
  await replay.session.answer('ap-q', { dismissed: true });
  assert.equal(questionItem(replay.session)?.decision, undefined);
  assert.ok(questionItem(replay.session)?.approvalError);
  replay.release();
});
