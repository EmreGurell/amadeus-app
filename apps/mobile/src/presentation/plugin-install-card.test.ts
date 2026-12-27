import assert from 'node:assert/strict';
import test from 'node:test';
import type { TranscriptItem } from '@amadeus/chat-core';
import type { ChatStreamEvent, ChatTransport } from '../domain/chat-transport.ts';
import { createChatSession } from '../application/chat-session.ts';
import { isPendingApproval } from '../application/chat-activity.ts';
import { notificationFor } from '../application/notification-policy.ts';
import { toChatRows } from './chat-view-model.ts';
import { pluginInstallCardModel } from './plugin-install-card-model.ts';

// H8.2-4: the model's plugin install request on the phone. It can be dismissed here; installing is the desktop's.

const input = { source: 'https://github.com/acme/tools.git#main', reason: 'PDF doldurmak için gerekli' };
const call = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: 't1', kind: 'tool', tool: 'mcp__amadeus__RequestPluginInstall', callId: 'toolu_p', input, ...extra,
});
const card = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: 'a1', kind: 'approval', approvalId: 'ap-p', tool: 'RequestPluginInstall', callId: 'toolu_p', input, ...extra,
});

test('a pending request is one card row in place of its tool call, and counts as waiting', () => {
  const rows = toChatRows([{ id: 'u', kind: 'user', text: 'kur' }, call(), card()], true);
  assert.deepEqual(rows.map((row) => row.kind), ['user', 'plugin_install']);
  const row = rows[1]!;
  assert.equal(row.kind === 'plugin_install' && row.card.decision, null);
  assert.equal(row.kind === 'plugin_install' && row.card.approvalId, 'ap-p');
  assert.equal(row.kind === 'plugin_install' && row.card.source, input.source);
  assert.equal(row.kind === 'plugin_install' && row.card.reason, input.reason);
  assert.equal(isPendingApproval(card()), true);
});

test('the card never offers installing: its text points at the desktop', () => {
  const model = pluginInstallCardModel(card())!;
  assert.equal(model.desktopHint, 'Kurmak için masaüstü uygulamasını aç');
  assert.equal(model.host, 'github.com');
});

test('installed, dismissed and withdrawn cards are summaries', () => {
  assert.equal(pluginInstallCardModel(card({ decision: 'installed' }))?.outcomeText, 'Masaüstünde kuruldu');
  assert.equal(pluginInstallCardModel(card({ decision: 'dismissed' }))?.outcomeText, 'Vazgeçildi');
  const gone = pluginInstallCardModel(card({ decision: 'canceled' }))!;
  assert.equal(gone.outcomeText, 'İstek iptal edildi');
  assert.equal(gone.decision, 'canceled');
});

test('a saved request reads back from its tool call; a failed one stays a tool row', () => {
  const saved = toChatRows([call({ completed: true, output: JSON.stringify({ status: 'already_installed', name: 'pdf-tools', active: true, note: '' }) })], false);
  assert.equal(saved.length, 1);
  const row = saved[0]!;
  assert.equal(row.kind, 'plugin_install');
  if (row.kind === 'plugin_install') {
    assert.equal(row.card.approvalId, null);
    assert.notEqual(row.card.decision, null, 'a saved request is never waiting');
    assert.equal(row.card.outcomeText, 'Zaten kurulu: pdf-tools');
  }
  const failed = toChatRows([call({ completed: true, isError: true, output: 'boom' })], false);
  assert.equal(failed[0]!.kind, 'tool');
});

test('the notification text is fixed and carries neither the address nor the reason', () => {
  const note = notificationFor({ type: 'approval_request', kind: 'plugin_install', input } as never);
  assert.deepEqual(note, { title: 'Onay bekliyor', body: 'Bir sohbette bir eklenti isteği seni bekliyor' });
  const text = JSON.stringify(note);
  assert.ok(!text.includes('github') && !text.includes('PDF'));
});

async function* events(list: ChatStreamEvent[]) { for (const event of list) yield event; }

test('dismissing answers at the answer endpoint, never at the decision endpoint', async () => {
  const sent: unknown[] = [];
  const decided: unknown[] = [];
  let release!: () => void;
  const hold = new Promise<void>((resolve) => { release = resolve; });
  const transport: ChatTransport = {
    async start() {
      return { turnId: 'turn1', events: (async function* () {
        yield* events([{ type: 'approval_request', seq: 1, approval_id: 'ap-p', tool: 'RequestPluginInstall', kind: 'plugin_install', call_id: 'toolu_p', input }]);
        await hold;
        yield { type: 'done', seq: 2 };
      })() };
    },
    async cancel() {}, async decideApproval(...args) { decided.push(args); }, async resume() { throw new Error('unused'); },
    async answerQuestion(_config, _id, body) { sent.push(body); },
  };
  let n = 0;
  const session = createChatSession({ transport, getConfig: () => ({ baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' }), newId: () => `p${n++}` });
  session.send('kur');
  const found = () => session.getState().transcript.items.find((item) => item.kind === 'approval' && item.approvalId === 'ap-p');
  for (let i = 0; i < 100 && !found(); i += 1) await new Promise((resolve) => setTimeout(resolve, 1));
  assert.ok(found());
  await session.answer('ap-p', { dismissed: true });
  assert.deepEqual(sent, [{ dismissed: true }]);
  assert.deepEqual(decided, []);
  assert.equal(found()?.decision, 'dismissed');
  release();
});

// H8.2-5b: the bot picked a plugin from a list the person added.
const listedInput = {
  marketplace_id: 'm1', plugin: 'pdf-tools', marketplace: 'Acme Listesi', marketplace_source: 'https://github.com/acme/list.git#main',
  reason: 'PDF için',
};

test('a list request shows the plugin, the list and its address, and still points at the desktop', () => {
  const model = pluginInstallCardModel(card({ input: listedInput }))!;
  assert.deepEqual(model.listed, { plugin: 'pdf-tools', marketplace: 'Acme Listesi' });
  assert.equal(model.source, listedInput.marketplace_source);
  assert.equal(model.host, 'github.com');
  assert.equal(model.reason, 'PDF için');
  assert.equal(model.desktopHint, 'Kurmak için masaüstü uygulamasını aç');
  assert.equal(model.approvalId, 'ap-p');
  const rows = toChatRows([call({ input: listedInput }), card({ input: listedInput })], true);
  assert.deepEqual(rows.map((row) => row.kind), ['plugin_install']);
  assert.equal(isPendingApproval(card({ input: listedInput })), true);
  // The old shape has no list.
  assert.equal(pluginInstallCardModel(card())!.listed, null);
});

test('a saved list request has only the plugin name, no list name and no address', () => {
  const saved = call({
    input: { marketplace_id: 'm1', plugin: 'pdf-tools', reason: 'r' }, completed: true,
    output: JSON.stringify({ status: 'declined', note: '' }),
  });
  const model = pluginInstallCardModel(saved)!;
  assert.deepEqual(model.listed, { plugin: 'pdf-tools', marketplace: '' });
  assert.equal(model.source, '');
  assert.equal(model.approvalId, null);
  assert.equal(model.outcomeText, 'Vazgeçildi');
});
