import assert from 'node:assert/strict';
import test from 'node:test';
import type { ChatSessionRecord } from '../domain/entities.ts';
import { agentEffort, recordNeedsBrandKind, requestForAgent, requestForRecord, resolveStoredAgentCheck, storedAgentEffort, withChatProject } from './chat-request.ts';
import { loadNativeBrands, nativeBrandsSettled, resetNativeBrands } from './native-brands.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };

const record = (extra: Partial<ChatSessionRecord>): ChatSessionRecord => ({
  id: 1, title: 't', createdAt: '', chatProjectId: null, parentSessionId: null, agentId: null, brand: 'claude',
  model: null, accountId: null, effort: null, fast: false, cliSessionId: 'c', projectId: null, adhocWorkdir: null, approvalMode: null, ...extra,
});

test('an agent target sends only agent_id', () => {
  assert.deepEqual(requestForAgent({ id: 'a1', name: 'A', brand: 'claude', task: '' }), { agent_id: 'a1', wait_for_account: true, approval_mode: 'ask' });
});
test('a stored agent chat resumes with its agent; a brand chat with its brand, model, account, effort and fast', () => {
  assert.deepEqual(requestForRecord(record({ agentId: 'a1', model: 'ignored' })), { wait_for_account: true, approval_mode: 'ask', agent_id: 'a1' });
  assert.deepEqual(requestForRecord(record({ model: 'm', accountId: 'acc', effort: 'high', fast: true, adhocWorkdir: '/w' })),
    { wait_for_account: true, approval_mode: 'ask', workdir: '/w', brand: 'claude', model: 'm', account_id: 'acc', effort: 'high', fast: true });
  assert.deepEqual(requestForRecord(record({})), { wait_for_account: true, approval_mode: 'ask', brand: 'claude' });
  assert.deepEqual(requestForRecord(record({ agentId: 'a1', chatProjectId: 3 })), { wait_for_account: true, approval_mode: 'ask', chat_project_id: 3, agent_id: 'a1' });
});
test('a repository chat runs in its checkout folder; an explicit folder wins', () => {
  assert.deepEqual(requestForRecord(record({ agentId: 'a1', projectId: 4 }), '/work/a'), { wait_for_account: true, approval_mode: 'ask', workdir: '/work/a', agent_id: 'a1' });
  assert.deepEqual(requestForRecord(record({ agentId: 'a1', projectId: 4, adhocWorkdir: '/other' }), '/work/a'), { wait_for_account: true, approval_mode: 'ask', workdir: '/other', agent_id: 'a1' });
});
test('every turn asks for approval explicitly, whatever the agent or chat was set to', () => {
  assert.equal(requestForAgent({ id: 'a1', name: 'A', brand: 'claude', task: '' }).approval_mode, 'ask');
  assert.equal(requestForRecord(record({ agentId: 'a1' })).approval_mode, 'ask');
  assert.equal(requestForRecord(record({})).approval_mode, 'ask');
});

test('withChatProject adds the project and, for a repository-bound one, its checkout as workdir', () => {
  const defaults = requestForAgent({ id: 'a1', name: 'A', brand: 'claude', task: '' });
  assert.deepEqual(withChatProject(defaults, { id: 3, repoPath: null }), { ...defaults, chat_project_id: 3 });
  assert.deepEqual(withChatProject(defaults, { id: 3, repoPath: '/work/amadeus' }), { ...defaults, chat_project_id: 3, workdir: '/work/amadeus' });
});

