import assert from 'node:assert/strict';
import test from 'node:test';
import type { ModelCatalog } from '../domain/entities.ts';
import {
  brandTitle, effortsFor, effortTitle, firstActiveAccount, persistTargetFor, pickAgent, requestForTarget, targetLabel, withModel,
  type BrandChatTarget,
} from './chat-target.ts';

const catalog: ModelCatalog = { accountId: 'codex-1', models: [
  { id: 'default', label: 'Varsayılan', efforts: ['low', 'medium', 'high'], defaultEffort: 'medium' },
  { id: 'mini', label: 'Mini', efforts: ['low', 'high'] },
  { id: 'plain', label: 'Sade', efforts: [] },
] };
const codex: BrandChatTarget = { kind: 'brand', brand: 'codex' };

test('efforts: a model uses its own list, no model uses only the shared levels, Claude falls back to its fixed set', () => {
  assert.deepEqual(effortsFor({ ...codex, model: 'mini' }, catalog), ['low', 'high']);
  assert.deepEqual(effortsFor({ ...codex, model: 'plain' }, catalog), []);
  assert.deepEqual(effortsFor(codex, { ...catalog, models: catalog.models.slice(0, 2) }), ['low', 'high']);
  assert.deepEqual(effortsFor(codex, catalog), []);
  assert.deepEqual(effortsFor(codex, null), ['low', 'medium', 'high', 'xhigh']);
  assert.deepEqual(effortsFor({ kind: 'brand', brand: 'claude' }, null), ['low', 'medium', 'high', 'xhigh', 'max']);
  assert.deepEqual(effortsFor({ kind: 'brand', brand: 'claude', model: 'x' }, catalog), ['low', 'medium', 'high', 'xhigh', 'max']);
  assert.deepEqual(effortsFor({ kind: 'brand', brand: 'ollama' }, null), []);
});
test('changing the model drops an effort the new model does not offer and keeps one it does', () => {
  const high = { ...codex, model: 'default', accountId: 'codex-1', effort: 'medium' };
  assert.equal(withModel(high, 'mini', 'codex-1', catalog).effort, undefined);
  assert.equal(withModel(high, 'default', 'codex-1', catalog).effort, 'medium');
  assert.deepEqual(withModel(high, undefined, undefined, catalog), { kind: 'brand', brand: 'codex' });
  assert.deepEqual(withModel(codex, 'mini', undefined, catalog), { kind: 'brand', brand: 'codex' });
});
test('labels join brand, model and effort; agents show their name', () => {
  assert.equal(targetLabel({ ...codex, model: 'mini', effort: 'high' }, catalog), 'Codex · Mini · High');
  assert.equal(targetLabel({ ...codex, model: 'unknown' }, catalog), 'Codex · unknown');
  assert.equal(targetLabel({ kind: 'brand', brand: 'claude' }, null), 'Claude');
  assert.equal(targetLabel({ kind: 'agent', agent: { id: 'a', name: 'Örnek', brand: 'claude', task: '' } }, null), 'Örnek');
  assert.equal(effortTitle('xhigh'), 'XHigh');
  assert.equal(effortTitle('weird'), 'Weird');
});
test('requests: an agent sends agent_id; a brand sends brand, and model, account and effort only when chosen (account only with a model)', () => {
  assert.deepEqual(requestForTarget({ kind: 'agent', agent: { id: 'a1', name: 'A', brand: 'claude', task: '' } }), { agent_id: 'a1', wait_for_account: true, approval_mode: 'ask' });
  assert.deepEqual(requestForTarget(codex), { wait_for_account: true, approval_mode: 'ask', brand: 'codex' });
  assert.deepEqual(requestForTarget({ ...codex, model: 'mini', accountId: 'codex-1', effort: 'high' }),
    { wait_for_account: true, approval_mode: 'ask', brand: 'codex', model: 'mini', account_id: 'codex-1', effort: 'high' });
  assert.deepEqual(requestForTarget({ ...codex, accountId: 'codex-1', effort: 'low' }), { wait_for_account: true, approval_mode: 'ask', brand: 'codex', effort: 'low' });
});
test('the stored row carries the same choice; an agent row has no model fields', () => {
  assert.deepEqual(persistTargetFor({ kind: 'agent', agent: { id: 'a1', name: 'A', brand: 'claude', task: '' } }), { agentId: 'a1', brand: 'claude' });
  assert.deepEqual(persistTargetFor({ ...codex, model: 'mini', accountId: 'codex-1', effort: 'high' }),
    { agentId: null, brand: 'codex', model: 'mini', accountId: 'codex-1', effort: 'high' });
});
test('the first active account of a brand is used', () => {
  const accounts = [{ id: 'c0', brand: 'claude', active: false }, { id: 'c1', brand: 'claude', active: true }, { id: 'x', brand: 'codex', active: true }];
  assert.equal(firstActiveAccount(accounts, 'claude')?.id, 'c1');
  assert.equal(firstActiveAccount(accounts, 'ollama'), undefined);
});

