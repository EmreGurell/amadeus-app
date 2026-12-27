import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpProvidersRepository, MalformedProvidersError, MAX_PROVIDERS, parseApiBrands } from './http-providers-repository.ts';
import { HttpStatusError } from './http-client.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };
const catalog = { providers: [
  { id: 'claude', kind: 'cloud_cli', label: 'Claude', logo_id: 'claude', unit: 'hesap' },
  { id: 'ollama', kind: 'local', label: 'Ollama', logo_id: 'ollama', unit: 'sunucu' },
  { id: 'openrouter', kind: 'api', label: 'OpenRouter', logo_id: 'openrouter', unit: 'anahtar', base_url: 'https://openrouter.ai/api/v1' },
  { id: 'deepseek', kind: 'api', label: 'DeepSeek', logo_id: 'deepseek', unit: 'anahtar' },
  { id: 'newbrand', kind: 'api', label: 'Yeni', logo_id: 'newbrand', unit: 'anahtar' },
  { id: 'copilot', kind: 'coming_soon', label: 'GitHub Copilot', logo_id: 'githubcopilot', unit: 'hesap' },
] };

test('apiBrands reads the provider catalog with the device token and keeps only the api kind', async () => {
  const calls: { url: string; auth: string | undefined }[] = [];
  const repo = createHttpProvidersRepository((async (url: string, init?: RequestInit) => {
    calls.push({ url, auth: (init?.headers as Record<string, string>).Authorization });
    return Response.json(catalog);
  }) as unknown as typeof fetch);
  assert.deepEqual(await repo.apiBrands(config), ['openrouter', 'deepseek', 'newbrand']);
  assert.deepEqual(calls, [{ url: 'https://example.test/accounts/providers', auth: 'Bearer tok' }]);
});

test('an HTTP failure surfaces with its status', async () => {
  const repo = createHttpProvidersRepository((async () => Response.json({ message: 'Yetkisiz' }, { status: 401 })) as typeof fetch);
  await assert.rejects(repo.apiBrands(config), (error: unknown) => error instanceof HttpStatusError && error.status === 401);
});

test('a malformed answer is refused as a whole', async () => {
  for (const raw of [null, 'openrouter', 42, [], [{ id: 'openrouter', kind: 'api' }], {}, { providers: null }, { providers: 'openrouter' },
    { providers: { id: 'openrouter', kind: 'api' } }]) {
    assert.throws(() => parseApiBrands(raw), MalformedProvidersError, JSON.stringify(raw));
  }
  const tooLong = { providers: Array.from({ length: MAX_PROVIDERS + 1 }, (_, index) => ({ id: `p${index}`, kind: 'api' })) };
  assert.throws(() => parseApiBrands(tooLong), MalformedProvidersError);
  const repo = createHttpProvidersRepository((async () => Response.json({ providers: 'x' })) as typeof fetch);
  await assert.rejects(repo.apiBrands(config), MalformedProvidersError);
});

test('rows with a wrong id or kind are skipped, duplicates kept once', () => {
  assert.deepEqual(parseApiBrands({ providers: [
    null, 'deepseek', 7, { kind: 'api' }, { id: 12, kind: 'api' }, { id: '', kind: 'api' }, { id: 'x'.repeat(65), kind: 'api' },
    { id: 'Upper', kind: 'api' }, { id: 'has space', kind: 'api' }, { id: '../etc', kind: 'api' }, { id: 'moonshot', kind: 'API' },
    { id: 'lmstudio' }, { id: 'openai-compat', kind: 'api' }, { id: 'openai-compat', kind: 'api' }, { id: 'a'.repeat(64), kind: 'api' },
  ] }), ['openai-compat', 'a'.repeat(64)]);
  assert.deepEqual(parseApiBrands({ providers: [] }), []);
  assert.deepEqual(parseApiBrands({ providers: Array.from({ length: MAX_PROVIDERS }, (_, index) => ({ id: `p${index}`, kind: 'local' })) }), []);
});
