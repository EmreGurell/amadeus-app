import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpAccountsRepository, parseAccountSummaries } from './http-accounts-repository.ts';
import { HttpStatusError } from './http-client.ts';
import { MalformedCatalogError, MAX_ACCOUNTS } from './http-model-catalog-repository.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };
const answering = (body: unknown, status = 200) => createHttpAccountsRepository((async () => Response.json(body, { status })) as typeof fetch);

// What the backend sends a phone (PhoneAccountView, H3.1d-3).
const phoneRows = [
  { id: 'claude-1', brand: 'claude', active: true, model: 'opus', local: false, auth: 'subscription-cli', endpoint_host: null, endpoint_custom: false, gateway_synced: true, in_cooldown: false, cooldown_until: null },
  { id: 'or-1', brand: 'openrouter', active: false, model: 'openai/gpt-5', local: false, auth: 'api-key', endpoint_host: 'openrouter.ai', endpoint_custom: false },
  { id: 'lm-1', brand: 'lmstudio', active: true, model: null, local: true, auth: 'subscription-cli', endpoint_host: null, endpoint_custom: false },
  { id: 'oc-1', brand: 'openai-compat', active: true, model: null, local: true, auth: 'subscription-cli', endpoint_host: null, endpoint_custom: true },
];

test('lists the accounts from the backend path with the device token', async () => {
  const repo = createHttpAccountsRepository((async (url: string, init?: RequestInit) => {
    assert.equal(url, 'https://example.test/accounts');
    assert.equal((init?.headers as Record<string, string>).Authorization, 'Bearer tok');
    return Response.json(phoneRows);
  }) as unknown as typeof fetch);
  assert.deepEqual(await repo.list(config), [
    { id: 'claude-1', brand: 'claude', active: true, model: 'opus', auth: 'subscription-cli', local: false, endpointHost: null, endpointCustom: false },
    { id: 'or-1', brand: 'openrouter', active: false, model: 'openai/gpt-5', auth: 'api-key', local: false, endpointHost: 'openrouter.ai', endpointCustom: false },
    { id: 'lm-1', brand: 'lmstudio', active: true, auth: 'subscription-cli', local: true, endpointHost: null, endpointCustom: false },
    { id: 'oc-1', brand: 'openai-compat', active: true, auth: 'subscription-cli', local: true, endpointHost: null, endpointCustom: true },
  ]);
});

// A defence against an older or faulty backend that still sends the host of an own URL: only a public domain name
// passes, and a row marked custom keeps no host at all.
test('keeps a host only when it is a public domain name and the account is not custom', () => {
  const hostOf = (endpoint_host: unknown, endpoint_custom?: unknown) =>
    parseAccountSummaries([{ id: 'a', brand: 'openrouter', active: true, endpoint_host, endpoint_custom }])[0]!;
  // The catalog's public host passes (case folded as URL.hostname does).
  assert.equal(hostOf('openrouter.ai').endpointHost, 'openrouter.ai');
  assert.equal(hostOf('API.DeepSeek.com').endpointHost, 'api.deepseek.com');
  for (const host of [
    // Internal DNS names: single label, internal suffixes, reserved zones.
    'llm', 'llm.internal', 'gpu.local', 'box.lan', 'svc.corp', 'a.home.arpa', 'llm.internal.example', 'x.localhost',
    // Private, loopback and IPv6 addresses.
    '10.0.0.5', '192.168.1.2', '172.16.0.1', '127.0.0.1', 'localhost', '[::1]', '::1', '[fd00::1]',
    // Malformed.
    '', 'a..b', '-a.com', 'https://llm.example.com/v1', 'user@llm.example.com', 'llm.example.com:8443', 'x'.repeat(254) + '.com',
  ]) {
    assert.equal(hostOf(host).endpointHost, null, host);
  }
  // Marked custom: no host even if a public one is sent; the flag is kept.
  assert.deepEqual([hostOf('openrouter.ai', true).endpointHost, hostOf('openrouter.ai', true).endpointCustom], [null, true]);
  // Only a literal true is custom.
  for (const flag of ['true', 1, null, undefined, false]) assert.equal(hostOf(null, flag).endpointCustom, false);
});

test('an empty list is an empty list', async () => {
  assert.deepEqual(await answering([]).list(config), []);
});

test('an HTTP failure surfaces as an error, not as an empty list', async () => {
  for (const status of [401, 500]) {
    await assert.rejects(answering({ message: 'x' }, status).list(config), (error: unknown) => error instanceof HttpStatusError && error.status === status);
  }
});

test('a wrong overall shape is refused as a whole, with the same checks as the model picker', async () => {
  for (const body of [null, 'a', { accounts: [] }, Array.from({ length: MAX_ACCOUNTS + 1 }, (_, i) => ({ id: `a${i}`, brand: 'claude' }))]) {
    await assert.rejects(answering(body).list(config), MalformedCatalogError);
  }
});

test('a malformed row is skipped and malformed fields are dropped, never crashing', () => {
  assert.deepEqual(parseAccountSummaries([
    null, 7, [], { id: 1, brand: 'claude' }, { id: 'x' }, { id: '', brand: 'claude' },
    { id: 'a', brand: 'claude', active: 'yes', model: 5, local: 'true', auth: 'API KEY', endpoint_host: 7 },
    { id: 'b', brand: 'openai-compat', active: true, auth: 'x'.repeat(40), endpoint_host: 'https://llm.example/v1' },
    { id: 'c', brand: 'openai-compat', active: true, endpoint_host: 'user@llm.example' },
    { id: 'd', brand: 'openai-compat', active: true, endpoint_host: 'llm.example:8443' },
    { id: 'e', brand: 'openai-compat', active: true, endpoint_host: '[::1]' },
  ]), [
    { id: 'a', brand: 'claude', active: false, auth: null, local: false, endpointHost: null, endpointCustom: false },
    { id: 'b', brand: 'openai-compat', active: true, auth: null, local: false, endpointHost: null, endpointCustom: false },
    { id: 'c', brand: 'openai-compat', active: true, auth: null, local: false, endpointHost: null, endpointCustom: false },
    { id: 'd', brand: 'openai-compat', active: true, auth: null, local: false, endpointHost: null, endpointCustom: false },
    { id: 'e', brand: 'openai-compat', active: true, auth: null, local: false, endpointHost: null, endpointCustom: false },
  ]);
});

// An older backend still sends the owner's whole account to a phone. Nothing of it but the shown fields is kept, and no
// host is guessed from the full URL.
test('never copies a key reference, a path or the full URL, even when an older backend sends them', async () => {
  const accounts = await answering([{
    id: 'or-1', brand: 'openrouter', active: true, model: 'm', auth: 'api-key', local: false,
    secret_ref: 'gateway-key:0123', config_path: '/srv/accounts/or-1', config_env: 'X_CONFIG', command: '/usr/local/bin/x',
    base_url: 'https://user@llm.internal:8443/v1?team=x', api_key: 'sk-gizli',
  }]).list(config);
  assert.deepEqual(accounts, [{ id: 'or-1', brand: 'openrouter', active: true, model: 'm', auth: 'api-key', local: false, endpointHost: null, endpointCustom: false }]);
  const text = JSON.stringify(accounts);
  for (const leak of ['gateway-key', '/srv/', 'X_CONFIG', '/usr/local', 'llm.internal', 'sk-gizli']) assert.ok(!text.includes(leak), leak);
});
