import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpModelCatalogRepository, MalformedCatalogError, MAX_ACCOUNTS, MAX_EFFORTS, MAX_MODELS, parseEfforts } from './http-model-catalog-repository.ts';
import { HttpStatusError } from './http-client.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };

test('catalog failures preserve HTTP status for expired sessions and other errors', async () => {
  for (const status of [409, 500]) {
    const repo = createHttpModelCatalogRepository((async () => Response.json({ message: 'Catalog unavailable' }, { status })) as typeof fetch);
    await assert.rejects(repo.models(config, 'claude', 'c1'), (error: unknown) => {
      assert.ok(error instanceof HttpStatusError);
      assert.equal(error.status, status);
      return true;
    });
  }
});

test('accounts maps the backend account list', async () => {
  const repo = createHttpModelCatalogRepository((async (url: string) => {
    assert.equal(url, 'https://example.test/accounts');
    return Response.json([{ id: 'claude-1', brand: 'claude', active: true, model: null, in_cooldown: false }]);
  }) as unknown as typeof fetch);
  assert.deepEqual(await repo.accounts(config), [{ id: 'claude-1', brand: 'claude', active: true }]);
});
// H3.1d-2 fix 1: both answers are untrusted input.
const answering = (body: unknown) => createHttpModelCatalogRepository((async () => Response.json(body)) as typeof fetch);

test('a catalog with a wrong overall shape, too many models or another account is refused as a whole', async () => {
  const model = { id: 'm', label: 'M', reasoning_efforts: ['high'] };
  for (const body of [
    null, 'models', [model], { models: [model] }, { account_id: 'other', models: [model] }, { account_id: 7, models: [model] },
    { account_id: 'ds-1' }, { account_id: 'ds-1', models: 'm' }, { account_id: 'ds-1', models: { 0: model } },
    { account_id: 'ds-1', models: Array.from({ length: MAX_MODELS + 1 }, (_, i) => ({ id: `m${i}`, label: 'x' })) },
  ]) {
    await assert.rejects(answering(body).models(config, 'deepseek', 'ds-1'), MalformedCatalogError, JSON.stringify(body)?.slice(0, 80));
  }
  assert.equal((await answering({ account_id: 'ds-1', models: Array.from({ length: MAX_MODELS }, (_, i) => ({ id: `m${i}`, label: 'x' })) })
    .models(config, 'deepseek', 'ds-1')).models.length, MAX_MODELS);
});

test('a malformed model entry is skipped and malformed effort levels are dropped, never crashing', async () => {
  const catalog = await answering({ account_id: 'ds-1', models: [
    null, 'm', 7, [], { label: 'no id' }, { id: '', label: 'empty' }, { id: 5, label: 'number' }, { id: 'x'.repeat(257), label: 'long' },
    { id: 'text', label: 'Metin', reasoning_efforts: 'high' },
    { id: 'object', label: 'Nesne', reasoning_efforts: { 0: 'high' } },
    { id: 'mixed', label: 7, reasoning_efforts: ['low', 3, null, '', 'High', 'x'.repeat(33), 'a b', 'ç', '__proto__', 'constructor', 'low', ['high']], default_reasoning_effort: 'bad value' },
    { id: 'many', label: 'Çok', reasoning_efforts: Array.from({ length: MAX_EFFORTS + 1 }, (_, i) => `l${i}`) },
    { id: 'mixed', label: 'Tekrar', reasoning_efforts: ['max'] },
    { id: 'ok', label: 'Tamam', reasoning_efforts: ['low', 'xhigh'], default_reasoning_effort: 'xhigh' },
  ] }).models(config, 'deepseek', 'ds-1');
  assert.deepEqual(catalog, { accountId: 'ds-1', models: [
    { id: 'text', label: 'Metin', efforts: [] },
    { id: 'object', label: 'Nesne', efforts: [] },
    { id: 'mixed', label: 'mixed', efforts: ['low', 'High', '__proto__', 'constructor'] },
    { id: 'many', label: 'Çok', efforts: [] },
    { id: 'ok', label: 'Tamam', efforts: ['low', 'xhigh'], defaultEffort: 'xhigh' },
  ] });
  assert.equal(parseEfforts(Array.from({ length: MAX_EFFORTS }, (_, i) => `l${i}`)).length, MAX_EFFORTS);
});

test('accounts: a wrong shape is refused; a row without a string id and brand is skipped', async () => {
  for (const body of [null, { accounts: [] }, 'a', Array.from({ length: MAX_ACCOUNTS + 1 }, (_, i) => ({ id: `a${i}`, brand: 'claude', active: true }))]) {
    await assert.rejects(answering(body).accounts(config), MalformedCatalogError);
  }
  assert.deepEqual(await answering([
    null, { id: 1, brand: 'claude', active: true }, { id: 'x', active: true }, { id: 'a', brand: 'claude', active: 'yes', model: 5 },
    { id: 'b', brand: 'deepseek', active: true, model: 'reasoner' },
  ]).accounts(config), [{ id: 'a', brand: 'claude', active: false }, { id: 'b', brand: 'deepseek', active: true, model: 'reasoner' }]);
});

test('models reads one account catalog through the gateway path and maps efforts', async () => {
  const urls: string[] = [];
  const repo = createHttpModelCatalogRepository((async (url: string, init?: RequestInit) => {
    urls.push(url);
    assert.equal((init?.headers as Record<string, string>).Authorization, 'Bearer tok');
    return Response.json({ account_id: 'codex-1', models: [
      { id: 'default', label: 'Varsayılan', reasoning_efforts: ['low', 'high'], default_reasoning_effort: 'high', fast_supported: true },
      { id: 'mini', label: 'Mini', fast_supported: false },
    ] });
  }) as unknown as typeof fetch);
  const catalog = await repo.models(config, 'codex', 'codex-1');
  assert.equal(urls[0], 'https://example.test/gateway/v1/models?brand=codex&account_id=codex-1');
  assert.deepEqual(catalog, { accountId: 'codex-1', models: [
    { id: 'default', label: 'Varsayılan', efforts: ['low', 'high'], defaultEffort: 'high' },
    { id: 'mini', label: 'Mini', efforts: [] },
  ] });
});