// H3.1d-2: a native agent's effort goes beside agent_id as `effort`, the desktop's field (use-chat-session.ts agentStreamFields).
test('a native agent target sends its effort as effort; without one, and for a bridge agent, the request is unchanged', () => {
  const native = { id: 'n1', name: 'N', brand: 'openrouter', task: '' };
  assert.deepEqual(requestForAgent(native, 'high'), { agent_id: 'n1', wait_for_account: true, approval_mode: 'ask', effort: 'high' });
  assert.deepEqual(requestForAgent(native), { agent_id: 'n1', wait_for_account: true, approval_mode: 'ask' });
  assert.deepEqual(requestForAgent({ id: 'a1', name: 'A', brand: 'claude', task: '' }, undefined), { agent_id: 'a1', wait_for_account: true, approval_mode: 'ask' });
});
// H3.1d-2 fix 1: a brand the built-in fallback does not know ("mistral-api" here) is native once the server's list says
// so; a stored chat with an effort waits for that list (recordNeedsBrandKind) so its session keeps the effort.
test('reopening a stored chat of a dynamic native brand resends its effort once the server list is in', async () => {
  resetNativeBrands();
  const warn = console.warn;
  console.warn = () => {};
  try {
    const stored = record({ agentId: 'm1', brand: 'mistral-api', effort: 'high' });
    assert.equal(recordNeedsBrandKind(stored), true);
    assert.equal(recordNeedsBrandKind(record({ agentId: 'm1', brand: 'mistral-api' })), false);
    assert.equal(recordNeedsBrandKind(record({ effort: 'high' })), false);
    // Before the list: the fallback decides (no effort for an unknown brand), and the session would be built wrong.
    assert.equal(nativeBrandsSettled(config), false);
    assert.deepEqual(requestForRecord(stored), { wait_for_account: true, approval_mode: 'ask', agent_id: 'm1' });
    await loadNativeBrands({ apiBrands: async () => ['openrouter', 'mistral-api'] }, config);
    assert.equal(nativeBrandsSettled(config), true);
    assert.deepEqual(requestForRecord(stored), { wait_for_account: true, approval_mode: 'ask', agent_id: 'm1', effort: 'high' });
    // A bridge agent's stored row never resends one, whatever the list says.
    for (const brand of ['claude', 'codex']) {
      assert.deepEqual(requestForRecord(record({ agentId: 'a1', brand, effort: 'high' })), { wait_for_account: true, approval_mode: 'ask', agent_id: 'a1' }, brand);
    }
    // A failed read settles too (the fallback stands), so the chat is not held forever.
    resetNativeBrands();
    await loadNativeBrands({ apiBrands: async () => { throw new Error('Offline'); } }, config);
    assert.equal(nativeBrandsSettled(config), true);
    assert.deepEqual(requestForRecord(stored), { wait_for_account: true, approval_mode: 'ask', agent_id: 'm1' });
  } finally {
    console.warn = warn;
    resetNativeBrands();
  }
});

test('requestForAgent sends an effort only for a native agent', () => {
  assert.deepEqual(requestForAgent({ id: 'a1', name: 'A', brand: 'claude', task: '' }, 'high'), { agent_id: 'a1', wait_for_account: true, approval_mode: 'ask' });
  assert.deepEqual(requestForAgent({ id: 'c1', name: 'C', brand: 'codex', task: '' }, 'high'), { agent_id: 'c1', wait_for_account: true, approval_mode: 'ask' });
  assert.equal(agentEffort({ id: 'n', name: 'N', brand: 'deepseek', task: '' }, 'high'), 'high');
  assert.equal(agentEffort({ id: 'n', name: 'N', brand: 'deepseek', task: '' }, undefined), undefined);
});

// H3.1d-2 fix 2: a stored agent chat's effort follows the agent as it is now, not the stored brand.
const BASE = { wait_for_account: true, approval_mode: 'ask' } as const;
const nativeStored = record({ agentId: 'n1', brand: 'deepseek', effort: 'high' });

test('a native agent turned into a Claude / Codex bridge under the same id sends no effort when its chat is reopened', () => {
  for (const brand of ['claude', 'codex']) {
    const now = { id: 'n1', name: 'N', brand, task: '' };
    assert.deepEqual(requestForRecord(nativeStored, null, { kind: 'found', agent: now, efforts: [] }), { ...BASE, agent_id: 'n1' }, brand);
    // Even with levels known, a bridge agent takes none.
    assert.deepEqual(requestForRecord(nativeStored, null, { kind: 'found', agent: now, efforts: ['high'] }), { ...BASE, agent_id: 'n1' }, brand);
  }
});

test('an agent still native keeps its effort while its model offers it, or its levels could not be read', () => {
  const now = { id: 'n1', name: 'N', brand: 'deepseek', task: '' };
  assert.deepEqual(requestForRecord(nativeStored, null, { kind: 'found', agent: now, efforts: ['low', 'high'] }), { ...BASE, agent_id: 'n1', effort: 'high' });
  assert.deepEqual(requestForRecord(nativeStored, null, { kind: 'found', agent: now, efforts: null }), { ...BASE, agent_id: 'n1', effort: 'high' });
  // Moved to another model or account whose list lacks the level (the gateway would refuse it): dropped, as on the desktop.
  assert.deepEqual(requestForRecord(nativeStored, null, { kind: 'found', agent: { ...now, model: 'other' }, efforts: ['low'] }), { ...BASE, agent_id: 'n1' });
  assert.deepEqual(requestForRecord(nativeStored, null, { kind: 'found', agent: now, efforts: [] }), { ...BASE, agent_id: 'n1' });
  // Another native brand now: its own list decides.
  assert.deepEqual(requestForRecord(nativeStored, null, { kind: 'found', agent: { ...now, brand: 'openrouter' }, efforts: ['high'] }), { ...BASE, agent_id: 'n1', effort: 'high' });
});