// H3.1d-2: a native agent's effort, and the bridge picker unchanged.
const nativeAgent = { id: 'n1', name: 'Native', brand: 'openrouter', task: '' };
const bridgeAgent = { id: 'a1', name: 'Bridge', brand: 'claude', task: '' };
test('a native agent target carries its effort into the turn request, the stored chat and the chip', () => {
  const target = { kind: 'agent' as const, agent: nativeAgent, effort: 'high' };
  assert.deepEqual(requestForTarget(target), { agent_id: 'n1', wait_for_account: true, approval_mode: 'ask', effort: 'high' });
  assert.deepEqual(persistTargetFor(target), { agentId: 'n1', brand: 'openrouter', effort: 'high' });
  assert.equal(targetLabel(target, null), 'Native · High');
  assert.deepEqual(requestForTarget({ kind: 'agent', agent: nativeAgent }), { agent_id: 'n1', wait_for_account: true, approval_mode: 'ask' });
  assert.equal(targetLabel({ kind: 'agent', agent: nativeAgent }, null), 'Native');
});
test('bridge targets keep their request, stored target and efforts', () => {
  assert.deepEqual(requestForTarget({ kind: 'agent', agent: bridgeAgent }), { agent_id: 'a1', wait_for_account: true, approval_mode: 'ask' });
  assert.deepEqual(persistTargetFor({ kind: 'agent', agent: bridgeAgent }), { agentId: 'a1', brand: 'claude' });
  assert.deepEqual(requestForTarget({ ...codex, model: 'mini', accountId: 'codex-1', effort: 'high' }),
    { wait_for_account: true, approval_mode: 'ask', brand: 'codex', model: 'mini', account_id: 'codex-1', effort: 'high' });
  assert.deepEqual(persistTargetFor({ ...codex, model: 'mini', accountId: 'codex-1', effort: 'high' }),
    { agentId: null, brand: 'codex', model: 'mini', accountId: 'codex-1', effort: 'high' });
  assert.deepEqual(effortsFor(codex, null), ['low', 'medium', 'high', 'xhigh']);
  // Native brands are not brand targets on the phone: no effort list from the bridge rule.
  assert.deepEqual(effortsFor({ kind: 'brand', brand: 'openrouter' }, catalog), []);
});
test('picking an agent keeps the effort only when it is the same agent', () => {
  const levels = ['low', 'high'];
  assert.deepEqual(pickAgent(nativeAgent, { kind: 'agent', agent: nativeAgent, effort: 'low' }, levels), { kind: 'agent', agent: nativeAgent, effort: 'low' });
  assert.deepEqual(pickAgent(bridgeAgent, { kind: 'agent', agent: nativeAgent, effort: 'low' }, levels), { kind: 'agent', agent: bridgeAgent });
  assert.deepEqual(pickAgent(nativeAgent, { ...codex, effort: 'high' }, levels), { kind: 'agent', agent: nativeAgent });
  assert.deepEqual(pickAgent(nativeAgent, null, levels), { kind: 'agent', agent: nativeAgent });
});

// H3.1d-2 fix 1: an agent with the same id is not the same agent when its brand, pinned account or model changed (an
// edited agent, another server's), and a level its list no longer offers (or a list not loaded) is not kept.
test('the same id keeps its effort only with the same brand, account and model and a level still offered', () => {
  const pinned = { ...nativeAgent, accountId: 'or-1', model: 'r1' };
  const current = { kind: 'agent' as const, agent: pinned, effort: 'high' };
  const levels = ['low', 'high'];
  assert.deepEqual(pickAgent({ ...pinned }, current, levels), { kind: 'agent', agent: { ...pinned }, effort: 'high' });
  for (const changed of [
    { ...pinned, brand: 'claude' }, { ...pinned, brand: 'codex' }, { ...pinned, brand: 'deepseek' },
    { ...pinned, model: 'r2' }, { ...pinned, model: null }, { ...pinned, accountId: 'or-2' }, { ...pinned, accountId: undefined },
  ]) assert.deepEqual(pickAgent(changed, current, levels), { kind: 'agent', agent: changed }, JSON.stringify(changed));
  assert.deepEqual(pickAgent(pinned, current, ['low']), { kind: 'agent', agent: pinned });
  assert.deepEqual(pickAgent(pinned, current, []), { kind: 'agent', agent: pinned });
  assert.deepEqual(pickAgent(pinned, current, null), { kind: 'agent', agent: pinned });
  assert.deepEqual(pickAgent(pinned, current), { kind: 'agent', agent: pinned });
});

// The bridge's request and stored row never carry an effort, whatever the target held (gateway: 400).
test('a bridge agent target drops a stale effort from the request, the stored row and the chip', () => {
  for (const brand of ['claude', 'codex']) {
    const target = { kind: 'agent' as const, agent: { ...nativeAgent, brand }, effort: 'high' };
    assert.deepEqual(requestForTarget(target), { agent_id: 'n1', wait_for_account: true, approval_mode: 'ask' }, brand);
    assert.deepEqual(persistTargetFor(target), { agentId: 'n1', brand }, brand);
    assert.equal(targetLabel(target, null), 'Native', brand);
  }
});

test('effort and brand titles read only their own entries', () => {
  for (const name of ['constructor', '__proto__', 'toString', 'hasOwnProperty', 'valueOf']) {
    assert.equal(effortTitle(name), name.charAt(0).toUpperCase() + name.slice(1), name);
    assert.equal(brandTitle(name), name.charAt(0).toUpperCase() + name.slice(1), name);
  }
  assert.equal(effortTitle('high'), 'High');
  assert.equal(brandTitle('codex'), 'Codex');
});
