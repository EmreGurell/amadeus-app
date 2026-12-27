import assert from 'node:assert/strict';
import test, { afterEach, beforeEach } from 'node:test';
import { FALLBACK_NATIVE_BRANDS, isNativeBrand, loadNativeBrands, nativeBrands, nativeBrandsSettled, resetNativeBrands, subscribeNativeBrands } from './native-brands.ts';
import { planModeAvailable, planModeForTurn, resetPlanModeMemory, writePlanMode } from './chat-plan-mode.ts';
import { createHttpProvidersRepository } from '../data/http-providers-repository.ts';
import { providerBrand } from './provider-brand.ts';
import type { ProvidersRepository } from '../domain/repositories.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };
const repo = (apiBrands: ProvidersRepository['apiBrands']): ProvidersRepository => ({ apiBrands });
const warn = console.warn;

beforeEach(() => { resetNativeBrands(); resetPlanModeMemory(); console.warn = () => {}; });
afterEach(() => { console.warn = warn; });

test('until the catalog is read the built-in list decides (no regression)', () => {
  assert.deepEqual(nativeBrands(), ['openrouter', 'deepseek', 'moonshot', 'lmstudio', 'openai-compat']);
  assert.equal(nativeBrands(), FALLBACK_NATIVE_BRANDS);
  for (const brand of FALLBACK_NATIVE_BRANDS) assert.equal(planModeAvailable(brand, true), true, brand);
  for (const brand of ['claude', 'codex', 'ollama', '', null, undefined]) assert.equal(isNativeBrand(brand), false);
});

test('the plan brands come from the catalog api kind: a new brand is added, a dropped one is gone', async () => {
  let notified = 0;
  subscribeNativeBrands(() => { notified++; });
  const catalog = { providers: [
    { id: 'claude', kind: 'cloud_cli' }, { id: 'openrouter', kind: 'api' }, { id: 'newbrand', kind: 'api' }, { id: 'copilot', kind: 'coming_soon' },
  ] };
  await loadNativeBrands(createHttpProvidersRepository((async () => Response.json(catalog)) as typeof fetch), config);
  assert.deepEqual(nativeBrands(), ['openrouter', 'newbrand']);
  assert.equal(notified, 1);
  assert.equal(planModeAvailable('newbrand', true), true);
  assert.equal(planModeAvailable('newbrand'), false);
  assert.equal(planModeAvailable('deepseek', true), false);
  // Claude's own plan mode and the bridge brands are not touched by the catalog.
  assert.equal(planModeAvailable('claude'), true);
  assert.equal(planModeAvailable('codex', true), false);
  const scope = 'draft:native';
  writePlanMode(scope, true);
  assert.equal(planModeForTurn(scope, 'newbrand', true), true);
  assert.equal(planModeForTurn(scope, 'deepseek', true), false);
});

test('a failed or malformed answer keeps the fallback, and the next call tries again', async () => {
  for (const failing of [
    repo(async () => { throw new Error('Offline'); }),
    createHttpProvidersRepository((async () => Response.json({ providers: 'openrouter' })) as typeof fetch),
    createHttpProvidersRepository((async () => Response.json([{ id: 'openrouter', kind: 'api' }])) as typeof fetch),
    createHttpProvidersRepository((async () => Response.json({ message: 'x' }, { status: 500 })) as typeof fetch),
  ]) {
    resetNativeBrands();
    await loadNativeBrands(failing, config);
    assert.equal(nativeBrands(), FALLBACK_NATIVE_BRANDS);
    assert.equal(planModeAvailable('deepseek', true), true);
  }
  let calls = 0;
  await loadNativeBrands(repo(async () => { calls++; return ['openrouter']; }), config);
  assert.equal(calls, 1);
  assert.deepEqual(nativeBrands(), ['openrouter']);
});

test('the catalog is read once per paired server; another server starts from the fallback again', async () => {
  let calls = 0;
  const once = repo(async () => { calls++; return ['openrouter']; });
  await Promise.all([loadNativeBrands(once, config), loadNativeBrands(once, config)]);
  await loadNativeBrands(once, config);
  assert.equal(calls, 1);
  let release!: (brands: string[]) => void;
  const other = { ...config, baseUrl: 'https://other.test' };
  const pending = loadNativeBrands(repo(() => new Promise<string[]>((resolve) => { release = resolve; })), other);
  assert.equal(nativeBrands(), FALLBACK_NATIVE_BRANDS);
  release(['deepseek']);
  await pending;
  assert.deepEqual(nativeBrands(), ['deepseek']);
});

// H3.1d-2 fix 1: a provider id like "constructor" passes the id shape; it is only ever compared against the learned
// array (Array.includes), never used to index an object, so it names nothing but itself.
test('a prototype-like provider id is a plain brand name, matched only by equality', async () => {
  await loadNativeBrands(repo(async () => ['constructor']), config);
  assert.equal(isNativeBrand('constructor'), true);
  for (const brand of ['toString', '__proto__', 'hasOwnProperty', 'openrouter']) assert.equal(isNativeBrand(brand), false, brand);
  assert.equal(providerBrand('constructor'), null);
});

// H3.1d-2 fix 1: what a stored native agent chat waits for before its session is built.
test('settled means this server answered or failed; not while reading, and not for another server', async () => {
  let notified = 0;
  subscribeNativeBrands(() => { notified++; });
  const other = { ...config, baseUrl: 'https://other.test' };
  assert.equal(nativeBrandsSettled(config), false);
  let release!: (brands: string[]) => void;
  const reading = loadNativeBrands(repo(() => new Promise<string[]>((resolve) => { release = resolve; })), config);
  assert.equal(nativeBrandsSettled(config), false);
  release(['openrouter']);
  await reading;
  assert.equal(nativeBrandsSettled(config), true);
  assert.equal(nativeBrandsSettled(other), false);
  assert.equal(notified, 1);
  // A failure settles (the fallback stands) and tells the listeners; a retry in flight is not settled again until done.
  await loadNativeBrands(repo(async () => { throw new Error('Offline'); }), other);
  assert.equal(nativeBrandsSettled(other), true);
  assert.equal(nativeBrandsSettled(config), false);
  assert.equal(notified, 3);
  let retry!: (brands: string[]) => void;
  const again = loadNativeBrands(repo(() => new Promise<string[]>((resolve) => { retry = resolve; })), other);
  assert.equal(nativeBrandsSettled(other), false);
  retry(['newbrand']);
  await again;
  assert.equal(nativeBrandsSettled(other), true);
  assert.deepEqual(nativeBrands(), ['newbrand']);
});