test('a deleted agent sends no effort; an unreadable agent list leaves the stored brand to decide', () => {
  assert.deepEqual(requestForRecord(nativeStored, null, { kind: 'missing' }), { ...BASE, agent_id: 'n1' });
  assert.deepEqual(requestForRecord(nativeStored, null, { kind: 'unknown' }), { ...BASE, agent_id: 'n1', effort: 'high' });
  assert.deepEqual(requestForRecord(nativeStored), requestForRecord(nativeStored, null, { kind: 'unknown' }));
  assert.equal(storedAgentEffort(record({ agentId: 'a1', brand: 'claude', effort: 'high' }), { kind: 'unknown' }), undefined);
});

test('a chat without a stored effort, and a brand chat, ignore the check', () => {
  const now = { id: 'n1', name: 'N', brand: 'claude', task: '' };
  for (const check of [{ kind: 'missing' } as const, { kind: 'found', agent: now, efforts: [] } as const]) {
    assert.deepEqual(requestForRecord(record({ agentId: 'n1', brand: 'deepseek' }), null, check), { ...BASE, agent_id: 'n1' });
    assert.deepEqual(requestForRecord(record({ model: 'm', effort: 'high' }), null, check), { ...BASE, brand: 'claude', model: 'm', effort: 'high' });
    assert.deepEqual(requestForRecord(record({ brand: 'codex', effort: 'xhigh' }), null, check), { ...BASE, brand: 'codex', effort: 'xhigh' });
  }
});

test('resolveStoredAgentCheck waits for each list, then decides; after the wait whatever is known decides', () => {
  const native = (brand: string) => brand === 'deepseek';
  const agent = { id: 'n1', name: 'N', brand: 'deepseek', task: '' };
  const bridge = { ...agent, brand: 'codex' };
  const at = (extra: Partial<Parameters<typeof resolveStoredAgentCheck>[0]>) =>
    resolveStoredAgentCheck({ agentsStatus: 'ready', agent, brandsSettled: true, levels: undefined, timedOut: false, ...extra }, native);
  assert.equal(at({ agentsStatus: 'loading', agent: undefined }), null);
  assert.deepEqual(at({ agentsStatus: 'loading', agent: undefined, timedOut: true }), { kind: 'unknown' });
  assert.deepEqual(at({ agentsStatus: 'error', agent: undefined }), { kind: 'unknown' });
  // A deleted agent needs nothing else.
  assert.deepEqual(at({ agent: null, brandsSettled: false }), { kind: 'missing' });
  assert.equal(at({ brandsSettled: false }), null);
  assert.deepEqual(at({ brandsSettled: false, timedOut: true }), { kind: 'found', agent, efforts: null });
  // A bridge agent needs no levels.
  assert.deepEqual(at({ agent: bridge }), { kind: 'found', agent: bridge, efforts: [] });
  assert.equal(at({}), null);
  assert.deepEqual(at({ levels: ['high'] }), { kind: 'found', agent, efforts: ['high'] });
  assert.deepEqual(at({ levels: null }), { kind: 'found', agent, efforts: null });
  assert.deepEqual(at({ timedOut: true }), { kind: 'found', agent, efforts: null });
});

test('a stored native agent chat resumes with its effort; a stored Claude / Codex agent chat stays agent_id alone', () => {
  assert.deepEqual(requestForRecord(record({ agentId: 'n1', brand: 'deepseek', effort: 'high' })),
    { wait_for_account: true, approval_mode: 'ask', agent_id: 'n1', effort: 'high' });
  assert.deepEqual(requestForRecord(record({ agentId: 'n1', brand: 'deepseek' })), { wait_for_account: true, approval_mode: 'ask', agent_id: 'n1' });
  for (const brand of ['claude', 'codex']) {
    assert.deepEqual(requestForRecord(record({ agentId: 'a1', brand, effort: 'high' })), { wait_for_account: true, approval_mode: 'ask', agent_id: 'a1' }, brand);
  }
});
