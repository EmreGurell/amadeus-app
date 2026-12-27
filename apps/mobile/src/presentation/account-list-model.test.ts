import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import type { AccountSummary } from '../domain/entities.ts';
import { FALLBACK_NATIVE_BRANDS } from '../application/native-brands.ts';
import {
  ACCOUNTS_MANAGED_ON_DESKTOP, accountKind, accountRowsView, accountRowView, CUSTOM_ENDPOINT_LABEL, endpointText,
} from './account-list-model.ts';

const native = (brand: string): boolean => FALLBACK_NATIVE_BRANDS.includes(brand);
const summary = (over: Partial<AccountSummary>): AccountSummary => ({
  id: 'x', brand: 'claude', active: true, auth: 'subscription-cli', local: false, endpointHost: null, endpointCustom: false, ...over,
});

test('a row shows brand name, account name, kind, state, default model and, for an API account, the host', () => {
  assert.deepEqual(accountRowView(summary({ id: 'or-1', brand: 'openrouter', auth: 'api-key', model: 'openai/gpt-5', endpointHost: 'openrouter.ai' }), native), {
    key: 'openrouter\u0000or-1', brand: 'openrouter', brandLabel: 'OpenRouter', name: 'or-1', kind: 'API',
    active: true, statusLabel: 'Etkin', model: 'openai/gpt-5', host: 'openrouter.ai', customEndpoint: false,
  });
  assert.deepEqual(accountRowView(summary({ id: 'claude-1', active: false }), native), {
    key: 'claude\u0000claude-1', brand: 'claude', brandLabel: 'Claude', name: 'claude-1', kind: 'Abonelik',
    active: false, statusLabel: 'Kapalı', model: null, host: null, customEndpoint: false,
  });
});

test('an account on its own URL shows the fixed custom label, never a name', () => {
  const row = accountRowView(summary({ brand: 'openai-compat', local: true, endpointCustom: true, endpointHost: 'llm.internal' }), native);
  assert.equal(row.host, null);
  assert.equal(row.customEndpoint, true);
  assert.equal(endpointText(row), CUSTOM_ENDPOINT_LABEL);
  assert.equal(CUSTOM_ENDPOINT_LABEL, 'Özel uç');
  assert.ok(!JSON.stringify(row).includes('llm.internal'));
  // The catalog's public host is shown as is; a local default has neither.
  assert.equal(endpointText(accountRowView(summary({ brand: 'deepseek', auth: 'api-key', endpointHost: 'api.deepseek.com' }), native)), 'api.deepseek.com');
  assert.equal(endpointText(accountRowView(summary({ brand: 'lmstudio', local: true }), native)), null);
  // Not an API account: no custom mark either.
  assert.equal(accountRowView(summary({ brand: 'ollama', local: true, endpointCustom: true }), native).customEndpoint, false);
});

test('kind: api brand or an API key is API, a keyless local one is local, the rest a subscription', () => {
  assert.equal(accountKind(summary({ brand: 'lmstudio', local: true }), native), 'API');
  assert.equal(accountKind(summary({ brand: 'claude', auth: 'api-key' }), native), 'API');
  assert.equal(accountKind(summary({ brand: 'ollama', local: true }), native), 'Yerel');
  assert.equal(accountKind(summary({ brand: 'codex', auth: 'oauth-token' }), native), 'Abonelik');
  // A brand the server's catalog adds later counts as API through the injected list.
  assert.equal(accountKind(summary({ brand: 'newapi' }), (brand) => brand === 'newapi'), 'API');
});

test('a host is shown only for an API account; an unknown brand keeps its id as its name', () => {
  const [ollama, unknown] = accountRowsView([
    summary({ brand: 'ollama', local: true, endpointHost: 'localhost' }),
    summary({ brand: 'mistral', auth: 'api-key', endpointHost: 'api.mistral.example' }),
  ], native);
  assert.equal(ollama!.host, null);
  assert.equal(unknown!.brandLabel, 'mistral');
  assert.equal(unknown!.host, 'api.mistral.example');
  assert.deepEqual(accountRowsView([], native), []);
});

// The view model is all the screen can show: no field there can carry a key, a key reference, a path or a URL.
test('the row view has no key, key reference, path or URL field, whatever the input carries', () => {
  const leaky = { ...summary({ brand: 'openrouter', auth: 'api-key', endpointHost: 'openrouter.ai' }),
    secret_ref: 'gateway-key:0123', config_path: '/srv/x', base_url: 'https://openrouter.ai/api/v1', api_key: 'sk-gizli' } as AccountSummary;
  const row = accountRowView(leaky, native);
  assert.deepEqual(Object.keys(row).sort(), ['active', 'brand', 'brandLabel', 'customEndpoint', 'host', 'key', 'kind', 'model', 'name', 'statusLabel']);
  const text = JSON.stringify(row);
  for (const leak of ['gateway-key', '/srv/', '/api/v1', 'sk-gizli']) assert.ok(!text.includes(leak), leak);
});

test('the screen is read only and says where accounts are managed', () => {
  const section = readFileSync(new URL('./components/AccountsSection.tsx', import.meta.url), 'utf8');
  const screen = readFileSync(new URL('../../app/(app)/ayarlar.tsx', import.meta.url), 'utf8');
  assert.match(ACCOUNTS_MANAGED_ON_DESKTOP, /masaüstü/);
  assert.match(section, /ACCOUNTS_MANAGED_ON_DESKTOP/);
  for (const source of [section, screen]) {
    assert.doesNotMatch(source, /Ekle|Düzenle|Sil\b|TextInput|api_key|secret|config_path|base_url/i);
  }
  assert.match(screen, /<AccountsSection /);
});
