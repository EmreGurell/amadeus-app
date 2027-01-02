import assert from 'node:assert/strict';
import test from 'node:test';
import { approvalModeLabel, parseApprovalMode, widensApproval } from './approval-mode.ts';

test('only the known modes are read', () => {
  assert.equal(parseApprovalMode('full_auto'), 'full_auto');
  for (const value of [null, undefined, '', 'plan', 'FULL_AUTO', 1, '__proto__']) assert.equal(parseApprovalMode(value), null);
  assert.equal(approvalModeLabel('auto_risky'), 'Benim için onayla');
});

test('only a step to more freedom needs the owner', () => {
  assert.equal(widensApproval('ask', 'auto_risky'), true);
  assert.equal(widensApproval('auto_risky', 'full_auto'), true);
  assert.equal(widensApproval('full_auto', 'ask'), false);
  assert.equal(widensApproval('ask', 'ask'), false);
});
