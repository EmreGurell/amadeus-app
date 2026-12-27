import assert from 'node:assert/strict';
import test from 'node:test';
import { providerBrand, chatBrandLabel, UNKNOWN_PROVIDER_LABEL } from './provider-brand.ts';

test('sidebar brands resolve the desktop provider logo IDs and labels', () => {
  const expected = [
    ['claude', 'claude', 'Claude'], ['codex', 'openai', 'Codex'], ['ollama', 'ollama', 'Ollama'],
    ['copilot', 'githubcopilot', 'GitHub Copilot'], ['grok', 'sparkles', 'xAI / Grok'],
    ['cursor', 'cursor', 'Cursor'], ['antigravity', 'rocket', 'Antigravity'], ['openrouter', 'openrouter', 'OpenRouter'],
    // H3.1d-2: the other four OpenAI-compatible ("api") brands, with the desktop's names (provider-brands.ts).
    ['deepseek', 'deepseek', 'DeepSeek'], ['moonshot', 'moonshot', 'Kimi (Moonshot)'], ['lmstudio', 'lmstudio', 'LM Studio'],
    ['openai-compat', 'openai-compat', 'Özel (OpenAI uyumlu)'],
  ];
  for (const [brand, logo_id, label] of expected) {
    assert.deepEqual(providerBrand(brand), { id: brand, label, logo_id });
    assert.equal(chatBrandLabel(brand), label);
  }
});

test('unknown, missing and prototype brands have no provider or brand label', () => {
  for (const brand of [null, undefined, '', 'unknown', 'Claude', 'openai', 'DeepSeek', 'openai_compat', 'mistral', 'toString', '__proto__', 'constructor']) {
    assert.equal(providerBrand(brand), null);
    assert.equal(chatBrandLabel(brand), null);
  }
  assert.equal(UNKNOWN_PROVIDER_LABEL, 'Sağlayıcı bilgisi yok');
});
