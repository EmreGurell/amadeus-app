import assert from 'node:assert/strict';
import test from 'node:test';
import type { TranscriptItem } from '@amadeus/chat-core';
import { toChatRows } from './chat-view-model.ts';
import { PLAN_CONTINUE_MODES, planApprovalModel } from './plan-approval-model.ts';

// Cases carried over from desktop tests/plan-approval-card.test.tsx.
const approval = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: 'a1', kind: 'approval', approvalId: 'ap-1', tool: 'mcp__amadeus__ExitPlanMode',
  input: { plan: '## Adımlar\n\n1. Testi yaz\n2. Kartı ekle' }, ...extra,
});

test('only an ExitPlanMode approval is a plan approval; a missing plan keeps the card without a body', () => {
  assert.equal(planApprovalModel(approval())!.plan, '## Adımlar\n\n1. Testi yaz\n2. Kartı ekle');
  assert.equal(planApprovalModel(approval({ tool: 'ExitPlanMode' }))!.approvalId, 'ap-1');
  assert.equal(planApprovalModel(approval({ tool: 'Bash' })), null);
  assert.equal(planApprovalModel(approval({ input: { plan: '  ' } }))!.plan, null);
  assert.equal(planApprovalModel(approval({ input: undefined }))!.plan, null);
  assert.equal(planApprovalModel(approval({ input: { plan: 5 } }))!.plan, null);
  assert.equal(planApprovalModel(approval({ input: [{ plan: 'x' }] }))!.plan, null);
  assert.equal(planApprovalModel(approval({ approvalId: undefined })), null);
  assert.equal(planApprovalModel({ ...approval(), kind: 'tool' }), null);
});

test('continue modes: Normal first (the default), then accept edits', () => {
  assert.deepEqual(PLAN_CONTINUE_MODES, [{ id: 'default', label: 'Normal' }, { id: 'acceptEdits', label: 'Düzenlemeleri kabul et' }]);
});

test('outcomes read as on the desktop; a pending plan has none', () => {
  const read = (decision: TranscriptItem['decision']) => planApprovalModel(approval({ decision }))!;
  assert.equal(read(undefined).outcome, null);
  assert.equal(read(undefined).outcomeText, null);
  assert.equal(read(undefined).decision, null);
  assert.deepEqual([read('once').outcome, read('once').outcomeText], ['approved', 'Onaylandı']);
  assert.equal(read('auto').outcome, 'approved');
  assert.deepEqual([read('deny').outcome, read('deny').outcomeText], ['rejected', 'Reddedildi']);
  assert.deepEqual([read('canceled').outcome, read('canceled').outcomeText], ['gone', 'Plan artık beklemiyor']);
});

test('a failed send surfaces on the card', () => {
  assert.equal(planApprovalModel(approval({ approvalError: 'Bağlantı koptu' }))!.error, 'Bağlantı koptu');
  assert.equal(planApprovalModel(approval())!.error, null);
});

test('a plan approval is its own row kind; an ordinary approval stays one', () => {
  const rows = toChatRows([approval(), approval({ id: 'a2', approvalId: 'ap-2', tool: 'Bash', input: { command: 'ls' } })], true);
  assert.deepEqual(rows.map((row) => row.kind), ['plan', 'approval']);
});

test('the stream ExitPlanMode call is hidden only when its approval card shows the same call', () => {
  const tool = (id: string, callId: string): TranscriptItem => ({ id, kind: 'tool', tool: 'ExitPlanMode', callId, input: { plan: '## Adımlar' } });
  assert.deepEqual(toChatRows([tool('t1', 'c1'), approval({ callId: 'c1' })], true).map((row) => row.kind), ['plan']);
  assert.deepEqual(toChatRows([tool('t1', 'c1'), approval({ callId: 'c2' })], true).map((row) => row.kind), ['tool', 'plan']);
});
