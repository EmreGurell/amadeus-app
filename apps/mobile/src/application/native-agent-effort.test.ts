import assert from 'node:assert/strict';
import test from 'node:test';
import type { Agent, BrandAccount, ModelCatalog } from '../domain/entities.ts';
import {
  accountCatalogKey, agentEffortOptions, loadNativeAgentCatalog, nativeAgentCatalogKey, nativeAgentEfforts, nativeAgentRuntime,
} from './native-agent-effort.ts';
import { createHttpModelCatalogRepository } from '../data/http-model-catalog-repository.ts';
import type { ModelCatalogRepository } from '../domain/repositories.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };
const accounts: BrandAccount[] = [
  { id: 'or-off', brand: 'openrouter', active: false, model: 'off-model' },
  { id: 'or-1', brand: 'openrouter', active: true, model: 'acct-model' },
  { id: 'or-2', brand: 'openrouter', active: true },
  { id: 'c1', brand: 'claude', active: true, model: 'opus' },
];
const agent = (extra: Partial<Agent>): Agent => ({ id: 'n', name: 'Native', brand: 'openrouter', task: '', ...extra });
const catalog = (models: ModelCatalog['models']): ModelCatalog => ({ accountId: 'or-1', models });
const listed = { [accountCatalogKey('openrouter', 'or-1')]: catalog([
  { id: 'acct-model', label: 'Account model', efforts: ['low', 'medium', 'high'] },
  { id: 'own-model', label: 'Own model', efforts: ['minimal', 'high'] },
  { id: 'plain', label: 'Plain', efforts: [] },
]) };

test('the runtime is the pinned account else the first active one, and the agent model else the account model', () => {
  assert.deepEqual(nativeAgentRuntime(agent({}), accounts), { accountId: 'or-1', model: 'acct-model' });
  assert.deepEqual(nativeAgentRuntime(agent({ model: 'own-model' }), accounts), { accountId: 'or-1', model: 'own-model' });
  assert.deepEqual(nativeAgentRuntime(agent({ accountId: 'or-2' }), accounts), { accountId: 'or-2', model: '' });
  assert.deepEqual(nativeAgentRuntime(agent({ brand: 'deepseek' }), accounts), { accountId: '', model: '' });
});

test('a listed model offers its own levels; a model that lists none offers no effort', () => {
  assert.deepEqual(nativeAgentEfforts(agent({}), accounts, listed), ['low', 'medium', 'high']);
  assert.deepEqual(nativeAgentEfforts(agent({ model: 'own-model' }), accounts, listed), ['minimal', 'high']);
  assert.deepEqual(nativeAgentEfforts(agent({ model: 'plain' }), accounts, listed), []);
  assert.deepEqual(nativeAgentEfforts(agent({ model: 'not-listed' }), accounts, listed), []);
});

test('no list (not loaded, or failed to load) means no effort; no account or model means none to load', () => {
  assert.equal(nativeAgentEfforts(agent({}), accounts, {}), null);
  assert.equal(nativeAgentEfforts(agent({}), null, listed), null);
  assert.deepEqual(agentEffortOptions(agent({}), accounts, {}), []);
  assert.deepEqual(agentEffortOptions(agent({}), null, listed), []);
  // Another account's list is not this agent's.
  assert.deepEqual(agentEffortOptions(agent({ accountId: 'or-2', model: 'acct-model' }), accounts, listed), []);
  assert.deepEqual(nativeAgentEfforts(agent({ accountId: 'or-2' }), accounts, listed), []);
  assert.equal(nativeAgentCatalogKey(agent({ accountId: 'or-2' }), accounts), null);
  assert.deepEqual(nativeAgentEfforts(agent({ brand: 'deepseek', model: 'deepseek-reasoner' }), accounts, listed), []);
});

test('Claude, Codex and Ollama agents never offer an effort, whatever is loaded', () => {
  const everything = { ...listed, [accountCatalogKey('claude', 'c1')]: catalog([{ id: 'opus', label: 'Opus', efforts: ['low', 'high'] }]) };
  for (const brand of ['claude', 'codex', 'ollama']) {
    assert.deepEqual(nativeAgentEfforts(agent({ brand, model: 'opus' }), accounts, everything), [], brand);
    assert.equal(nativeAgentCatalogKey(agent({ brand, model: 'opus' }), accounts), null, brand);
  }
});

test('the brand list in use decides what is native (catalog-derived, injected here)', () => {
  const onlyNew = (brand: string | null | undefined) => brand === 'newbrand';
  const newAccounts: BrandAccount[] = [{ id: 'nb-1', brand: 'newbrand', active: true, model: 'm' }];
  const lists = { [accountCatalogKey('newbrand', 'nb-1')]: catalog([{ id: 'm', label: 'M', efforts: ['high'] }]) };
  assert.deepEqual(nativeAgentEfforts(agent({ brand: 'newbrand' }), newAccounts, lists, onlyNew), ['high']);
  assert.deepEqual(nativeAgentEfforts(agent({}), accounts, listed, onlyNew), []);
});

test('loading reads the agent account list through the gateway path; a bridge agent makes no request', async () => {
  const urls: string[] = [];
  const repository = createHttpModelCatalogRepository((async (url: string) => {
    urls.push(url);
    return Response.json({ account_id: 'or-2', models: [{ id: 'own-model', label: 'Own', reasoning_efforts: ['low', 'high'] }, { id: 'bare', label: 'Bare' }] });
  }) as unknown as typeof fetch);
  const loaded = await loadNativeAgentCatalog(repository, config, agent({ accountId: 'or-2', model: 'own-model' }), accounts);
  assert.deepEqual(urls, ['https://example.test/gateway/v1/models?brand=openrouter&account_id=or-2']);
  assert.equal(loaded?.key, accountCatalogKey('openrouter', 'or-2'));
  assert.deepEqual(agentEffortOptions(agent({ accountId: 'or-2', model: 'own-model' }), accounts, { [loaded!.key]: loaded!.catalog }), ['low', 'high']);
  assert.deepEqual(agentEffortOptions(agent({ accountId: 'or-2', model: 'bare' }), accounts, { [loaded!.key]: loaded!.catalog }), []);
  assert.equal(await loadNativeAgentCatalog(repository, config, agent({ brand: 'claude', model: 'opus' }), accounts), null);
  assert.equal(await loadNativeAgentCatalog(repository, config, agent({ accountId: 'or-2' }), accounts), null);
  assert.equal(urls.length, 1);
});

test('a catalog error rejects, and the agent then has no effort', async () => {
  const failing: ModelCatalogRepository = createHttpModelCatalogRepository((async () => Response.json({ message: 'down' }, { status: 502 })) as typeof fetch);
  await assert.rejects(loadNativeAgentCatalog(failing, config, agent({}), accounts), /down/);
  assert.deepEqual(agentEffortOptions(agent({}), accounts, {}), []);
});
