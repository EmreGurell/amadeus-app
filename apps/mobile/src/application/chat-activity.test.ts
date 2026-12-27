import assert from 'node:assert/strict';
import test from 'node:test';
import type { TranscriptItem } from '@amadeus/chat-core';
import { activityForChat, approvalDecision, countChatActivity, countSessionActivity, createChatActivity, describeSessionActivity, sessionActivity } from './chat-activity.ts';

const card: TranscriptItem = { id: 'a', kind: 'approval', approvalId: 'approval' };

test('awaiting takes precedence over running, and resting sessions stay idle', () => {
  assert.equal(sessionActivity(true, true), 'awaiting');
  assert.equal(sessionActivity(false, true), 'awaiting');
  assert.equal(sessionActivity(true, false), 'running');
  assert.equal(sessionActivity(false, false), 'idle');
});

test('only a live turn with an unanswered, identified approval is awaiting', () => {
  const activity = (streaming: boolean, items: TranscriptItem[]) => activityForChat({ streaming, transcript: { items } });
  assert.equal(activity(false, [card]), 'idle');
  assert.equal(activity(true, []), 'running');
  assert.equal(activity(true, [card]), 'awaiting');
  assert.equal(activity(true, [{ ...card, approvalError: 'retry' }]), 'awaiting');
  assert.equal(activity(true, [{ ...card, approvalId: undefined }]), 'running');
  for (const decision of ['once', 'deny', 'canceled', 'auto', 'session', 'always'] as const) {
    assert.equal(approvalDecision({ ...card, decision }), decision);
    assert.equal(activity(true, [{ ...card, decision }]), 'running');
  }
  assert.equal(approvalDecision(card), null);
});

test('registry publishes immutable snapshots only on changes; idle removes entries and unsubscribe works', () => {
  const registry = createChatActivity();
  let calls = 0;
  const unsubscribe = registry.subscribe(() => { calls++; });
  const initial = registry.getSnapshot();
  registry.set(null, 'running');
  registry.set(1, 'idle');
  assert.equal(registry.getSnapshot(), initial);
  registry.set(1, 'running');
  const running = registry.getSnapshot();
  registry.set(1, 'running');
  assert.equal(registry.getSnapshot(), running);
  registry.set(1, 'awaiting');
  registry.set(2, 'running');
  assert.deepEqual(countChatActivity([1, 1, 2, 3], registry.getSnapshot()), { working: 1, awaitingApproval: 1 });
  registry.set(1, 'idle');
  assert.equal(registry.getSnapshot().has(1), false);
  assert.equal(running.get(1), 'running');
  assert.equal(initial.size, 0);
  assert.equal(calls, 4);
  unsubscribe();
  registry.set(2, 'idle');
  assert.equal(calls, 4);
});

test('desktop counts deduplicate, combine stream and turn, and count approval only once', () => {
  const counts = countSessionActivity([1, 1, 2, 3, 4, 5], new Set([1, 2, 3, 99]), new Map([
    [1, { awaitingApproval: true }], [2, {}], [4, {}], [99, {}],
  ]));
  assert.deepEqual(counts, { working: 3, awaitingApproval: 1 });
  assert.equal(describeSessionActivity(counts), '3 çalışıyor, 1 onay bekliyor');
  assert.equal(describeSessionActivity({ working: 0, awaitingApproval: 0 }), '');
  assert.equal(describeSessionActivity({ working: 2, awaitingApproval: 0 }), '2 çalışıyor');
  assert.equal(describeSessionActivity({ working: 0, awaitingApproval: 1 }), '1 onay bekliyor');
});
